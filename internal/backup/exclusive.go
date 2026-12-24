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

// lockStuckGrace is added to the longest legitimate hold before a wait is
// reported.
const lockStuckGrace = 5 * time.Minute

// stuckAfter is how long one holder may keep the lock before a replica waiting
// for it reports it. The longest legitimate hold is a restore check, at
// verifyLimitFactor times the limit on a backup; a backup takes at most three.
func stuckAfter(limit time.Duration) time.Duration { return limit + lockStuckGrace }

// lockWaiter says when and how a wait for the lock is reported: first after
// after, then again every every for as long as the same holder keeps it. The
// interval runs from when a report falls due, not from when its alert is
// delivered, so a slow delivery does not push back the next one.
type lockWaiter struct {
	after  time.Duration
	every  time.Duration
	report func(ctx context.Context, summary string)
	now    func() time.Time // nil is time.Now
}

// reportEvery is the interval a stuck lock is reported at.
func reportEvery(interval time.Duration) time.Duration {
	if interval <= 0 {
		return DefaultInterval
	}
	return interval
}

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
// wait has no end: a holder that hangs without dying (a dead mount, which file
// calls do not leave) keeps the lock, so one that outlasts waiter.after is
// reported, and again every waiter.every, while the wait goes on. The context given to work is cancelled if the lock's session is lost. The server
// releases the lock when the session ends, however the replica stopped.
func withBackupLock(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, waiter lockWaiter, work func(context.Context, *lockHold) error) error {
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
	// Timed per holder, so a queue of replicas each taking its turn is not
	// mistaken for one that is stuck.
	clock := waiter.now
	if clock == nil {
		clock = time.Now
	}
	var holder int32
	var since, reported time.Time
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
		pid, err := advisorylock.SessionHolder(ctx, conn, advisorylock.Backup, 0)
		if err != nil {
			return err
		}
		now := clock()
		switch {
		case pid != holder:
			holder, since, reported = pid, now, time.Time{}
		case pid != 0 && now.Sub(since) >= waiter.after &&
			(reported.IsZero() || now.Sub(reported) >= waiter.every):
			reported = now
			summary := fmt.Sprintf("the backup lock has been held for more than %s; the replica holding it may be stuck", waiter.after)
			logger.Error("backup lock", "err", summary, "holder_pid", pid)
			waiter.report(ctx, summary)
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

// dueIn reports whether a scheduled run is due, given when the last one at its
// location succeeded and the time now. When it is not, wait is how long until
// one interval has passed since that success. A run is due from three quarters
// of the interval, so one that started late (it waited for the lock) does not
// push the next a whole interval away.
func dueIn(last, now time.Time, interval time.Duration) (wait time.Duration, due bool) {
	age := now.Sub(last)
	if age >= interval/4*3 {
		return 0, true
	}
	return interval - age, false
}
