package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "test-api-key-value"

// fakeAS is the token endpoint and one API route. Every exchange issues
// tok-N; /v1 accepts only tokens in valid.
type fakeAS struct {
	url       string
	exchanges atomic.Int64
	// fail, when set, is the status and OAuth error the exchange answers.
	fail atomic.Pointer[[2]string]

	mu     sync.Mutex
	valid  map[string]bool
	bodies []string
}

func newFakeAS(t *testing.T) *fakeAS {
	t.Helper()
	f := &fakeAS{valid: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if fail := f.fail.Load(); fail != nil {
			status := http.StatusInternalServerError
			if fail[0] == "401" {
				status = http.StatusUnauthorized
			}
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":%q}`, fail[1])
			return
		}
		if r.PostFormValue("subject_token") != testKey ||
			r.PostFormValue("subject_token_type") != subjectTypeAPIKey ||
			r.PostFormValue("grant_type") != grantTokenExchange || r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tok := fmt.Sprintf("tok-%d", f.exchanges.Add(1))
		f.mu.Lock()
		f.valid[tok] = true
		f.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, tok)
	})
	mux.HandleFunc("/v1/x", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.valid[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.bodies = append(f.bodies, string(body))
		_ = json.NewEncoder(w).Encode(map[string]string{})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fakeAS) revokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid = map[string]bool{}
}

func (f *fakeAS) client(t *testing.T) (*Client, *atomic.Int64) {
	t.Helper()
	c, err := NewAPIKeyClient(f.url, testKey, "test")
	if err != nil {
		t.Fatalf("NewAPIKeyClient: %v", err)
	}
	// ahead moves the client's clock.
	ahead := &atomic.Int64{}
	c.keys.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	return c, ahead
}

func get(c *Client) error { return c.Get(context.Background(), "/v1/x", nil, nil) }

func TestAPIKeyClient_ExchangesOnceForConcurrentCalls(t *testing.T) {
	t.Parallel()
	f := newFakeAS(t)
	c, _ := f.client(t)
	if n := f.exchanges.Load(); n != 0 {
		t.Fatalf("exchanged %d times before any call", n)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := get(c); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := f.exchanges.Load(); n != 1 {
		t.Errorf("exchanges = %d; want 1", n)
	}
}

func TestAPIKeyClient_RenewsBeforeExpiry(t *testing.T) {
	t.Parallel()
	f := newFakeAS(t)
	c, ahead := f.client(t)
	for _, step := range []struct {
		at   time.Duration
		want int64
	}{{0, 1}, {58 * time.Minute, 1}, {59*time.Minute + time.Second, 2}} {
		ahead.Store(int64(step.at))
		if err := get(c); err != nil {
			t.Fatal(err)
		}
		if n := f.exchanges.Load(); n != step.want {
			t.Errorf("at %s exchanges = %d; want %d", step.at, n, step.want)
		}
	}
}

func TestAPIKeyClient_RetriesA401OnceWithANewToken(t *testing.T) {
	t.Parallel()
	f := newFakeAS(t)
	c, _ := f.client(t)
	if err := get(c); err != nil {
		t.Fatal(err)
	}
	f.revokeAll()
	if err := c.PostJSON(context.Background(), "/v1/x", map[string]int{"a": 1}, nil); err != nil {
		t.Fatalf("post after the token was revoked: %v", err)
	}
	if got := f.bodies[len(f.bodies)-1]; got != `{"a":1}` {
		t.Errorf("retried body = %q", got)
	}
	if n := f.exchanges.Load(); n != 2 {
		t.Errorf("exchanges = %d; want 2", n)
	}
}

func TestAPIKeyClient_RefusedKey(t *testing.T) {
	t.Parallel()
	f := newFakeAS(t)
	c, ahead := f.client(t)
	if err := get(c); err != nil {
		t.Fatal(err)
	}
	f.fail.Store(&[2]string{"401", "invalid_grant"})
	ahead.Store(int64(59*time.Minute + time.Second))
	err := get(c)
	if !errors.Is(err, ErrAPIKeyRefused) {
		t.Fatalf("err = %v; want ErrAPIKeyRefused", err)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "tok-1") {
		t.Errorf("error carries a credential: %v", err)
	}
}

func TestAPIKeyClient_PassingFailureKeepsALiveToken(t *testing.T) {
	t.Parallel()
	f := newFakeAS(t)
	c, ahead := f.client(t)
	if err := get(c); err != nil {
		t.Fatal(err)
	}
	f.fail.Store(&[2]string{"500", "server_error"})
	ahead.Store(int64(59*time.Minute + time.Second))
	if err := get(c); err != nil {
		t.Fatalf("renewal failed but the token is still live: %v", err)
	}
	ahead.Store(int64(61 * time.Minute))
	err := get(c)
	var herr *HTTPError
	if !errors.As(err, &herr) || herr.StatusCode != http.StatusInternalServerError || errors.Is(err, ErrAPIKeyRefused) {
		t.Fatalf("err = %v; want the exchange's 500", err)
	}
}

func TestAPIKeyClient_DoesNotFollowARedirectWithTheKey(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c, err := NewAPIKeyClient(srv.URL, testKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := get(c); err == nil {
		t.Fatal("want an error")
	}
	if reached.Load() {
		t.Error("the redirect was followed")
	}
}
