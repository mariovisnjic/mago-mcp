package dashboard

import (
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

// healthPath/healthBody let one mago process recognize another's dashboard:
// the Ensurer probes this endpoint before deciding a busy port is an error.
const (
	healthPath = "/healthz"
	healthBody = "mago-dash ok"
)

// Ensurer owns the "dashboard is up while mago runs" guarantee. The MCP
// server holds one and the lane tools consult it whenever they hand out a
// dashboard link; it serves the dashboard from this process when the port is
// free, or adopts a live mago dashboard (a standalone mago-dash, another
// session) already holding it.
type Ensurer struct {
	store *store.Store
	addr  string

	mu    sync.Mutex
	owned bool         // this process holds the listener
	ln    net.Listener // our listener while owned
	url   string       // last known base URL; "" = unavailable
}

// NewEnsurer builds an Ensurer for the dashboard at addr, backed by st.
func NewEnsurer(st *store.Store, addr string) *Ensurer {
	return &Ensurer{store: st, addr: addr}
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
	defer e.mu.Unlock()

	// We hold the listener: alive by construction (a death flips owned off
	// via serve, and the very next call heals).
	if e.owned {
		return e.url, false, nil
	}
	// Adopted peer: verify it still serves before handing out its link.
	if e.url != "" && isMagoDashboard(e.url) {
		return e.url, false, nil
	}
	// No live dashboard we know of — bind or adopt, from scratch.
	return e.attempt()
}

// attempt binds addr or adopts a live mago dashboard already holding it.
// Callers hold e.mu.
func (e *Ensurer) attempt() (string, bool, error) {
	ln, err := net.Listen("tcp", e.addr)
	if err == nil {
		// ln.Addr() rather than addr: it resolves a ":0" port to the real one.
		e.owned, e.ln = true, ln
		e.url = "http://" + ln.Addr().String()
		go e.serve(ln)
		return e.url, true, nil
	}

	url := "http://" + e.addr
	if isMagoDashboard(url) {
		e.owned, e.ln, e.url = false, nil, url
		return e.url, false, nil
	}
	e.owned, e.ln, e.url = false, nil, ""
	return "", false, fmt.Errorf("listen %s: %w (and it is not a mago dashboard we could reuse)", e.addr, err)
}

// serve runs the dashboard on ln and, when the listener dies for any reason,
// records that death — so a later Ensure can heal instead of handing out a
// dead link.
func (e *Ensurer) serve(ln net.Listener) {
	err := http.Serve(ln, New(e.store))
	e.mu.Lock()
	e.owned, e.ln, e.url = false, nil, ""
	e.mu.Unlock()
	log.Printf("dashboard: %v", err)
}

// isMagoDashboard reports whether base is serving our health endpoint.
func isMagoDashboard(base string) bool {
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get(base + healthPath)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	return resp.StatusCode == http.StatusOK && strings.TrimSpace(string(b)) == healthBody
}
