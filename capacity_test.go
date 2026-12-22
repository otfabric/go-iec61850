// SPDX-License-Identifier: MIT

package iec61850

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-iec61850/goose"
	"github.com/otfabric/go-mms"
)

// The tests of what application code that does not return may hold across
// reconnects and re-enabled control blocks (CONC-R02, C5 and C6), and of
// the capacity of the SecurityEvents (OBS-R03).

const capacityMax, capacityRounds = 3, 30

// addressedTransport gives a transport the peer address a.
type addressedTransport struct {
	mms.Transport
	a net.Addr
}

func (t addressedTransport) RemoteAddr() net.Addr { return t.a }

// Abandoned Authorizer calls keep their place after their association
// ended: a peer that reconnects adds none beyond MaxConnections, at every
// decision point, and the operations beyond it are refused. Their return
// frees the places.
func TestAuthorizer_AbandonedAcrossReconnectsBounded(t *testing.T) {
	for _, dp := range decisionPoints {
		t.Run(dp.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				var held atomic.Int64
				srv, ln, _ := observedServer(t, ServerOptions{MaxConnections: capacityMax,
					Authorize: func(_ context.Context, r AuthorizationRequest) error {
						if r.Service == dp.svc {
							held.Add(1)
							defer held.Add(-1)
							<-release
						}
						return nil
					}})
				for range capacityRounds {
					c, mc, err := associate(t, ln)
					if err != nil {
						continue
					}
					go func() { _ = dp.do(c, mc) }()
					time.Sleep(6 * time.Second)
					_ = mc.Abort(context.Background())
					synctest.Wait()
				}
				st := srv.Stats()
				if n := held.Load(); n == 0 || n > capacityMax || st.AuthorizerAbandonedRunning != int(n) {
					t.Errorf("%d calls held, AuthorizerAbandonedRunning %d; want 1 to %d and equal", n, st.AuthorizerAbandonedRunning, capacityMax)
				}
				if st.AuthorizerNotCalled == 0 {
					t.Error("AuthorizerNotCalled = 0, want the operations beyond the bound")
				}
				close(release)
				synctest.Wait()
				sec := srv.sec
				sec.pendingMu.Lock()
				defer sec.pendingMu.Unlock()
				if sec.pendingAll != 0 || len(sec.pending) != 0 || len(sec.pendingBySource) != 0 {
					t.Errorf("after the return: %d places, %d associations, %d sources held; want none", sec.pendingAll, len(sec.pending), len(sec.pendingBySource))
				}
			})
		})
	}
}

// One source holds at most its share of the abandoned Authorizer calls:
// the operations of another source are still decided.
func TestAuthorizer_AbandonedCallsPerSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var hold atomic.Bool
		hold.Store(true)
		srv, ln, _ := observedServer(t, ServerOptions{MaxConnections: 6,
			MMS: mms.ServerOptions{MaxAssociationsPerSource: 2},
			Authorize: func(context.Context, AuthorizationRequest) error {
				if hold.Load() {
					<-release
				}
				return nil
			}})
		dial := func(host string) *mms.Client {
			t.Helper()
			ct, st := loopbackPair(t)
			ln.conns <- addressedTransport{st, &net.TCPAddr{IP: net.ParseIP(host), Port: 40000}}
			mc, err := mms.NewClient(t.Context(), ct, mms.DialOptions{})
			if err != nil {
				t.Fatal(err)
			}
			return mc
		}
		for range 5 {
			mc := dial("192.0.2.1")
			go func() { _ = readStatus(mc) }()
			time.Sleep(6 * time.Second)
			_ = mc.Abort(context.Background())
			synctest.Wait()
		}
		if st := srv.Stats(); st.AuthorizerAbandonedRunning != 2 || st.AuthorizerNotCalled == 0 {
			t.Errorf("AuthorizerAbandonedRunning %d, AuthorizerNotCalled %d; want 2 and more than 0", st.AuthorizerAbandonedRunning, st.AuthorizerNotCalled)
		}
		hold.Store(false)
		mc := dial("192.0.2.2")
		if err := readStatus(mc); err != nil {
			t.Errorf("read from another source = %v, want it decided", err)
		}
		_ = mc.Abort(context.Background())
	})
}

