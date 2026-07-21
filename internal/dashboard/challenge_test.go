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
