package main

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/oscal/cosign"
)

// A slow KMS must still reach the fourth and last cosign run (#3355, #3420).
func TestVerifyTimeoutCoversEveryCosignRun(t *testing.T) {
	t.Parallel()
	if verifyTimeout <= 4*cosign.DefaultTimeout {
		t.Fatalf("verifyTimeout = %v, want more than four runs of %v", verifyTimeout, cosign.DefaultTimeout)
	}
}
