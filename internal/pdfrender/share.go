// Fair shares of the render queue (#3271). One person, and one tenant, may
// hold only part of the slots and of the queue, and a freed slot goes to the
// waiting tenant, then person, served longest ago. Their last turn is
// remembered for one queue wait after they go idle, so one that exports again
// at once does not count as never served.
//
// Like the slots, the shares are per process: each replica counts its own.

package pdfrender

import (
	"context"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Default queue shares: how many renders one person, and one tenant, may have
// waiting for a slot. The default slot share is derived from the slot count
// (DefaultShares).
const (
	DefaultQueuePerPerson = 2
	DefaultQueuePerTenant = 4

	envMaxPerPerson   = "ATLAS_PDF_RENDER_MAX_PER_PERSON"
	envMaxPerTenant   = "ATLAS_PDF_RENDER_MAX_PER_TENANT"
	envQueuePerPerson = "ATLAS_PDF_RENDER_QUEUE_PER_PERSON"
	envQueuePerTenant = "ATLAS_PDF_RENDER_QUEUE_PER_TENANT"
)

// Shares bounds what one person and one tenant may hold at once.
type Shares struct {
	SlotsPerPerson int // renders running
	SlotsPerTenant int
	QueuePerPerson int // renders waiting for a slot
	QueuePerTenant int
}

// DefaultShares leaves one of slots free of any single person or tenant. With
// one slot there is nothing to leave.
func DefaultShares(slots int) Shares {
	share := max(slots-1, 1)
	return Shares{
		SlotsPerPerson: share,
		SlotsPerTenant: share,
		QueuePerPerson: DefaultQueuePerPerson,
		QueuePerTenant: DefaultQueuePerTenant,
	}
}

func (s Shares) clamp(slots int) Shares {
	s.SlotsPerPerson = min(max(s.SlotsPerPerson, 1), slots)
	s.SlotsPerTenant = min(max(s.SlotsPerTenant, 1), slots)
	s.QueuePerPerson = max(s.QueuePerPerson, 0)
	s.QueuePerTenant = max(s.QueuePerTenant, 0)
	return s
}

func envSharesValue(slots int) Shares {
	def := DefaultShares(slots)
	return Shares{
		SlotsPerPerson: envIntAtLeast(envMaxPerPerson, 1, def.SlotsPerPerson),
		SlotsPerTenant: envIntAtLeast(envMaxPerTenant, 1, def.SlotsPerTenant),
		QueuePerPerson: envIntAtLeast(envQueuePerPerson, 0, def.QueuePerPerson),
		QueuePerTenant: envIntAtLeast(envQueuePerTenant, 0, def.QueuePerTenant),
	}
}

// envIntAtLeast is the integer in env var name, or def when it is unset, not an
// integer, or below floor.
func envIntAtLeast(name string, floor, def int) int {
	if n, ok := intAtLeast(os.Getenv(name), floor); ok {
		return n
	}
	return def
}

func intAtLeast(v string, floor int) (int, bool) {
	n, err := strconv.Atoi(v)
	return n, err == nil && n >= floor
}

// usage is what one person or tenant holds right now, and when it last had a
// turn.
type usage struct {
	running, waiting int
	served           uint64    // Limiter.grants at its latest grant
	left             time.Time // when it last gave up a slot or a place in the queue
}

// owner is who a render counts against.
type owner struct{ tenant, person string }

// ownerFrom names the requester by credstore.PrincipalOf, so a person's
// sessions and the keys they issued count together. A ctx with no identity
// shares one bucket; it does not skip the limit.
func ownerFrom(ctx context.Context) owner {
	var o owner
	if tenant, err := tenancy.TenantFromContext(ctx); err == nil {
		o.tenant = tenant
	}
	if cred, ok := authctx.CredentialFromContext(ctx); ok {
		o.person = credstore.PrincipalOf(cred)
	}
	return o
}

// waiter is one render waiting for a slot. granted is guarded by Limiter.mu;
// ready is closed when it turns true.
type waiter struct {
	owner   owner
	ready   chan struct{}
	granted bool
}

// acquire takes a slot for the requester on ctx and returns the func that
// gives it back.
func (l *Limiter) acquire(ctx context.Context) (release func(), err error) {
	o := ownerFrom(ctx)
	release = func() { l.release(o) }

	l.mu.Lock()
	tenant, person := usageOf(l.tenants, o.tenant), usageOf(l.persons, o.person)
	// Every waiter that could run has been granted a slot, so taking a free one
	// here overtakes nobody.
	if l.canRun(tenant, person) {
		l.grant(tenant, person)
		l.mu.Unlock()
		return release, nil
	}
	// A non-positive queueWait means "fail fast": nothing is queued.
	refusal := ErrQueueSaturated
	full := tenant.waiting >= l.shares.QueuePerTenant || person.waiting >= l.shares.QueuePerPerson
	if full {
		refusal = errShareExhausted
	}
	if full || l.queueWait <= 0 {
		l.prune()
		l.mu.Unlock()
		return nil, refusal
	}
	w := &waiter{owner: o, ready: make(chan struct{})}
	l.waiting = append(l.waiting, w)
	tenant.waiting++
	person.waiting++
	l.mu.Unlock()

	waitCtx, cancel := context.WithTimeout(ctx, l.queueWait)
	defer cancel()
	select {
	case <-w.ready:
		return release, nil
	case <-waitCtx.Done():
	}
	if l.gaveUp != nil {
		l.gaveUp()
	}

	l.mu.Lock()
	granted := w.granted
	if !granted {
		l.dequeue(slices.Index(l.waiting, w))
		l.prune()
	}
	l.mu.Unlock()
	// Distinguish "the caller went away" from "we waited out the queue budget".
	// Only the latter is a 503-able saturation.
	if ctx.Err() != nil {
		if granted {
			release() // the slot arrived as the caller left
		}
		return nil, ctx.Err()
	}
	if granted {
		return release, nil
	}
	return nil, ErrQueueSaturated
}

func (l *Limiter) release(o owner) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running--
	now := time.Now()
	for _, u := range []*usage{l.tenants[o.tenant], l.persons[o.person]} {
		u.running--
		u.left = now
	}
	for i := l.next(); i >= 0; i = l.next() {
		w := l.dequeue(i)
		l.grant(l.tenants[w.owner.tenant], l.persons[w.owner.person])
		w.granted = true
		close(w.ready)
	}
	l.prune()
}

