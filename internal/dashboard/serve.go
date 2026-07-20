package dashboard

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// healthPath/healthBody let one mago process recognize another's dashboard:
// StartBackground probes this endpoint before deciding a busy port is an error.
const (
	healthPath = "/healthz"
	healthBody = "mago-dash ok"
)

// StartBackground serves the dashboard on addr from a goroutine owned by the
// calling process. This is how the MCP server embeds it: the dashboard is up
// exactly as long as mago runs, with nothing extra to launch. If addr is
// already bound by another mago dashboard (a second session, or a standalone
// mago-dash), that one is reused instead of failing — every session then links
// to the same page. Returns the base URL and whether THIS process is serving.
func StartBackground(st *store.Store, addr string) (url string, started bool, err error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		// ln.Addr() rather than addr: it resolves a ":0" port to the real one.
		url = "http://" + ln.Addr().String()
		go func() {
			if serr := http.Serve(ln, New(st)); serr != nil {
				log.Printf("dashboard: %v", serr)
			}
		}()
		return url, true, nil
	}

	url = "http://" + addr
	if isMagoDashboard(url) {
		return url, false, nil
	}
	return "", false, fmt.Errorf("listen %s: %w (and it is not a mago dashboard we could reuse)", addr, err)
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
