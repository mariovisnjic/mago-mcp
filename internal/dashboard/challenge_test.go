package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// These tests close round 1's revise: the /healthz marker must PROVE
// possession of the nonce via a per-request challenge without disclosing it,
// so a local process that polled /healthz can't replay the secret after a
// port-swap; and the nonce is cleared when the holder's listener dies.

func httpGet(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return strings.TrimSpace(string(b))
}

// TestNonceNotServedInClear: /healthz must not echo the raw nonce — its body
// is a challenge-dependent proof, so two challenges yield two bodies and
// neither equals the nonce.
func TestNonceNotServedInClear(t *testing.T) {
	st := newStoreWithLane(t)
	if err := st.ClaimDashboard(context.Background(), "the-secret-nonce"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	peer := httptest.NewServer(New(st))
	t.Cleanup(peer.Close)

	a := httpGet(t, peer.URL+healthPath+"?c=challenge-A")
	b := httpGet(t, peer.URL+healthPath+"?c=challenge-B")
	if a == "the-secret-nonce" || b == "the-secret-nonce" {
		t.Error("/healthz served the raw nonce in clear — a poller could replay it")
	}
	if a == "" || a == b {
		t.Errorf("/healthz must answer per-challenge (a=%q b=%q)", a, b)
	}
}

// TestChallengeResponseAdoptsRealDashboardOnly: a real dashboard answering
// the challenge is adopted; a peer replaying the raw nonce is not.
func TestChallengeResponseAdoptsRealDashboardOnly(t *testing.T) {
	st := newStoreWithLane(t)
	if err := st.ClaimDashboard(context.Background(), "N"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	real := httptest.NewServer(New(st))
	t.Cleanup(real.Close)
	if !isMagoDashboard(st, real.URL) {
		t.Error("a real dashboard answering the challenge should be adopted")
	}
	replay := markerPeer(t, "N") // a plaintext-era attacker's captured nonce
	if isMagoDashboard(st, replay) {
		t.Error("a peer replaying the raw nonce must NOT be adopted")
	}
}

// TestNonceClearedWhenListenerDies: when the holder's listener dies, its nonce
// is cleared so a stale value can't authenticate anything.
func TestNonceClearedWhenListenerDies(t *testing.T) {
	st := newStoreWithLane(t)
	e := NewEnsurer(st, "127.0.0.1:0")
	if _, started, err := e.Ensure(); err != nil || !started {
		t.Fatalf("bind: started=%v err=%v", started, err)
	}
	if n, _ := st.DashboardNonce(context.Background()); n == "" {
		t.Fatal("binding should claim a nonce")
	}

	e.mu.Lock()
	ln := e.ln
	e.mu.Unlock()
	ln.Close() // the listener dies; serve() must clear our nonce

	deadline := time.Now().Add(3 * time.Second)
	for {
		if n, _ := st.DashboardNonce(context.Background()); n == "" {
			return // cleared
		}
		if time.Now().After(deadline) {
			t.Fatal("nonce not cleared after the holder's listener died")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestListenAndServeRefusesNonLoopback closes the coverage gap: the standalone
// path must refuse a non-loopback address without binding or claiming a nonce.
func TestListenAndServeRefusesNonLoopback(t *testing.T) {
	st := newStoreWithLane(t)
	err := ListenAndServe(st, "10.0.0.5:8787")
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("ListenAndServe(non-loopback) err = %v, want a loopback refusal", err)
	}
	if n, _ := st.DashboardNonce(context.Background()); n != "" {
		t.Error("a refused standalone bind must not claim a nonce")
	}
}

// TestListenAndServeRefusesLiveHolder pins defect (a)'s cell 6 (design
// report's state matrix): when a live mago dashboard already holds the
// target address, restarting the standalone binary (ListenAndServe) against
// the SAME store and the SAME address — the exact "restart ./mago-dash while
// an embedded server holds 8787" scenario from the brief — must not clobber
// the live holder's claim. Today ListenAndServe claims unconditionally
// BEFORE attempting to bind (serve.go:191 runs before :194), so it
// overwrites the live holder's nonce even though its own bind then fails —
// leaving an orphaned claim nobody holds, while the live holder keeps
// proving possession of its OWN (now-stale-to-the-store) in-memory nonce at
// /healthz forever after, and its eventual compare-and-clear release
// silently no-ops since the row no longer matches.
func TestListenAndServeRefusesLiveHolder(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()

	// The live holder: a real dashboard, backed by the SAME store —
	// production reality, both binaries point at one sqlite file — claims
	// first and is genuinely serving /healthz.
	if err := st.ClaimDashboard(ctx, "live-holder-nonce"); err != nil {
		t.Fatalf("claim (live holder): %v", err)
	}
	live := httptest.NewServer(New(st))
	t.Cleanup(live.Close)
	addr := strings.TrimPrefix(live.URL, "http://")

	before, err := st.DashboardNonce(ctx)
	if err != nil || before == "" {
		t.Fatalf("live holder's claim not recorded: nonce=%q err=%v", before, err)
	}

	// A restarted standalone mago-dash targets the SAME address, on the SAME
	// store.
	err = ListenAndServe(st, addr)
	if err == nil {
		t.Fatal("ListenAndServe must refuse an address a live mago dashboard already holds")
	}
	// A raw OS bind error ("listen tcp ...: bind: address already in use")
	// means the live-peer case was never distinguished from an ordinary
	// squatter — the whole point of acceptance criterion 2's "clean message,
	// not a stolen claim".
	if strings.Contains(err.Error(), "bind:") {
		t.Errorf("ListenAndServe returned a raw OS bind error instead of a distinguishable live-peer refusal: %v", err)
	}

	after, err := st.DashboardNonce(ctx)
	if err != nil {
		t.Fatalf("read nonce after refusal: %v", err)
	}
	if after != before {
		t.Errorf("a losing ListenAndServe call clobbered the live holder's claim: before=%q after=%q", before, after)
	}
}

// TestListenAndServeReclaimsFromDeadHolder pins defect (a)'s cell 5/2: a
// stale claim left by a crashed holder (nobody actually holds the OS port
// behind it) must not block a fresh bind — reclaiming is just an ordinary
// successful listen followed by an overwriting claim, since a dead holder's
// OS-level listener disappears with its process. Per the design report this
// already passes today (the ordering bug is latent whenever the bind was
// always going to succeed regardless of when the claim runs) — kept here as
// regression coverage for the reordered fix, not as new red evidence.
func TestListenAndServeReclaimsFromDeadHolder(t *testing.T) {
	st := newStoreWithLane(t)
	ctx := context.Background()

	stale := "stale-nonce-from-a-crashed-holder"
	if err := st.ClaimDashboard(ctx, stale); err != nil {
		t.Fatalf("seed stale claim: %v", err)
	}
	// No listener behind it: whatever process claimed `stale` is gone.

	errCh := make(chan error, 1)
	go func() { errCh <- ListenAndServe(st, "127.0.0.1:0") }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		select {
		case err := <-errCh:
			t.Fatalf("ListenAndServe returned early instead of blocking to serve: %v", err)
		default:
		}
		nonce, err := st.DashboardNonce(ctx)
		if err != nil {
			t.Fatalf("read nonce: %v", err)
		}
		if nonce != "" && nonce != stale {
			return // reclaimed: a fresh nonce replaced the crashed holder's stale one
		}
		if time.Now().After(deadline) {
			t.Fatalf("ListenAndServe never reclaimed the dead holder's stale claim (nonce still %q)", nonce)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
