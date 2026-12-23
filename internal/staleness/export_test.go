package staleness

import (
	"context"
	"time"
)

// SetClock pins the rollup's wall clock for the external test package.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// SetClock pins the scheduler's wall clock for the external test package.
func (s *Scheduler) SetClock(now func() time.Time) { s.now = now }

// SetRefresh replaces the scheduler's read-model refresh.
func (s *Scheduler) SetRefresh(f func(context.Context) error) { s.refresh = f }
