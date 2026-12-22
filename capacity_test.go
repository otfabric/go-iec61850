// SPDX-License-Identifier: MIT

package iec61850

import (
	"context"
	"fmt"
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

const capacityMax, capacityRounds = 3, 40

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

// An observer that does not return holds the lanes of at most heldLanes
// ended associations when they come one by one, however often a peer reconnects; the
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
		if n, bound := held.Load(), heldLanes(capacityMax); n == 0 || int(n) > bound || lanes > bound+2 {
			t.Errorf("%d observer calls held in %d lanes, want at most %d", n, lanes, bound)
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

// A check of a time activated operate that does not return is held once:
// after a Cancel the control takes no further operate until it returned,
// and it is counted as abandoned.
func TestControl_CancelledCheckHeldOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var held atomic.Int64
		srv := specControlServer(t, specCF{}, func(s *Server) {
			mustRegister(t, s, "GGIO1.SPCTm", CtlModelDirectNormal, ControlHandler{CheckInterlock: func(context.Context, ControlRequest) error {
				held.Add(1)
				defer held.Add(-1)
				<-release
				return nil
			}})
		})
		c := controlClient(t, srv)
		ok := 0
		for i := range 30 {
			p := OperateParams{CtlVal: BoolCtlVal(true), CtlNum: uint8(i), OperTm: time.Now().Add(time.Second), Check: CheckInterlockCheck}
			if err := c.Operate(context.Background(), mustParseRef(t, ctlTm), p); err != nil {
				break
			}
			time.Sleep(2 * time.Second)
			if err := c.Cancel(context.Background(), mustParseRef(t, ctlTm), CancelParams{CtlVal: BoolCtlVal(true), CtlNum: uint8(i), OperTm: p.OperTm}); err != nil {
				break
			}
			ok++
		}
		time.Sleep(2 * cancelledTestGrace)
		if n, st := held.Load(), srv.Stats(); ok != 1 || n != 1 || st.ControlTasksAbandoned != 1 || st.ControlTasksAbandonedRunning != 1 {
			t.Errorf("%d operates taken, %d checks held, ControlTasksAbandoned %d, running %d; want 1 each", ok, n, st.ControlTasksAbandoned, st.ControlTasksAbandonedRunning)
		}
		close(release)
		synctest.Wait()
		if n := srv.Stats().ControlTasksAbandonedRunning; n != 0 {
			t.Errorf("ControlTasksAbandonedRunning %d after the check returned", n)
		}
		p := OperateParams{CtlVal: BoolCtlVal(true), CtlNum: 99, OperTm: time.Now().Add(time.Second), Check: CheckInterlockCheck}
		if err := c.Operate(context.Background(), mustParseRef(t, ctlTm), p); err != nil {
			t.Errorf("operate after the check returned = %v", err)
		}
		time.Sleep(2 * time.Second)
	})
}

// A Cancel ends the context of the checks of a time activated operate.
func TestControl_CancelEndsTheCheckContext(t *testing.T) {
	for _, how := range []string{"Cancel", "Abort"} {
		t.Run(how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var held atomic.Int64
				model, err := NewServerModelFromSCL(specControlSCL(t, specCF{}), "InteropIED", "")
				if err != nil {
					t.Fatal(err)
				}
				srv, err := NewServer(model, ServerOptions{MaxConnections: 2})
				if err != nil {
					t.Fatal(err)
				}
				mustRegister(t, srv, "GGIO1.SPCTm", CtlModelDirectNormal, ControlHandler{CheckInterlock: func(ctx context.Context, _ ControlRequest) error {
					held.Add(1)
					defer held.Add(-1)
					<-ctx.Done()
					return ctx.Err()
				}})
				ln := newClosingListener()
				go func() { _ = srv.ListenAndServe(context.Background(), ln) }()
				var c *Client
				var mc *mms.Client
				ok := 0
				for i := range 30 {
					if c == nil {
						if c, mc, err = associate(t, ln); err != nil {
							t.Fatal(err)
						}
					}
					p := OperateParams{CtlVal: BoolCtlVal(true), CtlNum: uint8(i), OperTm: time.Now().Add(time.Second), Check: CheckInterlockCheck}
					if err := c.Operate(context.Background(), mustParseRef(t, ctlTm), p); err != nil {
						break
					}
					time.Sleep(2 * time.Second)
					if how == "Cancel" {
						if err := c.Cancel(context.Background(), mustParseRef(t, ctlTm), CancelParams{CtlVal: BoolCtlVal(true), CtlNum: uint8(i), OperTm: p.OperTm}); err != nil {
							t.Fatal(err)
						}
					} else {
						_ = mc.Abort(context.Background())
						c = nil
						synctest.Wait()
					}
					ok++
				}
				if held.Load() > 1 {
					t.Error("more than one call of one control held")
				}
				srv.Close()
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = srv.Shutdown(ctx)
				synctest.Wait()
			})
		})
	}
}

