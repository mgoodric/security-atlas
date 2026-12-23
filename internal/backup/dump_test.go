package backup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var errDiskFull = errors.New("disk full")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errDiskFull }

// fakeRows serves n rows of one value and records whether the query was
// already cancelled when it was closed. Unused pgx.Rows methods panic.
type fakeRows struct {
	pgx.Rows
	n              int
	scan           func(dest []any)
	value          string
	valueErr       error
	ctx            context.Context
	cancelledFirst *bool
}

func (r *fakeRows) Next() bool { r.n--; return r.n >= 0 }
func (r *fakeRows) Err() error { return nil }
func (r *fakeRows) Scan(dest ...any) error {
	r.scan(dest)
	return nil
}
func (r *fakeRows) Values() ([]any, error) { return []any{r.value}, r.valueErr }
func (r *fakeRows) Close() {
	if r.cancelledFirst != nil {
		*r.cancelledFirst = r.ctx.Err() != nil
	}
}

type queryFunc func(ctx context.Context, sql string) *fakeRows

func (f queryFunc) Query(ctx context.Context, sql string, _ ...any) (pgx.Rows, error) {
	return f(ctx, sql), nil
}

// The header of an empty database is smaller than the buffer, so the final
// flush is the only write.
func TestDumpFailsWhenTheFinalFlushFails(t *testing.T) {
	t.Parallel()
	empty := queryFunc(func(context.Context, string) *fakeRows { return &fakeRows{} })
	if err := dumpSnapshot(context.Background(), empty, failingWriter{}); !errors.Is(err, errDiskFull) {
		t.Fatalf("err = %v, want the write error", err)
	}
}

func TestDumpCancelsTheQueryWhenARowFails(t *testing.T) {
	t.Parallel()
	errBadRow := errors.New("bad row")
	for name, tc := range map[string]struct {
		valueErr error
		want     error
	}{
		"the write fails":   {nil, errDiskFull},
		"the row is broken": {errBadRow, errBadRow},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var cancelled bool
			q := queryFunc(func(ctx context.Context, sql string) *fakeRows {
				if strings.Contains(sql, "pg_attribute") {
					return &fakeRows{n: 1, scan: func(dest []any) {
						*dest[0].(*string), *dest[1].(*string) = "c", "text"
					}}
				}
				return &fakeRows{n: 3, value: "v", valueErr: tc.valueErr, ctx: ctx, cancelledFirst: &cancelled}
			})
			if err := dumpTableData(context.Background(), q, failingWriter{}, "t"); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !cancelled {
				t.Fatal("rows were closed before the query was cancelled, so the rest of the table is read")
			}
		})
	}
}
