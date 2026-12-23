package oauth_test

import (
	"crypto/rand"
	"encoding/base64"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
)

// newDeviceCode returns a device_code of the shape the server issues.
func newDeviceCode() string {
	b := make([]byte, oauth.DeviceCodeByteLen)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}
