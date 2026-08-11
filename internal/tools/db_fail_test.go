package tools

import (
	"errors"
	"fmt"
	"regexp"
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

			// The CONDITION must still be named, which is the other half of what
			// criterion 3 asks for: retry-first tells the caller what to DO, this
			// tells them what happened, so "retry" alone is not a refusal a
			// caller can reason about.
			//
			// This bounds round 2's remedy. That remedy is a DELETION, and
			// nothing else in the repo notices how much gets deleted — verified:
			// reducing next to a bare "retry the call" passes all four packages.
			// So this guard, not the deletion's good intentions, is what keeps
			// the false sentence from being removed along with the true ones.
			//
			// It pins a property, not prose: any wording that names the lock is
			// fine, and no replacement text is mandated.
			if !strings.Contains(lower, "lock") {
				t.Errorf("next = %q never names the condition — a caller is told to retry "+
					"without being told WHAT happened, so it cannot tell a lock conflict "+
					"from a server fault. Name the lock; the wording is free", next)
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

// writeOutcomeClaims are the phrasings that would constitute a claim about
// whether the refused write LANDED. dbFail is not in a position to make any such
// claim, and round 1 established that it is false today rather than merely
// unproven:
//
//   - 13 of the 28 sites that route here wrap a call that attempts NO WRITE at
//     all, so there is no write whose fate could be reported. False by
//     construction, in every environment, whenever emitted.
//   - four writers return a POST-COMMIT read (store.go:286 CreateTask, :361
//     UpdateTask, :405 StartLane, :467 AdvanceStage), so a BUSY-family error can
//     surface from those AFTER the commit — false there too, despite them being
//     writers.
//   - the destructive pair is task_amend_brief.go:46 and task_create.go:39. A
//     caller that believes the advice and retries an amend that already
//     committed lands the SAME addendum twice: seq is COALESCE(MAX(seq),0)+1
//     (brief.go:47), so nothing collides, and ComposedBrief — what drift_check
//     and the coverage seat read as their contract — then carries it twice.
//
// This is deliberately a list of what must NOT appear rather than a required
// replacement string. The remedy is SUBTRACTION: delete the claim. Pinning an
// exact replacement would make the test demand that someone compose a new
// caller-facing promise, which is the opposite of the fix. Every entry below is
// a class, so a paraphrase of the deleted sentence does not slip through.
var writeOutcomeClaims = []struct {
	name string
	re   *regexp.Regexp
}{
	{"the write did not land / was never committed",
		regexp.MustCompile(`(?i)\b(did ?n[o']t|does ?n[o']t|was ?n[o']t|is ?n[o']t|were ?n[o']t|never|no|not)\s+((\w+|-)+\s+){0,2}(land|lands|landed|commit|commits|committed|written|write|writes|applied|apply|saved|stored|persist|persisted|inserted|insert|record|recorded)\b`)},
	{"the transaction rolled back",
		regexp.MustCompile(`(?i)\broll(ed|s|ing)?[ -]?back\b`)},
	{"retrying cannot duplicate / double the write",
		regexp.MustCompile(`(?i)\b(cannot|can ?n[o']t|could ?n[o']t|will ?n[o']t|wo ?n[o']t|may ?n[o']t|never|no|not)\s+((\w+|-)+\s+){0,2}(duplicat\w*|double|doubles|doubled|twice|repeat\w*|re-?appl\w*|re-?run\w*)\b`)},
	{"no partial effect was left behind",
		regexp.MustCompile(`(?i)\bpartial`)},
	{"the retry is safe / idempotent / harmless",
		regexp.MustCompile(`(?i)\b(safe|safely|safety|idempoten\w*|harmless|lossless)\b`)},
	{"the write was atomic / all-or-nothing / whole",
		regexp.MustCompile(`(?i)(\batomic\w*\b|\ball[- ]or[- ]nothing\b|\bin (its )?entirety\b|\bwholly\b|\bback whole\b)`)},
}

// TestDBFailContendedMakesNoWriteOutcomeClaim is the property, not the prose:
// whatever the contended `next` says, it must not tell the caller whether the
// write landed. Retry is the remedy and the refusal must lead with it (pinned by
// TestDBFailNamesContentionAndLeadsWithRetry above) — but the reason to retry
// cannot be a promise about the write's fate, because dbFail does not know it
// and at 13 of its 28 sites there was no write.
//
// The test names no required wording. It fails only on the PRESENCE of a
// write-outcome claim, so deleting the claim is sufficient to pass and composing
// a replacement is neither needed nor invited.
func TestDBFailContendedMakesNoWriteOutcomeClaim(t *testing.T) {
	// The whole BUSY family routes through IsContended's mask, so the property is
	// pinned for every code that can reach this branch.
	for _, code := range []int{5, 261, 517, 773} {
		t.Run(fmt.Sprintf("code %d", code), func(t *testing.T) {
			next := envString(t, dbFail(&contendedStub{code}), "next")

			var matched []string
			for _, claim := range writeOutcomeClaims {
				if m := claim.re.FindString(next); m != "" {
					matched = append(matched, fmt.Sprintf("%s (matched %q)", claim.name, m))
				}
			}
			if len(matched) > 0 {
				t.Errorf("the contended next makes %d claim(s) about whether the write landed:\n"+
					"\t%s\n"+
					"dbFail cannot know that. 13 of its 28 sites attempt no write at all, "+
					"and four writers (store.go:286, 361, 405, 467) return a post-commit read, "+
					"so the claim is false there — and a caller that believes it and retries "+
					"task_amend_brief doubles a brief addendum.\n"+
					"The remedy is to DELETE the claim; this test pins no replacement text.\n"+
					"next = %q",
					len(matched), strings.Join(matched, "\n\t"), next)
			}
		})
	}
}

// TestDBFailWriteOutcomeMatchersCatchTodaysText keeps the matchers above honest.
// A list of forbidden phrasings is only worth having if it actually recognises
// the sentence it was written for, so this pins that the matchers fire on the
// exact clause round 1 ruled out. It must keep passing after the deletion — it
// tests the matchers, not dbFail.
func TestDBFailWriteOutcomeMatchersCatchTodaysText(t *testing.T) {
	const shipped = "The write did not land and rolled back whole, so retrying cannot duplicate it."
	var caught []string
	for _, claim := range writeOutcomeClaims {
		if claim.re.MatchString(shipped) {
			caught = append(caught, claim.name)
		}
	}
	if len(caught) < 3 {
		t.Errorf("the matchers recognise only %d of the claims in round 1's clause (%v); "+
			"a screen that cannot see the sentence it exists to forbid guards nothing.\n"+
			"clause = %q", len(caught), caught, shipped)
	}
	t.Logf("round 1's clause trips %d matchers: %v", len(caught), caught)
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