func TestSourceOf(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1:102":          "192.0.2.1/32",
		"[::ffff:192.0.2.1]:102": "192.0.2.1/32",
		"[2001:db8::1]:102":      "2001:db8::/64",
		"[fe80::1%en0]:102":      "fe80::/64",
		"pipe":                   "invalid Prefix",
		"":                       "invalid Prefix",
	} {
		if got := sourceOf(in).String(); got != want {
			t.Errorf("sourceOf(%q) = %s, want %s", in, got, want)
		}
	}
}

// An observer that does not return holds the lanes of at most
// MaxConnections ended associations, however often a peer reconnects; the
// SecurityEvents beyond them are dropped, counted apart, and Shutdown
// returns at its bound.
func TestObserverLanes_AcrossReconnectsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var held atomic.Int64
		srv, ln, _ := observedServer(t, ServerOptions{MaxConnections: capacityMax,
			Authorize: func(context.Context, AuthorizationRequest) error { return nil },
			SecurityEvents: func(SecurityEvent) {
				held.Add(1)
				defer held.Add(-1)
				<-release
			}})
		defer close(release)
		for range capacityRounds {
			_, mc, err := associate(t, ln)
			if err != nil {
				continue
			}
			_ = readStatus(mc)
			_ = mc.Abort(context.Background())
			synctest.Wait()
		}
		srv.observers.mu.Lock()
		lanes := len(srv.observers.lanes)
		srv.observers.mu.Unlock()
		// The lanes held, one that dropped everything and the server's own.
		if n := held.Load(); n == 0 || n > capacityMax || lanes > capacityMax+2 {
			t.Errorf("%d observer calls held in %d lanes with MaxConnections %d", n, lanes, capacityMax)
		}
		st := srv.Stats()
		if st.SecurityEventsDropped == 0 || st.SecurityEventsDropped > st.ObservationsDropped {
			t.Errorf("SecurityEventsDropped %d, ObservationsDropped %d; want 0 < the first <= the second", st.SecurityEventsDropped, st.ObservationsDropped)
		}
		start := time.Now()
		_ = srv.Shutdown(context.Background())
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("Shutdown took %v with a held observer", d)
		}
	})
}

// A flood of SecurityEvents with an observer that does not return is
// bounded and counted; the requests are answered, and what is queued when
// Shutdown stops waiting is counted as well.
func TestSecurityEvents_FloodBoundedAndCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		srv, ln, _ := observedServer(t, ServerOptions{
			Authorize:      func(context.Context, AuthorizationRequest) error { return nil },
			SecurityEvents: func(SecurityEvent) { <-release },
		})
		_, mc, err := associate(t, ln)
		if err != nil {
			t.Fatal(err)
		}
		for range observerQueue + 50 {
			if err := readStatus(mc); err != nil {
				t.Fatalf("read with a held observer = %v", err)
			}
		}
		full := srv.Stats().SecurityEventsDropped
		if full == 0 {
			t.Error("SecurityEventsDropped = 0 beyond the queue")
		}
		_ = mc.Abort(context.Background())
		synctest.Wait()
		_ = srv.Shutdown(context.Background())
		close(release)
		synctest.Wait()
		if got := srv.Stats().SecurityEventsDropped; got < full+observerQueue {
			t.Errorf("SecurityEventsDropped = %d after Shutdown, want the %d queued added to %d", got, observerQueue, full)
		}
	})
}

type heldCloseTransport struct {
	mms.Transport
	n       *atomic.Int64
	release chan struct{}
}

func (h heldCloseTransport) Close() error {
	h.n.Add(1)
	defer h.n.Add(-1)
	<-h.release
	return h.Transport.Close()
}

// The Close of a refused connection holds neither the accept loop nor
// Shutdown; at most MaxConnections of them run beside the accept loop.
func TestListenAndServe_RefusedTransportCloseHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release, n := make(chan struct{}), new(atomic.Int64)
		srv, ln, _ := observedServer(t, ServerOptions{MaxConnections: 1})
		defer func() { close(release); synctest.Wait() }()
		_, a, err := associate(t, ln)
		if err != nil {
			t.Fatal(err)
		}
		_, st := loopbackPair(t)
		ln.conns <- heldCloseTransport{st, n, release}
		synctest.Wait()
		if got := srv.Stats().RefusedClosesRunning; got != 1 {
			t.Errorf("RefusedClosesRunning = %d, want 1", got)
		}
		_ = a.Abort(t.Context())
		synctest.Wait()
		_, b, err := associate(t, ln)
		if err != nil {
			t.Fatalf("association after a refused connection whose Close is held = %v", err)
		}
		// One more held Close than places: the accept loop waits, and
		// Shutdown ends it.
		_, st2 := loopbackPair(t)
		ln.conns <- heldCloseTransport{st2, n, release}
		synctest.Wait()
		if got := n.Load(); got != 1 {
			t.Errorf("%d Closes of refused connections run, want 1", got)
		}
		_ = b.Abort(t.Context())
		start := time.Now()
		_ = srv.Shutdown(context.Background())
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("Shutdown took %v", d)
		}
	})
}

