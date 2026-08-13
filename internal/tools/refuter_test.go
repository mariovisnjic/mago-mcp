package tools

import (
	"reflect"
	"strings"
	"testing"
)

// Task 114: the refuter seat must be taught where the caller reads it — the
// checker parameter's own jsonschema tag, which the SDK ships with the
// parameter (the review_scope_test.go precedent). RED today.
func TestReviewReportCheckerTagNamesRefuter(t *testing.T) {
	checker, ok := reflect.TypeOf(reviewReportInput{}).FieldByName("Checker")
	if !ok {
		t.Fatalf("reviewReportInput has no Checker field — the tag this pins is gone")
	}
	tag := strings.ToLower(checker.Tag.Get("jsonschema"))
	if !strings.Contains(tag, "refuter") {
		t.Errorf("review_report's checker jsonschema tag does not name the refuter seat:\n%q\n"+
			"a checker agent reading only the parameter description cannot learn the fourth seat exists — "+
			"the tag is the caller-facing enum text (task 114)", tag)
	}
}
