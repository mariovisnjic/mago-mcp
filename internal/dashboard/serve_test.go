package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// These tests define the self-healing contract: Ensure is consulted every
// time a lane tool hands out a dashboard link, and must return a LIVE url —
// re-binding or re-probing as needed — or an error, never a dead link. They
// cover the three ways the startup-time answer goes stale: an adopted peer
// dies, a foreign port-holder frees the port, our own listener dies.

// fakePeer serves the given health-marker nonce like a real dashboard would,
// on its own port; tests adopt it and then kill it.
func fakePeer(t *testing.T, nonce string) (*httptest.Server, string) {
	t.Helper()
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == healthPath {
			fmt.Fprintln(w, nonce)
			return
		}
		http.NotFound(w, r)
	}))
	return peer, strings.TrimPrefix(peer.URL, "http://")
}

// ensureLive asserts Ensure returns a url that actually serves the dashboard.
func ensureLive(t *testing.T, e *Ensurer) string {
	t.Helper()
	url, _, err := e.Ensure()
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !isMagoDashboard(e.store, url) {
		t.Fatalf("Ensure returned a dead link: %s", url)
	}
	return url
}

func TestEnsureRebindsAfterAdoptedPeerDies(t *testing.T) {
	// A real dashboard peer (answers the /healthz challenge) on the shared
	// store, so it can be adopted.
	st := newStoreWithLane(t)
	if err := st.ClaimDashboard(context.Background(), "peer-nonce"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	peer := httptest.NewServer(New(st))
	addr := strings.TrimPrefix(peer.URL, "http://")
	e := NewEnsurer(st, addr)

	if url, started, err := e.Ensure(); err != nil || started {
		t.Fatalf("adopt peer: url=%q started=%v err=%v", url, started, err)
	}

	// The peer dies (yesterday's incident: standalone killed mid-session).
	// The next handout must re-bind the freed port and serve, not return the
	// remembered — now dead — link.
	peer.Close()
	ensureLive(t, e)
}

func TestEnsureRecoversWhenForeignPortFrees(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("hello"))
	}))
	addr := strings.TrimPrefix(foreign.URL, "http://")
	e := NewEnsurer(newStoreWithLane(t), addr)

	if _, _, err := e.Ensure(); err == nil {
		t.Fatal("Ensure should refuse a foreign port-holder")
	}

	// The squatter leaves; "unavailable" must not be a life sentence.
	foreign.Close()
	ensureLive(t, e)
}

func TestEnsureHealsAfterOwnListenerDies(t *testing.T) {
	e := NewEnsurer(newStoreWithLane(t), "127.0.0.1:0")
	if _, started, err := e.Ensure(); err != nil || !started {
		t.Fatalf("first Ensure should bind: started=%v err=%v", started, err)
	}

	// Kill our own listener; the death lands asynchronously (http.Serve
	// returns on its own goroutine), so healing is required only eventually.
	e.mu.Lock()
	ln := e.ln
	e.mu.Unlock()
	ln.Close()

	deadline := time.Now().Add(3 * time.Second)
	for {
		url, _, err := e.Ensure()
		if err == nil && isMagoDashboard(e.store, url) {
			return // healed
		}
		if time.Now().After(deadline) {
			t.Fatalf("dashboard did not heal after listener death (url=%q err=%v)", url, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