type heldSend struct {
	goose.Transport
	n       *atomic.Int64
	release chan struct{}
}

func (h heldSend) Send([]byte) error {
	h.n.Add(1)
	defer h.n.Add(-1)
	<-h.release
	return nil
}

// A client that toggles GoEna or SvEna while the Transport's Send of an
// earlier publisher does not return starts no further publisher: the
// enable is refused as temporarily unavailable, and accepted once the
// call returned.
func TestControlBlock_ToggleWithHeldSendBounded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enable func(t *testing.T, tr heldSend) (srv *Server, blocks int, write func(on bool) error)
	}{
		{"GoEna", func(t *testing.T, tr heldSend) (*Server, int, func(bool) error) {
			h := newHookServer(t, "goose/testdata/interop-goose.cid", "InteropIED")
			e, err := h.srv.EnableGOOSE(GOOSEOptions{Transport: tr})
			if err != nil {
				t.Fatal(err)
			}
			ref := e.ControlBlocks()[0]
			return h.srv, len(e.ControlBlocks()), func(on bool) error {
				_, err := e.handleWrite(ref+"$GoEna", mms.NewBoolean(on))
				return err
			}
		}},
		{"SvEna", func(t *testing.T, tr heldSend) (*Server, int, func(bool) error) {
			h := newHookServer(t, "sv/testdata/mu-9-2le.icd", "MUIED")
			e, err := h.srv.EnableSV(SVOptions{Transport: tr})
			if err != nil {
				t.Fatal(err)
			}
			ref := e.ControlBlocks()[0]
			return h.srv, len(e.ControlBlocks()), func(on bool) error { return e.SetEnabled(ref, on) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := heldSend{goose.NewHub().NewPort(goose.MAC{}), new(atomic.Int64), make(chan struct{})}
				srv, blocks, write := tc.enable(t, tr)
				_ = write(true)
				synctest.Wait()
				refused := 0
				for range capacityRounds {
					if err := write(false); err != nil {
						t.Fatal(err)
					}
					time.Sleep(6 * time.Second)
					if write(true) != nil {
						refused++
					}
					synctest.Wait()
				}
				if n := tr.n.Load(); n == 0 || n > int64(blocks) || refused != capacityRounds {
					t.Errorf("%d Sends held for %d control blocks, %d of %d enables refused; want at most one each and all refused", n, blocks, refused, capacityRounds)
				}
				if got := srv.Stats().PublisherCallsAbandonedRunning; got != 1 {
					t.Errorf("PublisherCallsAbandonedRunning = %d, want 1", got)
				}
				total := srv.Stats().PublisherCallsAbandoned
				close(tr.release)
				synctest.Wait()
				if err := write(true); err != nil {
					t.Errorf("enable after the Send returned = %v", err)
				}
				if st := srv.Stats(); st.PublisherCallsAbandoned != total || st.PublisherCallsAbandonedRunning != 0 {
					t.Errorf("after the return: abandoned %d, running %d; want %d and 0", st.PublisherCallsAbandoned, st.PublisherCallsAbandonedRunning, total)
				}
				_ = srv.Shutdown(context.Background())
				synctest.Wait()
			})
		})
	}
}

// Toggling a control block faster than its publishers close starts at
// most maxClosingPublishers beside the running one.
func TestControlBlock_FastToggleBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := heldSend{goose.NewHub().NewPort(goose.MAC{}), new(atomic.Int64), make(chan struct{})}
		h := newHookServer(t, "goose/testdata/interop-goose.cid", "InteropIED")
		e, err := h.srv.EnableGOOSE(GOOSEOptions{Transport: tr})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { close(tr.release); synctest.Wait() }()
		ref := e.ControlBlocks()[0]
		for range capacityRounds {
			_ = e.SetEnabled(ref, false)
			_ = e.SetEnabled(ref, true)
			synctest.Wait()
		}
		if n, limit := tr.n.Load(), int64(len(e.ControlBlocks())+maxClosingPublishers); n > limit {
			t.Errorf("%d Sends held, want at most %d", n, limit)
		}
	})
}
