package tools

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Task 94's contract for dbFail, the single helper the 28 existing
// `reply.Fail("db-error", "check server logs, then retry", err.Error())` sites
// route through. Written before the implementation, per the workflow.
//
// The defect being fixed is a refusal that is untrue twice over. Every one of
// those 28 sites currently answers a lock conflict with:
//
//	reason=db-error
//	issues=["database is locked (5) (SQLITE_BUSY)"]
//	next="check server logs, then retry"
//
// Nothing is wrong with the server and there is nothing in the logs to find;
// and the retry that genuinely WOULD have worked is offered second, after the
// dead end. The repo already draws this distinction elsewhere —
// finding_resolve.go:53 takes care to say "Not a db-error — nothing is wrong
// with the server" for its already-closed refusal — but with the OPPOSITE
// polarity: already-closed means retrying will not help, contention means
// retrying IS the fix.
//
// The refusal stays reachable after the fix, so it cannot simply be deleted:
// busy_timeout is a timeout, not a lock, and three parallel seats each
// recording a 64 KB body can still exhaust 5000ms. The fix makes it rare, not
// impossible.
//
// These tests pin the STRUCTURE of the two branches, not their prose: which
// reason, and what order the remedies appear in. Wording is the implementer's.

// contendedStub reproduces the driver error's Code() behaviour so a contention
// error can be constructed here. modernc.org/sqlite's Error has unexported
// fields and no constructor, so a real one cannot be built outside the driver;
// see internal/store/contended_test.go for the full reasoning.
type contendedStub struct{ code int }

func (e *contendedStub) Error() string { return fmt.Sprintf("database is locked (%d)", e.code) }
func (e *contendedStub) Code() int     { return e.code }

// envString pulls a string field out of the envelope, failing loudly if it is
// missing or the wrong type.
func envString(t *testing.T, env map[string]any, key string) string {
	t.Helper()
	v, ok := env[key]
	if !ok {
		t.Fatalf("envelope has no %q field: %v", key, env)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("envelope %q = %v (%T), want a string", key, v, v)
	}
	return s
}

// envIssues pulls the issues list, which reply.Fail builds as []string.
func envIssues(t *testing.T, env map[string]any) []string {
	t.Helper()
	v, ok := env["issues"]
	if !ok {
		t.Fatalf("envelope has no issues field: %v", env)
	}
	ss, ok := v.([]string)
	if !ok {
		t.Fatalf("envelope issues = %v (%T), want []string", v, v)
	}
	return ss
}

// TestDBFailNamesContentionAndLeadsWithRetry: on a contention error the refusal
// must stop calling itself a db-error and must offer the retry FIRST.
func TestDBFailNamesContentionAndLeadsWithRetry(t *testing.T) {
	for _, code := range []int{5, 517} { // both codes observed live
		t.Run(fmt.Sprintf("code %d", code), func(t *testing.T) {
			err := error(&contendedStub{code})
			env := dbFail(err)

			if ok, _ := env["ok"].(bool); ok {
				t.Errorf("ok = true, want false — this is still a refusal: %v", env)
			}

			reason := envString(t, env, "reason")
			if reason == "db-error" {
				t.Errorf("reason = %q, but nothing is wrong with the server and there is "+
					"nothing in the logs — a lock conflict needs its own reason", reason)
			}
			if reason == "" {
				t.Error("reason is empty; the refusal must stay machine-readable")
			}

			next := envString(t, env, "next")
			lower := strings.ToLower(next)
			retryAt := strings.Index(lower, "retry")
			if retryAt < 0 {
				t.Fatalf("next = %q, but retry is the remedy for contention and must be "+
					"named in it", next)
			}
			// Retry must come FIRST. Today's text names the logs first, which
			// sends the caller to a dead end before the thing that works.
			for _, deadEnd := range []string{"log", "server logs"} {
				if at := strings.Index(lower, deadEnd); at >= 0 && at < retryAt {
					t.Errorf("next = %q mentions %q at %d, before retry at %d — "+
						"retry is the primary remedy and must be named first",
						next, deadEnd, at, retryAt)
				}
			}

			// The underlying error still has to reach the caller.
			issues := envIssues(t, env)
			if len(issues) == 0 {
				t.Fatalf("issues is empty; the refusal must still carry the detail: %v", env)
			}
			if !strings.Contains(strings.Join(issues, " "), err.Error()) {
				t.Errorf("issues = %v, want it to carry the underlying error %q", issues, err.Error())
			}
		})
	}
}

// TestDBFailLeavesGenericErrorsAlone: a genuine database failure — corruption,
// a full disk, a constraint bug — keeps exactly today's reply. The point of
// classifying contention is to stop mislabelling it, not to relabel everything.
func TestDBFailLeavesGenericErrorsAlone(t *testing.T) {
	err := errors.New("disk I/O error (10)")
	env := dbFail(err)

	if ok, _ := env["ok"].(bool); ok {
		t.Errorf("ok = true, want false: %v", env)
	}
	if reason := envString(t, env, "reason"); reason != "db-error" {
		t.Errorf("reason = %q, want %q — a real database failure is still a db-error",
			reason, "db-error")
	}
	if next := envString(t, env, "next"); next != "check server logs, then retry" {
		t.Errorf("next = %q, want the existing text %q unchanged",
			next, "check server logs, then retry")
	}
	issues := envIssues(t, env)
	if len(issues) != 1 || issues[0] != err.Error() {
		t.Errorf("issues = %v, want exactly [%q]", issues, err.Error())
	}
}
