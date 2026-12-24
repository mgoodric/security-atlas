package redact

// Re-applying a kind's current rules to an encoded payload on read. Every
// read surface that shows a payload uses this.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// WithheldNote tells a reader the payload exists but is not shown.
const WithheldNote = "payload withheld: its redaction rules could not be applied"

// Lookup returns the x-redaction-rules for an evidence kind and schema
// version. schemaregistry.Service satisfies it.
type Lookup interface {
	RedactionRulesFor(ctx context.Context, tenantID, kind, version string) ([]string, error)
}

type txKey struct{}

// WithTx marks ctx as running inside tx. A Lookup that reads the database
// then reads on tx: taking a second pooled connection while holding one can
// exhaust the pool. tx must belong to the tenant the lookup is for.
func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, tx)
}

// TxFrom returns the transaction WithTx put on ctx.
func TxFrom(ctx context.Context) (pgx.Tx, bool) {
	tx, ok := ctx.Value(txKey{}).(pgx.Tx)
	return tx, ok
}

// Current re-applies the kind's current rules to payload, a non-null JSON
// value. A payload read with no rules, or that is not an object, is
// returned as given. An error means the payload must not be shown.
func Current(ctx context.Context, l Lookup, tenantID, kind, version string, payload []byte) (json.RawMessage, error) {
	if kind == "" || version == "" {
		return nil, errors.New("record names no schema")
	}
	rules, err := l.RedactionRulesFor(ctx, tenantID, kind, version)
	if err != nil {
		return nil, fmt.Errorf("redaction lookup: %w", err)
	}
	if len(rules) == 0 {
		return payload, nil
	}
	var obj structpb.Struct
	if err := protojson.Unmarshal(payload, &obj); err != nil {
		if bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
			// The parser's message can quote the payload; keep it out.
			return nil, errors.New("redaction decode: stored object cannot be parsed")
		}
		// Not a JSON object, so no rule's field path can match.
		return payload, nil
	}
	redacted, err := Apply(&obj, rules)
	if err != nil {
		return nil, fmt.Errorf("redaction apply: %w", err)
	}
	b, err := protojson.Marshal(redacted)
	if err != nil {
		return nil, fmt.Errorf("redaction marshal: %w", err)
	}
	return b, nil
}
