package cosign

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// Signing needs cosign v3.1.7 or later (#3420). Given a signing config, an
// earlier release hands the KMS a SHA-256 digest whatever the RSA key, and
// wraps an Azure RSA signature so that it does not verify (cosign v3.0.6,
// source). Verification has no such floor: an old Azure RSA bundle needs
// v3.0.6.
var minSignVersion = [3]int{3, 1, 7}

var releaseVersion = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

// checkSignVersion refuses to sign with a cosign older than minSignVersion,
// once per Client. A version it cannot read, as from a development build, or a
// cosign that does not run, is left to the signing run to report.
func (c *Client) checkSignVersion(ctx context.Context) error {
	if c.signVersionOK.Load() {
		return nil
	}
	stdout, _, err := c.runOnce(ctx, nil, "version", "--json")
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err != nil || json.Unmarshal(stdout, &v) != nil {
		return nil
	}
	m := releaseVersion.FindStringSubmatch(v.GitVersion)
	if m == nil {
		return nil
	}
	for i, least := range minSignVersion {
		n, err := strconv.Atoi(m[i+1])
		if err != nil || n > least {
			break
		}
		if n < least {
			return fmt.Errorf("%w: cosign %s is too old to sign; install cosign v3.1.7 or later "+
				"(see \"cosign-kms setup\" in docs/runbooks/oscal-signing.md)", ErrSignFailed, v.GitVersion)
		}
	}
	c.signVersionOK.Store(true)
	return nil
}