func (l *Limiter) canRun(tenant, person *usage) bool {
	return l.running < l.slots &&
		tenant.running < l.shares.SlotsPerTenant &&
		person.running < l.shares.SlotsPerPerson
}

func (l *Limiter) grant(tenant, person *usage) {
	l.running++
	l.grants++
	tenant.running++
	person.running++
	tenant.served, person.served = l.grants, l.grants
}

// next is the index of the waiter to run now, or -1 if none can.
func (l *Limiter) next() int {
	best := -1
	var bestTenant, bestPerson uint64
	for i, w := range l.waiting {
		tenant, person := l.tenants[w.owner.tenant], l.persons[w.owner.person]
		if !l.canRun(tenant, person) {
			continue
		}
		if best < 0 || tenant.served < bestTenant ||
			(tenant.served == bestTenant && person.served < bestPerson) {
			best, bestTenant, bestPerson = i, tenant.served, person.served
		}
	}
	return best
}

// dequeue removes and returns l.waiting[i].
func (l *Limiter) dequeue(i int) *waiter {
	w := l.waiting[i]
	l.waiting = slices.Delete(l.waiting, i, i+1)
	now := time.Now()
	for _, u := range []*usage{l.tenants[w.owner.tenant], l.persons[w.owner.person]} {
		u.waiting--
		u.left = now
	}
	return w
}

// prune drops the entries of owners that have held nothing for a queue wait,
// or were never served, so the maps do not grow with every requester ever
// seen.
func (l *Limiter) prune() {
	for _, m := range []map[string]*usage{l.tenants, l.persons} {
		for key, u := range m {
			if u.running == 0 && u.waiting == 0 && (u.served == 0 || time.Since(u.left) >= l.queueWait) {
				delete(m, key)
			}
		}
	}
}

func usageOf(m map[string]*usage, key string) *usage {
	u := m[key]
	if u == nil {
		u = &usage{}
		m[key] = u
	}
	return u
}
