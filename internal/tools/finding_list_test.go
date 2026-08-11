package tools

import (
	"fmt"
	"reflect"
	"regexp"
	"testing"
)

// TestAdvertisedFindingLimitsMatchTheConstants pins the two CALLER-FACING
// statements of the `limit` ceilings to the constants that enforce them. This is
// the assertion the round's recurrence was waiting for: the ceilings moved from a
// single 200 to 120 lean / 50 full, and the tool description went on advertising
// "max 200" for a whole round because nothing could see the prose and the
// constants at once — the black-box suite cannot, the unexported constants being
// invisible from package tests, and the prose is what a caller believes.
//
// So it lives in package tools, and it reads both statements: the description a
// caller reads before choosing `limit`, and the jsonschema tag the SDK ships with
// the parameter itself. A wrong number in either is a caller told to pass a value
// that is refused, or told a value is refused when it is not.
//
// WHY THE TAG NEEDS AN ASSERTION AT ALL, which is the asymmetry between the two
// surfaces: a struct tag is part of the type and must be a constant literal, so
// the number in it can only ever be hand-copied and only a test can compare it to
// the constant. The description is a FUNCTION — it could Sprintf the constants and
// then need no assertion, because there would be nothing left to disagree. That
// restructuring is available and is the stronger fix for that one surface; it is
// not available for the tag, so this test has to exist either way and covers both.
//
// AND WHY MatchString RATHER THAN Contains, which is what this assertion got wrong
// the first time: `Contains(text, fmt.Sprint(want))` is one-sided and open on the
// harmful side. It catches a number that SHRANK and passes any superstring, so
// 120 -> 1200 and "default 50" -> "default 500" both stay green — and advertising
// a ceiling HIGHER than the one enforced is precisely the direction that refuses a
// caller doing what the prose said. Word boundaries alone are still not enough:
// swapping the two ceilings leaves both numbers present and both bounded, so the
// pattern has to assert the ASSOCIATION between each number and the projection it
// governs, which is the thing a caller actually reads off these strings.
func TestAdvertisedFindingLimitsMatchTheConstants(t *testing.T) {
	limit, ok := reflect.TypeOf(findingListInput{}).FieldByName("Limit")
	if !ok {
		t.Fatalf("findingListInput has no Limit field — the tag this pins is gone")
	}
	for _, surface := range []struct{ what, text string }{
		{"finding_list's tool description (tools.go's registration calls findingListDescription)", findingListDescription()},
		{"findingListInput.Limit's jsonschema tag", limit.Tag.Get("jsonschema")},
	} {
		for _, c := range []struct {
			name, claim, pattern string
			want                 int
		}{
			{"maxFindingLimitLean", "the lean ceiling", fmt.Sprintf(`\b%d\b at (detail=)?lean`, maxFindingLimitLean), maxFindingLimitLean},
			{"maxFindingLimitFull", "the full ceiling", fmt.Sprintf(`\b%d\b at (detail=)?full`, maxFindingLimitFull), maxFindingLimitFull},
			{"defaultFindingLimit", "the default", fmt.Sprintf(`defaults? (to )?\b%d\b`, defaultFindingLimit), defaultFindingLimit},
		} {
			if !regexp.MustCompile(c.pattern).MatchString(surface.text) {
				t.Errorf("%s never states %s as %s (%d) — no match for `%s`:\n%q\n"+
					"an advertised ceiling that is not pinned to the constant enforcing it is the one this task "+
					"already shipped wrong: a caller reads the prose, passes what it says, and is refused",
					surface.what, c.claim, c.name, c.want, c.pattern, surface.text)
			}
		}
	}
}

// TestEveryNumberFindingListAdvertisesIsOneOfItsConstants closes the gap the test
// above is shaped to leave open. That one asserts three CLAIMS are present and
// correct; it is silent about every OTHER number in the same two strings, and a
// number nothing looks at is exactly how "max 200" survived a whole round.
//
// maxFindingLimitAny is the live instance: advertised twice — once in the Limit
// tag ("whose 120 is the highest ceiling there is") and once in the description
// ("past the highest ceiling (120)") — and pinned by nothing, because neither
// statement matches any of the three patterns above. The fix for that pair is
// DELETION and DERIVATION, not a fourth hand-written pattern: a struct tag must be
// a constant literal, so the tag's redundant claim goes away; a description is a
// function, so its claim can Sprintf the constant and have nothing left to
// disagree with.
//
// What survives as a test is the enumerating form of the same worry, which needs
// no per-claim pattern and cannot itself go stale: every integer literal a caller
// reads off these two surfaces must be one of the constants that enforce them. A
// number that is not is either a claim about a constant, hand-copied (M11's
// shape), or a bound this tool does not have.
func TestEveryNumberFindingListAdvertisesIsOneOfItsConstants(t *testing.T) {
	limit, ok := reflect.TypeOf(findingListInput{}).FieldByName("Limit")
	if !ok {
		t.Fatalf("findingListInput has no Limit field — the tag this reads is gone")
	}
	known := map[string]string{
		fmt.Sprint(defaultFindingLimit): "defaultFindingLimit",
		fmt.Sprint(maxFindingLimitLean): "maxFindingLimitLean",
		fmt.Sprint(maxFindingLimitFull): "maxFindingLimitFull",
		fmt.Sprint(maxFindingLimitAny):  "maxFindingLimitAny",
	}
	for _, surface := range []struct{ what, text string }{
		{"finding_list's tool description (tools.go's registration calls findingListDescription)", findingListDescription()},
		{"findingListInput.Limit's jsonschema tag", limit.Tag.Get("jsonschema")},
	} {
		for _, n := range regexp.MustCompile(`\d+`).FindAllString(surface.text, -1) {
			if _, pinned := known[n]; !pinned {
				t.Errorf("%s advertises the number %s, which is none of this tool's constants (%v):\n%q\n"+
					"a caller reads `limit` off this string. A number here is either one of the constants that "+
					"enforce it — in which case it belongs to that constant and has to move with it — or a bound "+
					"finding_list does not have, which is the \"max 200\" this task already shipped for a round",
					surface.what, n, known, surface.text)
			}
		}
	}
}
