package oauth_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
)

// The token endpoint limits every grant per source address, whatever
// client_id the request names. The clock is pinned, so no bucket refills.
func TestTokenEndpoint_LimitsEveryGrantPerAddress(t *testing.T) {
	t.Parallel()
	for _, grant := range []string{
		oauth.GrantTypeClientCredentials,
		oauth.GrantTypeTokenExchange,
		oauth.GrantTypeAuthorizationCode,
		oauth.GrantTypeDeviceCode,
	} {
		t.Run(grant, func(t *testing.T) {
			t.Parallel()
			srv := newDeviceGrantServerNoStore(t) // 60/min per client_id
			post := func(i int) int {
				resp, _ := postForm(t, srv.URL, url.Values{
					"grant_type":    {grant},
					"client_id":     {"client-" + strconv.Itoa(i)},
					"client_secret": {"x"},
				})
				return resp.StatusCode
			}
			for i := range 120 {
				if got := post(i); got == http.StatusTooManyRequests {
					t.Fatalf("request %d limited; the address allowance is 120", i+1)
				}
			}
			if got := post(120); got != http.StatusTooManyRequests {
				t.Errorf("request 121 = %d; want 429", got)
			}
		})
	}
}

// A device_code of the wrong length or form is refused before it reaches the
// poll tracker or the store (which here has no database).
func TestDeviceGrant_RefusesAMalformedDeviceCode(t *testing.T) {
	t.Parallel()
	srv := newDeviceGrantServerWithStore(t)
	for name, code := range map[string]string{
		"short":     "abc",
		"long":      strings.Repeat("A", 4096),
		"bad chars": strings.Repeat("!", 86),
		"padded":    strings.Repeat("A", 85) + "=",
	} {
		resp, body := postForm(t, srv.URL, url.Values{
			"grant_type":  {oauth.GrantTypeDeviceCode},
			"device_code": {code},
			"client_id":   {"cli"},
		})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
			t.Errorf("%s: %d %s; want 400 invalid_grant", name, resp.StatusCode, body)
		}
	}
}