// An association that begins while the observer still works on the one
// before loses no observation.
func TestObserver_ReconnectWhileItWorksLosesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var events, conns, disc atomic.Int64
		_, ln, _ := observedServer(t, ServerOptions{MaxConnections: 1,
			Authorize:      func(context.Context, AuthorizationRequest) error { return nil },
			OnConnect:      func(ConnectionEvent) { conns.Add(1) },
			OnDisconnect:   func(ConnectionEvent) { time.Sleep(100 * time.Millisecond); disc.Add(1) },
			SecurityEvents: func(SecurityEvent) { events.Add(1) }})
		_, a, err := associate(t, ln)
		if err != nil {
			t.Fatal(err)
		}
		_ = readStatus(a)
		_ = a.Abort(context.Background())
		synctest.Wait()
		_, b, err := associate(t, ln)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		e0 := events.Load()
		for range 10 {
			if err := readStatus(b); err != nil {
				t.Fatal(err)
			}
		}
		_ = b.Abort(context.Background())
		time.Sleep(time.Second)
		if conns.Load() != 2 || disc.Load() != 2 || events.Load()-e0 != 10 {
			t.Error("observations of the second association lost with a healthy observer")
		}
	})
}

// The calls that run count against the share of a source: associations
// that ask at the same time do not hold more than it.
func TestAuthorizer_ConcurrentAssociationsShareBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var held atomic.Int64
		srv, ln, _ := observedServer(t, ServerOptions{MaxConnections: 10, MMS: mms.ServerOptions{MaxAssociationsPerSource: 4},
			Authorize: func(_ context.Context, r AuthorizationRequest) error {
				if r.Service != ACSIGetDataValues {
					return nil
				}
				held.Add(1)
				defer held.Add(-1)
				<-release
				return nil
			}})
		defer func() { close(release); synctest.Wait() }()
		dial := func() *mms.Client {
			ct, st := loopbackPair(t)
			ln.conns <- addressedTransport{st, &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 40000}}
			mc, err := mms.NewClient(t.Context(), ct, mms.DialOptions{})
			if err != nil {
				return nil
			}
			return mc
		}
		for _, n := range []int{3, 4, 4} {
			var cs []*mms.Client
			for range n {
				if mc := dial(); mc != nil {
					cs = append(cs, mc)
					go func() { _ = decisionPoints[1].do(nil, mc) }()
				}
			}
			synctest.Wait()
			time.Sleep(6 * time.Second)
			for _, mc := range cs {
				_ = mc.Abort(context.Background())
			}
			synctest.Wait()
		}
		if n := srv.Stats().AuthorizerAbandonedRunning; n > 4 {
			t.Errorf("one source holds %d > share 4", n)
		}
	})
}

// A call that the closing of a publisher abandons while admit looks at it
// stays counted, and the control block is not enabled again until it
// returned.
func TestClosingPublishers_AbandonedWhileClosing(t *testing.T) {
	var running atomic.Int64
	abandoned := false
	closed := make(chan struct{})
	var a abandonCounts
	counts := func() (uint64, int) { return 1, int(running.Load()) }
	c := closingPublishers{{key: "p", closed: closed, held: func() bool {
		h := running.Load() > 0
		if !abandoned {
			abandoned = true
			running.Store(1)
			a.record("p", counts)
			close(closed)
		}
		return h
	}}}
	_ = c.admit(&a) // looked before the call was abandoned
	if _, r := a.counts(); r != 1 {
		t.Errorf("%d abandoned calls counted as running, want 1", r)
	}
	if c.admit(&a) {
		t.Error("admitted while an abandoned call runs")
	}
	running.Store(0)
	if !c.admit(&a) || len(c) != 0 {
		t.Errorf("not admitted, %d publishers kept, after the call returned", len(c))
	}
}

