// token.go — how the client gets the bearer it sends (#3224): either a
// fixed access token, or a personal API key exchanged at POST /oauth/token
// for one that is renewed before it expires.
//
// The exchange happens on first use, not at startup, so a bad key shows up
// as a tool error the assistant can read rather than a server that exits.

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrAPIKeyRefused is the platform's refusal to exchange the key. It does
// not say which of revoked, expired or unknown applies, so neither do we.
var ErrAPIKeyRefused = errors.New("the security-atlas API key was refused: it has been revoked, " +
	"has expired, or is not a key for this server. Create a new one in the security-atlas " +
	"web app under Settings > AI assistants > Connect an assistant, then put it where " +
	"atlas-mcp reads it and restart the assistant")

const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	subjectTypeAPIKey  = "urn:security-atlas:oauth:token-type:api-key"

	// renewMargin is how long before expiry a token is replaced. A token
	// that lives less than four margins is replaced after three quarters
	// of its life instead.
	renewMargin = time.Minute
)

type keySource struct {
	exchangeURL string
	key         string
	userAgent   string
	httpClient  *http.Client
	now         func() time.Time

	// mu serializes exchanges, so concurrent calls share one.
	mu      sync.Mutex
	token   string
	renewAt time.Time
	expires time.Time
}

// bearerToken returns a token to send. rejected is one the platform has just
// answered 401 to, which must not be handed out again; empty otherwise.
func (s *keySource) bearerToken(ctx context.Context, rejected string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rejected != "" && rejected == s.token {
		s.token = ""
	}
	now := s.now()
	if s.token != "" && now.Before(s.renewAt) {
		return s.token, nil
	}
	token, lifetime, err := s.exchange(ctx)
	if err != nil {
		// A renewal that failed for a passing reason leaves the current
		// token usable until it expires.
		if !errors.Is(err, ErrAPIKeyRefused) && s.token != "" && now.Before(s.expires) {
			return s.token, nil
		}
		s.token = ""
		return "", err
	}
	s.token = token
	s.expires = now.Add(lifetime)
	s.renewAt = s.expires.Add(-min(renewMargin, lifetime/4))
	return token, nil
}

// exchange trades the key for an access token. No error it returns holds the
// key or a token.
func (s *keySource) exchange(ctx context.Context) (string, time.Duration, error) {
	form := url.Values{
		"grant_type":         {grantTokenExchange},
		"subject_token_type": {subjectTypeAPIKey},
		"subject_token":      {s.key},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.exchangeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("exchange API key: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", s.userAgent)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("exchange API key: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return "", 0, fmt.Errorf("exchange API key: read body: %w", err)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	jsonErr := json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK {
		if out.Error == "invalid_grant" {
			return "", 0, ErrAPIKeyRefused
		}
		return "", 0, fmt.Errorf("exchange API key: %w", &HTTPError{
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		})
	}
	if jsonErr != nil || out.AccessToken == "" || out.ExpiresIn <= 0 {
		return "", 0, errors.New("exchange API key: the response was not an access token; check the base URL")
	}
	return out.AccessToken, time.Duration(out.ExpiresIn) * time.Second, nil
}

// send performs the request build makes, with the bearer header set. A 401
// to an exchanged token is retried once with a new one: the token may have
// expired or been revoked early, and a 401 means nothing was done.
func (c *Client) send(ctx context.Context, build func() (*http.Request, error)) (*http.Response, error) {
	rejected := ""
	for {
		token := c.bearer
		if c.keys != nil {
			var err error
			if token, err = c.keys.bearerToken(ctx, rejected); err != nil {
				return nil, err
			}
		}
		req, err := build()
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("http %s %s: %w", req.Method, req.URL.Path, err)
		}
		if resp.StatusCode != http.StatusUnauthorized || c.keys == nil || rejected != "" {
			return resp, nil
		}
		_ = resp.Body.Close()
		rejected = token
	}
}

// NewAPIKeyClient constructs a Client that signs in with a personal API key.
func NewAPIKeyClient(baseURL, apiKey, version string) (*Client, error) {
	if apiKey == "" {
		return nil, errors.New("API key is required")
	}
	// send takes the token from keys, so the placeholder is cleared.
	c, err := NewClient(baseURL, "unused", version)
	if err != nil {
		return nil, err
	}
	c.bearer = ""
	exchange := *c.baseURL
	exchange.Path = strings.TrimRight(exchange.Path, "/") + "/oauth/token"
	c.keys = &keySource{
		exchangeURL: exchange.String(),
		key:         apiKey,
		userAgent:   c.userAgent,
		now:         time.Now,
		// Not followed: a 307 would re-send the key to wherever it points.
		httpClient: &http.Client{
			Timeout:   DefaultTimeout,
			Transport: c.httpClient.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	return c, nil
}
