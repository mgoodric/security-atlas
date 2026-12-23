package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/mgoodric/security-atlas/internal/backup"
)

func TestStartBackups(t *testing.T) {
	const dsn = "postgres://nobody@127.0.0.1:1/none?sslmode=disable"
	for name, tc := range map[string]struct {
		enabled string
		dsn     string
		want    bool
	}{
		"on by default": {dsn: dsn, want: true},
		"switched off":  {enabled: "false", dsn: dsn},
		"no database":   {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ATLAS_BACKUP_DIR", t.TempDir())
			t.Setenv("ATLAS_BACKUP_ENABLED", tc.enabled)
			t.Setenv("ATLAS_BACKUP_TARGET", "local")
			bcfg := backup.ConfigFromEnv()
			run, ctx := newRunGroup(context.Background())
			// Cancelled first, so a loop that starts returns at once.
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			if got := startBackups(ctx, run, logger, tc.dsn, bcfg); got != tc.want {
				t.Fatalf("startBackups = %v, want %v", got, tc.want)
			}
			run.wait()
		})
	}
}
