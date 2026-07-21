package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/mariovisnjic/mago-mcp/internal/store"
)

// maxSubjectRunes caps the subject in the status line — the line renders in
// a one-row strip under the Claude Code input, so it must stay short.
const maxSubjectRunes = 48

// statusLine composes the one-line /statusline body: the most recently
// updated open lane's id, stage, capped subject and deep link, plus a "+N"
// marker when more lanes are open — or nothing at all when none is (the
// status line stays clean between lanes; user decision 2026-07-21). The
// base derives from the request's Host, so whatever address reached this
// server is the address handed back. updated_at is second-granular
// (datetime('now')), so equal timestamps tie-break on the higher id — the
// later-created (or later-touched) lane.
func statusLine(lanes []store.Task, host string) string {
	if len(lanes) == 0 {
		return ""
	}
	base := "http://" + host

	active := lanes[0]
	for _, l := range lanes[1:] {
		if l.UpdatedAt > active.UpdatedAt || (l.UpdatedAt == active.UpdatedAt && l.ID > active.ID) {
			active = l
		}
	}

	// The subject renders into the operator's terminal — control runes
	// (escape sequences, bells, interior newlines) must never survive, or a
	// hostile subject clears screens, rewrites titles, or breaks the
	// one-line contract. Format and separator runes (Cf/Zl/Zp — bidi
	// overrides, zero-widths, line/para separators) go too: an unterminated
	// RLO would visually reverse the trusted lane link that follows the
	// subject. Sanitize at this compose boundary so every writer and every
	// pre-existing row is covered.
	subject := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, active.Subject))
	capped := string(subject)
	if len(subject) > maxSubjectRunes {
		capped = string(subject[:maxSubjectRunes]) + "…"
	}

	line := fmt.Sprintf("mago #%d [%s] %s %s/#lane-%d", active.ID, active.Stage, capped, base, active.ID)
	if n := len(lanes) - 1; n > 0 {
		line += fmt.Sprintf(" +%d", n)
	}
	return line
}

// serveStatusline is the /statusline handler: one ListLanes read, one plain
// line — cheap enough for a status-line poll.
func (s *Server) serveStatusline(w http.ResponseWriter, r *http.Request) {
	lanes, err := s.store.ListLanes(r.Context())
	if err != nil {
		http.Error(w, "read lanes: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if line := statusLine(lanes, r.Host); line != "" {
		fmt.Fprintln(w, line)
	}
}
