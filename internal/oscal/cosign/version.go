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

var (
	releaseVersion = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)
	// pseudoVersion is how Go stamps a build from a commit with no release tag,
	// as v3.0.0-<14-digit time>-<commit>; its numbers name no release.
	pseudoVersion = regexp.MustCompile(`[-.]\d{14}-[0-9a-f]{12}`)
)

// CheckSignVersion asks cosign for its version and returns an error if atlas
// will not sign with it. A version it cannot judge, as from a development
// build, or a cosign that does not answer, is no error: the signing run reports
// what is wrong. The version is "" when cosign did not report one.
func (c *Client) CheckSignVersion(ctx context.Context) (string, error) {
	stdout, _, err := c.runOnce(ctx, nil, "version", "--json")
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err != nil || json.Unmarshal(stdout, &v) != nil {
		return "", nil
	}
	m := releaseVersion.FindStringSubmatch(v.GitVersion)
	if m == nil || pseudoVersion.MatchString(v.GitVersion) {
		return v.GitVersion, nil
	}
	for i, least := range minSignVersion {
		n, err := strconv.Atoi(m[i+1])
		if err != nil || n > least {
			break
		}
		if n < least {
			return v.GitVersion, fmt.Errorf("%w: cosign %s is too old to sign; install cosign v3.1.7 or later "+
				"(see \"cosign-kms setup\" in docs/runbooks/oscal-signing.md)", ErrSignFailed, v.GitVersion)
		}
	}
	return v.GitVersion, nil
}

// checkSignVersion is CheckSignVersion before a signature, until it has passed
// once for this Client.
func (c *Client) checkSignVersion(ctx context.Context) error {
	if c.signVersionOK.Load() {
		return nil
	}
	version, err := c.CheckSignVersion(ctx)
	if err == nil && version != "" {
		c.signVersionOK.Store(true)
	}
	return err
}
