// SPDX-License-Identifier: MIT

package iec61850

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	mms "github.com/otfabric/go-mms"
)

// silentFrom hands ln n connections from ip that send nothing.
func silentFrom(t *testing.T, ln *scriptedListener, ip string, n int) {
	t.Helper()
	for i := range n {
		_, st := loopbackPair(t)
		ln.results <- acceptResult{t: sourceTransport{Transport: st, addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000 + i}}}
		synctest.Wait()
	}
}

// serving runs srv.ListenAndServe on a new listener until the test ends.
func serving(t *testing.T, srv *Server) *scriptedListener {
	t.Helper()
	ln := newScriptedListener()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-served //nolint:errcheck // only its return is awaited
	})
	return ln
}

// One source that connects and sends nothing leaves places of
// MaxConnections for others, also when MaxConnections is small
// (since v1.38.0): its further connections are closed and counted, another
// source associates, and the source's places come back when its
// connections end.
func TestListenAndServe_SilentSourceLeavesPlaces(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    ServerOptions
		share   int
		refused uint64 // 0: go-mms ends the further ones itself
	}{
		{"MaxConnections 2", ServerOptions{MaxConnections: 2}, 1, 4},
		{"MaxConnections 5", ServerOptions{MaxConnections: 5}, 4, 4},
		{"share 1 of 40", ServerOptions{MaxConnections: 40, MMS: mms.ServerOptions{MaxAssociationsPerSource: 1}}, 10, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := acceptServer(t, tc.opts)
				ln := serving(t, srv)
				silentFrom(t, ln, "192.0.2.1", tc.opts.MaxConnections+3)
				if n := srv.Stats().Connections; n > tc.share {
					t.Errorf("one source holds %d connections, want at most %d", n, tc.share)
				}
				if n := srv.Stats().ConnectionsRefused; n != tc.refused {
					t.Errorf("ConnectionsRefused = %d, want %d, the ones beyond the share", n, tc.refused)
				}
				if err := dialFrom(t, ln, "192.0.2.2"); err != nil {
					t.Errorf("another source was refused: %v", err)
				}
			})
		})
	}
}

// A source that holds its share and connects again and again takes no
// place while its further connections are refused: a client accepted right
// behind them associates.
func TestListenAndServe_ReconnectingSourceTakesNoPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := acceptServer(t, ServerOptions{MaxConnections: 2})
		// The refused connections stay open until the client has
		// associated.
		release, n := make(chan struct{}), new(atomic.Int64)
		ln := serving(t, srv)
		t.Cleanup(func() { close(release) })
		silentFrom(t, ln, "192.0.2.1", 1)
		for i := range 10 {
			_, st := loopbackPair(t)
			from := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 50000 + i}
			ln.results <- acceptResult{t: sourceTransport{Transport: heldCloseTransport{st, n, release}, addr: from}}
		}
		if err := dialFrom(t, ln, "192.0.2.2"); err != nil {
			t.Errorf("a client behind connections being refused: %v", err)
		}
		// Each connection is refused on a goroutine of its own, which may
		// not have counted it yet when the client has associated.
		synctest.Wait()
		if st := srv.Stats(); st.Connections != 2 || st.ConnectionsRefused != 10 {
			t.Errorf("Stats = %+v, want 2 connections, 10 refused", st)
		}
	})
}

// The places of a source are given back when its connections end.
func TestListenAndServe_SourcePlacesGivenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := acceptServer(t, ServerOptions{MaxConnections: 3})
		ln := serving(t, srv)
		for range 5 {
			ct, st := loopbackPair(t)
			ln.results <- acceptResult{t: sourceTransport{Transport: st, addr: &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1}}}
			synctest.Wait()
			_ = ct.Close()
			synctest.Wait()
		}
		if st := srv.Stats(); st.Connections != 0 || st.ConnectionsRefused != 0 {
			t.Errorf("Stats = %+v, want no connection left and none refused", st)
		}
		srv.lnMu.Lock()
		defer srv.lnMu.Unlock()
		if len(srv.connsBy) != 0 || srv.connsServed != 0 {
			t.Errorf("left counted: %d, sources %v", srv.connsServed, srv.connsBy)
		}
	})
}

// addrFuncTransport is a transport whose RemoteAddr is addr.
type addrFuncTransport struct {
	mms.Transport
	addr func() net.Addr
}

func (a addrFuncTransport) RemoteAddr() net.Addr { return a.addr() }

// A RemoteAddr of an application's transport that does not return holds
// its own connection, not the accept loop; one that panics is recovered
// and counted, and its connection has no address.
func TestListenAndServe_RemoteAddrIsolated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := acceptServer(t, ServerOptions{MaxConnections: 5})
		ln := serving(t, srv)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		_, held := loopbackPair(t)
		ln.results <- acceptResult{t: addrFuncTransport{held, func() net.Addr { <-release; return nil }}}
		_, bad := loopbackPair(t)
		ln.results <- acceptResult{t: addrFuncTransport{bad, func() net.Addr { panic("no address") }}}
		synctest.Wait()
		if n := srv.Stats().CallbacksRecovered; n == 0 {
			t.Error("the panic of RemoteAddr was not counted")
		}
		if err := dialFrom(t, ln, "192.0.2.2"); err != nil {
			t.Errorf("association beside them: %v", err)
		}
	})
}

func TestConnSource(t *testing.T) {
	for remote, want := range map[string]string{
		"":                         "",
		"192.0.2.1:102":            "192.0.2.1/32",
		"[::ffff:192.0.2.1]:102":   "192.0.2.1/32",
		"[2001:db8:1:2::1]:102":    "2001:db8:1:2::/64",
		"[2001:db8:1:2:3::9]:4000": "2001:db8:1:2::/64",
		"2001:db8:1:2::1":          "2001:db8:1:2::/64",
		"192.0.2.1":                "192.0.2.1/32",
		"ied.example:102":          "ied.example",
		"/run/mms.sock":            "/run/mms.sock",
	} {
		if got := connSource(remote); got != want {
			t.Errorf("connSource(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestConnsPerSource(t *testing.T) {
	for _, tc := range []struct{ maxConns, share, want int }{
		{1024, 8, 24}, {1024, 100, 208}, {20, 8, 19}, {5, 4, 4}, {2, 1, 1}, {1, 1, 1},
	} {
		if got := connsPerSource(tc.maxConns, tc.share); got != tc.want {
			t.Errorf("connsPerSource(%d, %d) = %d, want %d", tc.maxConns, tc.share, got, tc.want)
		}
	}
}

// lockedBuffer is a buffer the log goroutine writes and the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Refused connections that wait for others to be closed are not reported
// as an accept loop that stopped: it goes on accepting.
func TestListenAndServe_NoFalseStopWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := new(lockedBuffer)
		srv := acceptServer(t, ServerOptions{MaxConnections: 2, Logger: slog.New(slog.NewTextHandler(log, nil))})
		release, n := make(chan struct{}), new(atomic.Int64)
		ln := serving(t, srv)
		silentFrom(t, ln, "192.0.2.1", 1)
		for i := range 8 {
			_, st := loopbackPair(t)
			from := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 50000 + i}
			ln.results <- acceptResult{t: sourceTransport{Transport: heldCloseTransport{st, n, release}, addr: from}}
		}
		synctest.Wait()
		if got := log.String(); strings.Contains(got, "accepting no connection") {
			t.Errorf("logged while connections are accepted:\n%s", got)
		} else if strings.Count(got, "its source holds its share") != 1 {
			t.Errorf("want one warning of the refused source:\n%s", got)
		}
		close(release)
	})
}
