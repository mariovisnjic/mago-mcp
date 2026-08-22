package dashboard

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// healthPath is the endpoint one mago process probes to recognize another's
// dashboard. It does not serve the nonce — it PROVES possession of it: given
// a caller's per-request challenge `c`, it returns HMAC(nonce, c). The nonce
// (claimed in the store, migration 0014) never crosses the wire, so a local
// process that polls /healthz cannot learn it and replay it after a port-swap.
const healthPath = "/healthz"

// newNonce returns an unforgeable per-process token (also used as the probe
// challenge).
func newNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is near-impossible; log it, because the
		// time-derived fallback is guessable — a degraded token, not a
		// silent one.
		log.Printf("dashboard: crypto/rand unavailable, using a weak time-derived nonce: %v", err)
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// healthResponse is the proof the port-holder returns for a challenge: the
// HMAC of the challenge under the nonce. Both the /healthz handler and the
// adopter compute it — the adopter from the store's expected nonce — and
// compare, so the nonce itself is never disclosed.
func healthResponse(nonce, challenge string) string {
	mac := hmac.New(sha256.New, []byte(nonce))
	mac.Write([]byte(challenge))
	return hex.EncodeToString(mac.Sum(nil))
}

// isLoopbackAddr reports whether a listen address is loopback-only. The
// dashboard serves the source tree and working-tree diffs unauthenticated, so
// a non-loopback bind is refused. A host-less ":port" binds ALL interfaces at
// the OS level — identical to "0.0.0.0:port" below, which this function
// correctly rejects — so it is NOT loopback-safe by itself; the documented
// "convenient shorthand for loopback" meaning is normalizeHostlessAddr's job,
// applied BEFORE an address ever reaches this predicate.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// normalizeHostlessAddr rewrites a host-less ":port" address to the explicit
// loopback address it is documented to mean (scripts/mago-statusline.sh:16-17
// already does this before probing). net.Listen binds a host-less address to
// ALL interfaces, so without this rewrite it would silently mean the same
// thing as "0.0.0.0:port" — an already-explicit address, loopback or not, is
// passed through unchanged; fixing an explicit non-loopback host is
// isLoopbackAddr's refusal to make, not this helper's job.
func normalizeHostlessAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "" {
		return addr
	}
	return "127.0.0.1:" + port
}

// Ensurer owns the "dashboard is up while mago runs" guarantee. The MCP
// server holds one and the lane tools consult it whenever they hand out a
// dashboard link; it serves the dashboard from this process when the port is
// free, or adopts a live mago dashboard (a standalone mago-dash, another
// session) already holding it.
type Ensurer struct {
	store *store.Store
	addr  string
	probe func(base string) bool // adopted-peer check; injectable for tests

	mu    sync.Mutex
	owned bool         // this process holds the listener
	ln    net.Listener // our listener while owned
	url   string       // last known base URL; "" = unavailable
	nonce string       // the nonce we claimed while owned (for compare-and-clear on death)
}

// NewEnsurer builds an Ensurer for the dashboard at addr, backed by st.
func NewEnsurer(st *store.Store, addr string) *Ensurer {
	e := &Ensurer{store: st, addr: addr}
	e.probe = func(base string) bool { return isMagoDashboard(st, base) }
	return e
}

// Ensure returns the dashboard base URL, starting or adopting the dashboard
// as needed. started reports whether THIS call bound the listener. An error
// means the dashboard is unavailable right now (callers omit their link
// rather than hand out a dead one).
//
// Nothing here is remembered as final: an adopted peer is re-probed on every
// call and a dead one replaced by re-binding the freed port; an unavailable
// port is retried; our own listener's death (recorded by serve below) heals
// the same way. That is the guarantee — a link handed out is a live link.
func (e *Ensurer) Ensure() (url string, started bool, err error) {
	e.mu.Lock()
	owned, cached := e.owned, e.url
	e.mu.Unlock()

	// We hold the listener: alive by construction (a death flips owned off
	// via serve, and the very next call heals).
	if owned {
		return cached, false, nil
	}
	// Adopted peer: verify it still serves — WITHOUT the lock held, so a
	// slow/black-holed peer's ~1s probe can't serialize every lane-tool call
	// behind it. A dead peer falls through to a fresh bind/adopt below.
	if cached != "" && e.probe(cached) {
		return cached, false, nil
	}
	// No live dashboard we know of — bind or adopt, from scratch.
	e.mu.Lock()
	defer e.mu.Unlock()
	// Another goroutine may have bound while we were probing unlocked.
	if e.owned {
		return e.url, false, nil
	}
	return e.attempt()
}

// bindResult is what listenAndClaim discovered. Exactly one of ln (on
// success) or one of the two error fields is set. bindErr and claimErr are
// kept distinct rather than folded into one error because they call for
// different reactions: a bindErr is worth probing for a live peer behind it
// (the port is taken by *something*); a claimErr means WE just held the port
// and released it again, so probing for a peer there is pointless — nothing
// changed at the address itself.
type bindResult struct {
	ln       net.Listener
	nonce    string
	bindErr  error
	claimErr error
}

