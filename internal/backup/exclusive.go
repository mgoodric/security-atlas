package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
)

// Backups, rotation and restore checks run under one advisory lock, so only one
// replica at a time touches a target (#3323). It is a session lock on its own
// connection: the transaction-scoped form the other jobs use would leave a
// transaction open for as long as a backup takes.

// Vars so tests can shorten them.
var (
	lockPollInterval = 5 * time.Second
	lockPingInterval = 10 * time.Second
)

const lockPingTimeout = 10 * time.Second

// errLockLost cancels the work when the lock's session is gone.
var errLockLost = errors.New("backup: lost the backup lock")

// lockHold is the session that holds the backup lock.
type lockHold struct {
	mu   sync.Mutex
	conn *pgx.Conn
}

// check reports whether the session, and so the lock, is still there.
func (h *lockHold) check() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), lockPingTimeout)
	defer cancel()
	if err := h.conn.Ping(ctx); err != nil {
		return errors.Join(errLockLost, err)
	}
	return nil
}

// withBackupLock waits for the backup lock and runs work while holding it. The
// context given to work is cancelled if the lock's session is lost. The server
// releases the lock when the session ends, however the replica stopped.
func withBackupLock(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, work func(context.Context, *lockHold) error) error {
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return fmt.Errorf("backup: connect for the backup lock: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), lockPingTimeout)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	// A replica that vanishes without closing its socket (a lost node) would
	// otherwise keep the lock until the server's TCP timeout, hours by default.
	if _, err := conn.Exec(ctx, `SET tcp_keepalives_idle = 30; SET tcp_keepalives_interval = 10; SET tcp_keepalives_count = 6`); err != nil {
		return fmt.Errorf("backup: set keepalives for the backup lock: %w", err)
	}

	// Polled, not blocked on: a statement waiting for a lock holds a snapshot,
	// which would hold back vacuum for as long as the other replica's run.
	for waited := false; ; waited = true {
		got, err := advisorylock.TrySessionLock(ctx, conn, advisorylock.Backup, 0)
		if err != nil {
			return err
		}
		if got {
			break
		}
		if !waited {
			logger.Info("backup: waiting for another replica to finish")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPollInterval):
		}
	}

	hold := &lockHold{conn: conn}
	workCtx, cancel := context.WithCancelCause(ctx)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(lockPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := hold.check(); err != nil {
					logger.Error("backup lock", "err", err.Error())
					cancel(err)
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
		cancel(nil)
		// Unlocked here, not by Close, so the next replica need not wait for
		// the server to end the session.
		unlockCtx, done := context.WithTimeout(context.Background(), lockPingTimeout)
		defer done()
		_ = advisorylock.SessionUnlock(unlockCtx, conn, advisorylock.Backup, 0)
	}()
	return work(workCtx, hold)
}

// alertContext is for raising a failure alert. A run cancelled because it lost
// the lock must still alert; one cancelled by a shutdown does not.
func alertContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if errors.Is(context.Cause(ctx), errLockLost) {
		return recordContext(ctx)
	}
	return ctx, func() {}
}

// dueAfter is how old the last success must be before a scheduled run repeats
// it. Short of the whole interval, so a run that started late (it waited for
// the lock) does not push the next one a whole tick away.
func dueAfter(interval time.Duration) time.Duration { return interval / 4 * 3 }
