package oauth_test

import "context"

// noRevocations is an empty revocation list, for tests with no database. The
// JWT exchange refuses every token when none is attached.
type noRevocations struct{}

func (noRevocations) IsRevoked(context.Context, string) (bool, error) { return false, nil }
