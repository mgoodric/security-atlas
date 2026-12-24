package writeproposals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Not parallel: it swaps the default logger.
func TestRefusedValueLogsTheDatabaseTextAndNamesTheField(t *testing.T) {
	var log bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	for _, tc := range []struct {
		name, code, column, input, where string
	}{
		{"column the database names", "23502", "title", `{"title":null}`, "tool_input.title ("},
		{"column that is no input field", "23502", "tenant_id", `{"title":"t"}`, "in tool_input ("},
		{"NUL in text", "22021", "", `{"title":"a\u0000b"}`, "tool_input.title ("},
		{"NUL nested in jsonb", "22P05", "", `{"payload":{"statement":"\u0000"}}`, "tool_input.payload.statement ("},
		{"NUL in a list", "22P05", "", `{"child_risk_ids":["\u0000"]}`, "tool_input.child_risk_ids.[] ("},
		{"field unknown", "22003", "", `{"title":"a\u0000b"}`, "in tool_input ("},
	} {
		log.Reset()
		err := refusedValue(context.Background(), json.RawMessage(tc.input),
			&pgconn.PgError{Severity: "ERROR", Code: tc.code, ColumnName: tc.column, Message: "original database text"})
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), tc.where) {
			t.Errorf("%s: %v; want invalid input naming %q", tc.name, err, tc.where)
		}
		if strings.Contains(err.Error(), "original database text") {
			t.Errorf("%s: %v passes the database's text to the caller", tc.name, err)
		}
		if !strings.Contains(log.String(), "original database text") {
			t.Errorf("%s: log %q lacks the database's text", tc.name, log.String())
		}
	}
}