// An engine that no application code holds is not counted as abandoned
// when a control task used up the bound of Close.
func TestServerClose_HealthyEnginesNotCounted(t *testing.T) {
	for i := range 5 {
		_ = i
		synctest.Test(t, func(t *testing.T) {
			h := newHookServer(t, "goose/testdata/interop-goose.cid", "InteropIED")
			h.srv.EnableReports()
			tr := goose.NewHub().NewPort(goose.MAC{})
			if _, err := h.srv.EnableGOOSE(GOOSEOptions{Transport: tr}); err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			h.srv.bg.start(func(context.Context) { <-release })
			synctest.Wait()
			h.srv.Close()
			st := h.srv.Stats()
			if st.ReportBufferCallsAbandoned != 0 || st.PublisherCallsAbandoned != 0 {
				t.Error("healthy engines counted as abandoned, no ReportBuffer or Transport held")
			}
			close(release)
			synctest.Wait()
		})
	}
}

// A lane that found no place takes observations again once the observer
// returned, and says how many were lost.
func TestObserverLane_TakesAgainAfterTheObserverReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var delivered, announced atomic.Uint64
		srv, ln, _ := observedServer(t, ServerOptions{MaxConnections: 1,
			Authorize: func(context.Context, AuthorizationRequest) error { return nil },
			SecurityEvents: func(e SecurityEvent) {
				<-release
				delivered.Add(1)
				announced.Add(e.LostBefore)
			}})
		for range heldLanes(1) {
			_, mc, err := associate(t, ln)
			if err != nil {
				t.Fatal(err)
			}
			_ = readStatus(mc)
			_ = mc.Abort(context.Background())
			synctest.Wait()
		}
		_, mc, err := associate(t, ln)
		if err != nil {
			t.Fatal(err)
		}
		if err := readStatus(mc); err != nil {
			t.Fatal(err)
		}
		lost := srv.Stats().SecurityEventsDropped
		close(release)
		synctest.Wait()
		before := delivered.Load()
		if err := readStatus(mc); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if lost != 1 || delivered.Load() != before+1 || announced.Load() != lost {
			t.Errorf("%d lost, then %d delivered announcing %d; want 1 each", lost, delivered.Load()-before, announced.Load())
		}
		_ = mc.Abort(context.Background())
	})
}

// A check that returns after Close or Shutdown stopped waiting for it does
// not operate the control, nor is a later command of an association that
// stayed open taken (C7, C11).
func TestControl_LateCheckAfterCloseDoesNotOperate(t *testing.T) {
	for _, timed := range []bool{true, false} {
		for _, shutdown := range []bool{false, true} {
			t.Run(fmt.Sprintf("timed=%v/shutdown=%v", timed, shutdown), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					release := make(chan struct{})
					var called atomic.Int64
					count := func(context.Context, ControlRequest) error { called.Add(1); return nil }
					srv, ln, _ := observedServer(t, ServerOptions{})
					mustRegister(t, srv, "GGIO1.SPCTm", CtlModelDirectNormal, ControlHandler{
						CheckInterlock: func(context.Context, ControlRequest) error { <-release; return nil },
						CheckSynchro:   count, OnOperate: count, OnExecute: count})
					c, mc, err := associate(t, ln)
					if err != nil {
						t.Fatal(err)
					}
					p := OperateParams{CtlVal: BoolCtlVal(true), CtlNum: 1, Check: CheckInterlockCheck | CheckSynchroCheck}
					if timed {
						p.OperTm = time.Now().Add(time.Second)
					}
					res := make(chan error, 1)
					go func() { res <- c.Operate(context.Background(), mustParseRef(t, ctlTm), p) }()
					time.Sleep(2 * time.Second)
					if shutdown {
						_ = srv.Shutdown(context.Background())
					} else {
						srv.Close()
					}
					time.Sleep(time.Hour)
					close(release)
					synctest.Wait()
					if err := <-res; !timed && err == nil {
						t.Error("the operate whose check returned after the close was answered positively")
					}
					if !shutdown {
						if err := c.Operate(context.Background(), mustParseRef(t, ctlTm), OperateParams{CtlVal: BoolCtlVal(true), CtlNum: 2}); err == nil {
							t.Error("an operate after Close was accepted")
						}
					}
					if n := called.Load(); n != 0 {
						t.Errorf("%d callbacks called after the server was closed", n)
					}
					_ = mc.Abort(context.Background())
				})
			})
		}
	}
}

