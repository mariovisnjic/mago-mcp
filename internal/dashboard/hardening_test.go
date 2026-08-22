package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// These tests define task 9's three dashboard-hardening fixes:
// (1) the health marker is a per-process nonce carried in the store, so a
// squatter serving the old public constant is not adopted; (2) Ensure caches
// a positive probe for a short TTL so a slow peer can't serialize every call;
// (3) a non-loopback bind address is refused. Written before the
// implementation, per the workflow.

// markerPeer serves body at /healthz (the health marker an adopter checks).
func markerPeer(t *testing.T, body string) string {
	t.Helper()
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == healthPath {
			fmt.Fprint(w, body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(p.Close)
	return p.URL
}

func TestForgedMarkerNotAdopted(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()
	if err := st.ClaimDashboard(ctx, "secret-nonce-abc"); err != nil {
		t.Fatalf("claim dashboard: %v", err)
	}

	// None of these can answer the challenge (they serve a static body), so
	// none is adopted. (The positive — a real dashboard answering the
	// challenge — is TestChallengeResponseAdoptsRealDashboardOnly.)
	for _, body := range []string{"mago-dash ok", "secret-nonce-abc", "some-other-nonce"} {
		if isMagoDashboard(st, markerPeer(t, body)) {
			t.Errorf("a peer serving the static body %q must NOT be adopted", body)
		}
	}
}

func TestUnclaimedDashboardNotAdopted(t *testing.T) {
	st := newStoreWithLane(t) // no ClaimDashboard
	// Nothing has claimed the dashboard, so there is no expected nonce — no
	// peer may be adopted (an empty expected value must never match).
	peer := markerPeer(t, "")
	if isMagoDashboard(st, peer) {
		t.Error("with no claimed nonce, no peer should be adopted")
	}
}

// TestProbeRunsOutsideLock proves the adopted-peer re-probe (a network GET,
// up to 1s) does not hold e.mu — so a slow/black-holed peer can't serialize
// every lane-tool call behind it. A caller blocked in the probe must leave
// the lock free for others.
func TestProbeRunsOutsideLock(t *testing.T) {
	_, addr := fakePeer(t, "n")
	st := newStoreWithLane(t)
	if err := st.ClaimDashboard(context.Background(), "n"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	e := NewEnsurer(st, addr)
	// Seed a known adopted url so Ensure takes the re-probe path.
	e.mu.Lock()
	e.url = "http://" + addr
	e.mu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	e.probe = func(base string) bool {
		close(entered)
		<-release // block inside the probe
		return true
	}

	done := make(chan struct{})
	go func() { e.Ensure(); close(done) }()

	<-entered // Ensure is now blocked in the probe
	if !e.mu.TryLock() {
		close(release)
		t.Fatal("e.mu is held during the probe — a slow peer would serialize every call")
	}
	e.mu.Unlock()
	close(release)
	<-done
}

func TestNonLoopbackAddrRefused(t *testing.T) {
	e := NewEnsurer(newStoreWithLane(t), "10.0.0.5:8787")
	url, started, err := e.Ensure()
	if err == nil || started {
		t.Fatalf("a non-loopback addr must be refused, got url=%q started=%v err=%v", url, started, err)
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for _, c := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8787", true},
		{"127.0.0.5:1", true},
		{"[::1]:8787", true},
		{"localhost:8787", true},
		// A raw ":port" binds ALL interfaces at the OS level — the exact same
		// bind as "0.0.0.0:port" below — so by itself it is NOT loopback-safe.
		// The "convenient shorthand" UX (scripts/mago-statusline.sh:16-17
		// already rewrites ":port" to "127.0.0.1:port" before probing it)
		// belongs to a separate normalizeHostlessAddr step that runs BEFORE
		// this predicate, not to a special case inside it.
		{":8787", false},
		{"0.0.0.0:8787", false},
		{"10.0.0.5:8787", false},
		{"192.168.1.9:8787", false},
		{"example.com:8787", false},
	} {
		if got := isLoopbackAddr(c.addr); got != c.want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}

// TestNormalizeHostlessAddr pins task 159's chosen fix for defect (b): a
// host-less "(:port)" address is a documented, convenient shorthand for
// loopback (scripts/mago-statusline.sh:16-17 already treats it that way) —
// but it must be rewritten to an explicit "127.0.0.1:port" BEFORE it ever
// reaches isLoopbackAddr/net.Listen, not silently treated as already-safe.
// normalizeHostlessAddr does not exist yet (this is deliberate: it is the
// green-stage symbol), so this test's mere presence fails the package build
// today — that build failure IS the red evidence for this half of defect
// (b), captured separately from the runtime-failing cases below because a
// missing symbol blocks compilation of the whole package, not just this
// test.
func TestNormalizeHostlessAddr(t *testing.T) {
	for _, c := range []struct{ addr, want string }{
		{":8787", "127.0.0.1:8787"},
		// Already explicit — passed through unchanged, not double-rewritten.
		{"127.0.0.1:9000", "127.0.0.1:9000"},
		// An explicit non-loopback host is not this helper's job to fix — it
		// passes through unchanged and stays refused by isLoopbackAddr.
		{"0.0.0.0:8787", "0.0.0.0:8787"},
	} {
		if got := normalizeHostlessAddr(c.addr); got != c.want {
			t.Errorf("normalizeHostlessAddr(%q) = %q, want %q", c.addr, got, c.want)
		}
	}
}
