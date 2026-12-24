package cosign

import (
	"context"
	"crypto/elliptic"
	"errors"
	"strings"
	"testing"
)

func TestSignBlob_KeyHint(t *testing.T) {
	t.Parallel()
	big, small := publicPEM(t, rsaKey(t, 3072).Public()), publicPEM(t, rsaKey(t, 2048).Public())
	ec := publicPEM(t, ecKey(t, elliptic.P384()).Public())
	for name, tc := range map[string]struct {
		ref    string
		pub    []byte
		pubErr error
		hint   bool
	}{
		"Azure RSA-3072":    {ref: "azurekms://v.vault.azure.net/k", pub: big, hint: true},
		"Azure RSA-2048":    {ref: "azurekms://v.vault.azure.net/k", pub: small},
		"Azure EC":          {ref: "azurekms://v.vault.azure.net/k", pub: ec},
		"no public key":     {ref: "azurekms://v.vault.azure.net/k", pubErr: errors.New("exit status 1")},
		"another KMS":       {ref: "awskms:///alias/k", pub: big},
		"an unreadable key": {ref: "azurekms://v.vault.azure.net/k", pub: []byte("nonsense")},
	} {
		c := New(withRunner(runnerFunc(func(_ context.Context, _ string, _ []string, _ []byte, args ...string) ([]byte, []byte, error) {
			switch args[0] {
			case "sign-blob":
				return nil, []byte("the service said no"), errors.New("exit status 1")
			case "public-key":
				return tc.pub, nil, tc.pubErr
			}
			return nil, nil, nil
		})))
		_, err := c.SignBlob(context.Background(), tc.ref, []byte("b"))
		if !errors.Is(err, ErrSignFailed) || !strings.Contains(err.Error(), "the service said no") {
			t.Fatalf("%s: err = %v, want cosign's refusal kept", name, err)
		}
		if got := strings.Contains(err.Error(), "Keys that cannot sign"); got != tc.hint {
			t.Errorf("%s: hint = %v, want %v: %v", name, got, tc.hint, err)
		}
	}
}