// OnOperate of a time activated operate that returns after Close is not
// followed by OnExecute.
func TestControl_LateOnOperateAfterCloseDoesNotExecute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var executed atomic.Int64
		srv, ln, _ := observedServer(t, ServerOptions{})
		mustRegister(t, srv, "GGIO1.SPCTm", CtlModelDirectNormal, ControlHandler{
			OnOperate: func(context.Context, ControlRequest) error { <-release; return nil },
			OnExecute: func(context.Context, ControlRequest) error { executed.Add(1); return nil }})
		c, mc, err := associate(t, ln)
		if err != nil {
			t.Fatal(err)
		}
		p := OperateParams{CtlVal: BoolCtlVal(true), CtlNum: 1, OperTm: time.Now().Add(time.Second)}
		if err := c.Operate(context.Background(), mustParseRef(t, ctlTm), p); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		srv.Close()
		close(release)
		synctest.Wait()
		if n := executed.Load(); n != 0 {
			t.Errorf("OnExecute called %d times after Close", n)
		}
		_ = mc.Abort(context.Background())
	})
}

// A Cancel answered positively means that the operate is not carried out,
// also when operTm passes while the Authorizer or OnCancel decides it; one
// that comes too late is refused, also when the operate has ended since.
func TestControl_CancelDecidedAcrossOperTm(t *testing.T) {
	for _, slow := range []string{"OnCancel", "Authorizer"} {
		for _, check := range []time.Duration{3 * time.Second, 0} {
			t.Run(fmt.Sprintf("%s/check=%v", slow, check), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var operated atomic.Int64
					srv, ln, _ := observedServer(t, ServerOptions{Authorize: func(_ context.Context, r AuthorizationRequest) error {
						if slow == "Authorizer" && r.Service == ACSICancel {
							time.Sleep(time.Second)
						}
						return nil
					}})
					h := ControlHandler{
						CheckInterlock: func(context.Context, ControlRequest) error { time.Sleep(check); return nil },
						OnOperate:      func(context.Context, ControlRequest) error { operated.Add(1); return nil }}
					if slow == "OnCancel" {
						h.OnCancel = func(context.Context, ControlRequest) error { time.Sleep(time.Second); return nil }
					}
					mustRegister(t, srv, "GGIO1.SPCTm", CtlModelDirectNormal, h)
					c, mc, err := associate(t, ln)
					if err != nil {
						t.Fatal(err)
					}
					p := OperateParams{CtlVal: BoolCtlVal(true), CtlNum: 1, OperTm: time.Now().Add(time.Second), Check: CheckInterlockCheck}
					if err := c.Operate(context.Background(), mustParseRef(t, ctlTm), p); err != nil {
						t.Fatal(err)
					}
					time.Sleep(500 * time.Millisecond)
					cerr := c.Cancel(context.Background(), mustParseRef(t, ctlTm), CancelParams{CtlVal: BoolCtlVal(true), CtlNum: 1, OperTm: p.OperTm})
					time.Sleep(10 * time.Second)
					if cancelled, want := cerr == nil, check > 0; cancelled != want || (operated.Load() == 0) != cancelled {
						t.Errorf("Cancel = %v, OnOperate called %d times", cerr, operated.Load())
					}
					_ = mc.Abort(context.Background())
				})
			})
		}
	}
}

// A goroutine of the report engine that is held takes no time from the
// publishers: a healthy one is not counted.
func TestServerClose_HeldReportEngineHealthySV(t *testing.T) {
	bad := 0
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			h := newHookServer(t, "sv/testdata/mu-9-2le.icd", "MUIED")
			e, err := h.srv.EnableSV(SVOptions{Transport: goose.NewHub().NewPort(goose.MAC{})})
			if err != nil {
				t.Fatal(err)
			}
			_ = e.SetEnabled(e.ControlBlocks()[0], true)
			h.srv.EnableReports()
			synctest.Wait()
			// a goroutine of the report engine held, as by a ReportBuffer
			release := make(chan struct{})
			h.srv.reportEngine.wg.Go(func() { <-release })
			h.srv.Close()
			st := h.srv.Stats()
			if st.PublisherCallsAbandoned != 0 {
				bad++
			}
			close(release)
			synctest.Wait()
		})
	}
	if bad > 0 {
		t.Errorf("a healthy SV publisher counted as abandoned in %d of 20 closes", bad)
	}
}