// listenAndClaim binds addr and, only once that bind has actually succeeded,
// claims a fresh nonce for this process — listen first, claim second, in that
// order for BOTH the embedded Ensurer and the standalone binary, so neither
// can clobber a live holder's claim the way the standalone used to (defect
// (a): it used to claim before attempting to bind at all). What a listen
// failure MEANS — a live mago peer to adopt or refuse, an ordinary squatter,
// a dead port safe to reclaim — is left to the caller, since the embedded
// Ensurer and the standalone ListenAndServe react to it differently.
func listenAndClaim(ctx context.Context, st *store.Store, addr string) bindResult {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return bindResult{bindErr: err}
	}
	// This process now holds the port: claim an unforgeable nonce so an
	// adopter can authenticate us via the /healthz challenge.
	nonce := newNonce()
	if cerr := st.ClaimDashboard(ctx, nonce); cerr != nil {
		ln.Close()
		return bindResult{claimErr: fmt.Errorf("claim dashboard nonce: %w", cerr)}
	}
	return bindResult{ln: ln, nonce: nonce}
}

// attempt binds addr or adopts a live mago dashboard already holding it.
// Callers hold e.mu. A non-loopback addr is refused outright — the dashboard
// exposes the source tree and diffs unauthenticated.
func (e *Ensurer) attempt() (string, bool, error) {
	addr := normalizeHostlessAddr(e.addr)
	if !isLoopbackAddr(addr) {
		e.owned, e.ln, e.url = false, nil, ""
		return "", false, fmt.Errorf("refusing non-loopback dashboard address %q: it would serve source and diffs unauthenticated (use a 127.0.0.0/8 or ::1 address)", e.addr)
	}

	res := listenAndClaim(context.Background(), e.store, addr)
	if res.claimErr != nil {
		e.owned, e.ln, e.url, e.nonce = false, nil, "", ""
		return "", false, res.claimErr
	}
	if res.bindErr == nil {
		// ln.Addr() resolves a ":0" port to the real one.
		e.owned, e.ln, e.nonce = true, res.ln, res.nonce
		e.url = "http://" + res.ln.Addr().String()
		go e.serve(res.ln)
		return e.url, true, nil
	}

	url := "http://" + addr
	if e.probe(url) {
		e.owned, e.ln, e.url = false, nil, url
		return e.url, false, nil
	}
	e.owned, e.ln, e.url = false, nil, ""
	return "", false, fmt.Errorf("listen %s: %w (and it is not a mago dashboard we could reuse)", addr, res.bindErr)
}

// serve runs the dashboard on ln and, when the listener dies for any reason,
// records that death — so a later Ensure can heal instead of handing out a
// dead link.
func (e *Ensurer) serve(ln net.Listener) {
	err := http.Serve(ln, New(e.store))
	e.mu.Lock()
	nonce := e.nonce
	e.owned, e.ln, e.url, e.nonce = false, nil, "", ""
	e.mu.Unlock()
	// Compare-and-clear our claim so a stale nonce can't linger; a concurrent
	// rebind that already re-claimed keeps its nonce (the delete matches only
	// our own row).
	if nonce != "" {
		if rerr := e.store.ReleaseDashboard(context.Background(), nonce); rerr != nil {
			log.Printf("dashboard: release nonce: %v", rerr)
		}
	}
	log.Printf("dashboard: %v", err)
}

// ListenAndServe runs the standalone dashboard (the mago-dash binary): it
// refuses a non-loopback address, binds it and claims the port-holder nonce
// (via the same listenAndClaim helper attempt() above uses — listen first,
// claim only once the bind has actually won), then serves until the listener
// dies.
//
// Unlike the embedded Ensurer, which silently adopts a live peer it can't
// bind past, the standalone binary is a caller who explicitly asked to START
// a dashboard: when the address is already held by a live mago process, it
// refuses with a distinguishable error instead of clobbering that process's
// claim (defect (a) — the old code claimed BEFORE attempting to bind at all,
// so a losing standalone start would overwrite the live holder's nonce even
// though its own bind then failed). If the address is merely occupied by
// something else (no live mago answers /healthz there), the honest
// underlying bind error is surfaced instead — still without ever claiming.
func ListenAndServe(st *store.Store, addr string) error {
	addr = normalizeHostlessAddr(addr)
	if !isLoopbackAddr(addr) {
		return fmt.Errorf("refusing non-loopback dashboard address %q: it would serve source and diffs unauthenticated (use a 127.0.0.0/8 or ::1 address)", addr)
	}

	res := listenAndClaim(context.Background(), st, addr)
	if res.claimErr != nil {
		return res.claimErr
	}
	if res.bindErr == nil {
		return http.Serve(res.ln, New(st))
	}

	url := "http://" + addr
	if isMagoDashboard(st, url) {
		return fmt.Errorf("dashboard already served at %s by a live mago process — nothing to start", url)
	}
	return fmt.Errorf("listen %s: %w", addr, res.bindErr)
}

// isMagoDashboard reports whether base is serving OUR dashboard — it must
// PROVE possession of the expected nonce by answering a fresh random
// challenge with HMAC(nonce, challenge). The nonce (from the store) never
// leaves this process; a squatter that merely polled /healthz for a past
// challenge cannot answer a new one, and an unclaimed dashboard (empty
// expected nonce) is never adopted.
func isMagoDashboard(st *store.Store, base string) bool {
	want, err := st.DashboardNonce(context.Background())
	if err != nil || want == "" {
		return false
	}
	challenge := newNonce()
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get(base + healthPath + "?c=" + challenge)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	got := strings.TrimSpace(string(b))
	return resp.StatusCode == http.StatusOK && got != "" && got == healthResponse(want, challenge)
}
