package main

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/oscal/cosign"
)

// A slow KMS must still reach the third hash (#3355).
func TestVerifyTimeoutCoversEveryHash(t *testing.T) {
	t.Parallel()
	if verifyTimeout <= 3*cosign.DefaultTimeout {
		t.Fatalf("verifyTimeout = %v, want more than three tries of %v", verifyTimeout, cosign.DefaultTimeout)
	}
}
