package staleness

import "time"

// SetClock pins the rollup's wall clock for the external test package.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// SetClock pins the scheduler's wall clock for the external test package.
func (s *Scheduler) SetClock(now func() time.Time) { s.now = now }
