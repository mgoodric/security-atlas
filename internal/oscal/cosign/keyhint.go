package cosign

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// keyHint adds a pointer to the runbook to a signing failure that the key
// explains: Azure signs an RSA-3072 key with RS384 and an RSA-4096 key with
// RS512, and cosign v3.1.7 hands it a SHA-256 digest (source, #3420). cosign's
// error for that comes from the service, so the key is asked, not the text. A
// GCP key's public half does not say which hash it takes, so it gets no hint.
func (c *Client) keyHint(ctx context.Context, kmsRef string, failed error) error {
	if errors.Is(failed, ErrTimeout) || !strings.HasPrefix(kmsRef, "azurekms://") {
		return failed
	}
	stdout, _, err := c.runOnce(ctx, nil, "public-key", "--key", kmsRef)
	block, _ := pem.Decode(stdout)
	if err != nil || block == nil {
		return failed
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if key, ok := parsed.(*rsa.PublicKey); err != nil || !ok || key.Size() <= 256 {
		return failed
	}
	return fmt.Errorf("%w (an Azure RSA-3072 or RSA-4096 key cannot sign: see \"Keys that cannot sign\" "+
		"in docs/runbooks/oscal-signing.md)", failed)
}
