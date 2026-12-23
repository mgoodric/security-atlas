package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/mgoodric/security-atlas/internal/backup"
	atlasotel "github.com/mgoodric/security-atlas/internal/observability/otel"
)

// startBackups starts the backup and restore-verification loops in run. It
// starts nothing without a migrator DSN or with backups switched off, and
// reports whether it started them.
func startBackups(ctx context.Context, run *runGroup, logger *slog.Logger, migratorURL string, bcfg backup.Config) bool {
	if migratorURL == "" || !bcfg.Enabled {
		return false
	}
	bkCtx, bkCancel := context.WithTimeout(context.Background(), 10*time.Second)
	bkPool, err := atlasotel.NewTracedPool(bkCtx, migratorURL)
	bkCancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "atlas: backup pool: %v\n", err)
		return false
	}
	target, terr := backup.BuildTarget(context.Background(), bcfg, os.Getenv("ATLAS_BACKUP_S3_ENDPOINT"))
	if terr != nil {
		fmt.Fprintf(os.Stderr, "atlas: backup target: %v\n", terr)
		bkPool.Close()
		return false
	}
	backuper := backup.NewBackuper(bkPool, target, bcfg, logger)
	verifier := backup.NewVerifier(bkPool, target, migratorURL, bcfg.MaintenanceDB, logger)
	verifier.SetBackupLimit(bcfg.MaxDuration)
	// D9 / AC-6: on a failure, raise an in-app notification that
	// composes with the slice-445 email channel. Targets the
	// configured alert tenant + recipient (defaults to the
	// bootstrap tenant); inert (log-only) when unconfigured.
	alertTenant, alertRecipient := backup.AlertConfigFromEnv(os.LookupEnv)
	alerter := backup.NewNotificationAlerter(bkPool, alertTenant, alertRecipient, logger)
	backuper.SetAlertHook(alerter)
	verifier.SetAlertHook(alerter)
	// Both loops share bkPool; close it only once both have
	// returned (they both stop on ctx cancel). An inner WaitGroup
	// coordinates the single close without a double-close race.
	var bkWG sync.WaitGroup
	bkWG.Add(2)
	run.add(func() {
		bkWG.Wait()
		bkPool.Close()
	})
	go func() {
		defer bkWG.Done()
		fmt.Fprintf(os.Stderr, "atlas: backup scheduler ticking every %s (target=%s)\n",
			bcfg.Interval.String(), bcfg.TargetKind)
		backuper.RunBackup(ctx, bcfg.Interval)
	}()
	go func() {
		defer bkWG.Done()
		select {
		case <-backuper.FirstSweep():
		case <-ctx.Done():
			return
		}
		fmt.Fprintf(os.Stderr, "atlas: restore-verification scheduler ticking every %s\n",
			bcfg.VerifyInterval.String())
		verifier.RunVerify(ctx, bcfg.VerifyInterval)
	}()
	return true
}
