package eval

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// #3263: a time limit spent while the module compiles logs the text
// controls.md tells operators to look for.
func TestEvalRegoQuery_CompileTimeoutLogsTheDocumentedText(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	// OPA's prepare does not notice a spent deadline by itself, so the module
	// is one that does not compile: the run is over its limit at that step.
	_, err := evalRegoQuery(ctx, "package evidence\n\nresult := ", nil, time.Now())
	if !errors.Is(err, ErrTimeout) || !strings.Contains(err.Error(), "compile: timed out after 5s") {
		t.Fatalf("err = %v", err)
	}
}