// The result of an OnExecute that returns after Close sends no
// CommandTermination on an association that stayed open and does not select
// an operate-many control again.
func TestControl_LateExecuteAfterCloseIsDiscarded(t *testing.T) {
	for range 20 { // a send that races the end of the server would win some
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			srv := specControlServer(t, specCF{operateMany: true}, func(s *Server) {
				mustRegister(t, s, "GGIO1.SPCTm", CtlModelSBOEnhanced, ControlHandler{
					OnExecute: func(context.Context, ControlRequest) error { <-release; return nil }})
			})
			c := controlClient(t, srv)
			ref := mustParseRef(t, ctlTm)
			if err := c.SelectWithValue(context.Background(), ref, boolParams(1)); err != nil {
				t.Fatal(err)
			}
			res := make(chan error, 1)
			go func() {
				_, err := c.OperateWait(context.Background(), ref, boolParams(1))
				res <- err
			}()
			time.Sleep(time.Second)
			srv.Close()
			close(release)
			synctest.Wait()
			for _, reg := range srv.controls {
				reg.mu.Lock()
				if reg.state != ctlUnselected || reg.timer != nil {
					t.Errorf("after the late result: state %v, timer %v; want unselected without one", reg.state, reg.timer != nil)
				}
				reg.mu.Unlock()
			}
			select {
			case err := <-res:
				t.Fatalf("a CommandTermination arrived for a result after Close (%v)", err)
			default:
			}
			_ = c.mmsClient.Abort(context.Background())
			if err := <-res; err == nil {
				t.Error("the operate was answered positively after its association ended")
			}
		})
	}
}

// A Select or Cancel whose callback returns after Close leaves the control
// unselected; the Select is refused because the server is closed.
func TestControl_LateSelectAndCancelAfterClose(t *testing.T) {
	for _, held := range []string{"OnSelect", "OnCancel"} {
		t.Run(held, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				hold := func(name string) func(context.Context, ControlRequest) error {
					return func(context.Context, ControlRequest) error {
						if held == name {
							<-release
						}
						return nil
					}
				}
				srv := specControlServer(t, specCF{}, func(s *Server) {
					mustRegister(t, s, "GGIO1.SPCTm", CtlModelSBOEnhanced, ControlHandler{OnSelect: hold("OnSelect"), OnCancel: hold("OnCancel")})
				})
				c := controlClient(t, srv)
				ref := mustParseRef(t, ctlTm)
				res := make(chan error, 1)
				go func() {
					err := c.SelectWithValue(context.Background(), ref, boolParams(1))
					if held == "OnCancel" && err == nil {
						err = c.Cancel(context.Background(), ref, CancelParams{CtlVal: BoolCtlVal(true), CtlNum: 1})
					}
					res <- err
				}()
				time.Sleep(time.Second)
				srv.Close()
				close(release)
				synctest.Wait()
				if err := <-res; (err != nil) != (held == "OnSelect") || err != nil && addCauseOf(err) == AddCauseObjectAlreadySelected {
					t.Errorf("the late %s answered %v", held, err)
				}
				for name, reg := range srv.controls {
					reg.mu.Lock()
					if reg.state != ctlUnselected {
						t.Errorf("%s: state %v after Close, want unselected", name, reg.state)
					}
					reg.mu.Unlock()
				}
				_ = c.mmsClient.Abort(context.Background())
			})
		})
	}
}

// An immediate operate that waits for RSYN Rel over Close does not start
// CheckSynchro when Rel becomes TRUE later.
func TestControl_SynchroWaitOverCloseStartsNoCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var called atomic.Int64
		count := func(context.Context, ControlRequest) error { called.Add(1); return nil }
		srv := checksServer(t, checksCF{}, CtlModelDirectNormal, ControlHandler{Synchrocheck: "RSYN1", SynchroTimeout: time.Minute,
			CheckSynchro: count, OnOperate: count})
		c := controlClient(t, srv)
		res := make(chan error, 1)
		go func() {
			res <- c.Operate(context.Background(), mustParseRef(t, ctlPos), posParams(1, true, CheckSynchroCheck))
		}()
		time.Sleep(time.Second)
		srv.Close()
		time.Sleep(time.Second)
		setStVal(srv, "RSYN1.Rel", mms.NewBoolean(true))
		if err := <-res; err == nil || called.Load() != 0 {
			t.Errorf("operate = %v, %d callbacks called after Close; want a refusal and none", err, called.Load())
		}
		_ = c.mmsClient.Abort(context.Background())
	})
}
