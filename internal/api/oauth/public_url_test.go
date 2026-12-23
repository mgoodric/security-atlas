package oauth_test

import (
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
)

func TestValidatePublicURL(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"",
		"http://localhost:3000",
		"https://atlas.example.com",
		"https://atlas.example.com/",
		"https://example.com/atlas",
		"HTTPS://atlas.example.com",
		"http://[::1]:3000",
	} {
		if err := oauth.ValidatePublicURL(raw); err != nil {
			t.Errorf("ValidatePublicURL(%q) = %v, want nil", raw, err)
		}
	}
	for _, raw := range []string{
		"atlas.example.com",
		"localhost:3000",
		"//atlas.example.com",
		"/atlas",
		"ftp://atlas.example.com",
		"http:atlas.example.com",
		"https://",
		"http://:3000",
		"https://atlas.example.com?x=1",
		"https://atlas.example.com/?",
		"https://atlas.example.com/#top",
		"https://atlas.example.com#",
		" https://atlas.example.com",
		"https://atlas.example.com/app ",
		"https://user:secret@atlas example.com",
		"https://user:secret@atlas.example.com",
		"https://secret@atlas.example.com",
		// The compose default when WEB_PORT holds an address.
		"http://localhost:127.0.0.1:3000",
	} {
		err := oauth.ValidatePublicURL(raw)
		if err == nil {
			t.Errorf("ValidatePublicURL(%q) = nil, want an error", raw)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}
