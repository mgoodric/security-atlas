package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/platform"
)

const sampleFileToken = "sample-token-value"

// revokeFailPersister is a credstore.Persister whose Revoke fails while fail
// is set. Methods the tests never reach are left to the nil embed.
type revokeFailPersister struct {
	credstore.Persister
	fail bool
}

func (p *revokeFailPersister) NewID() (string, error)                     { return "key_" + uuid.NewString(), nil }
func (p *revokeFailPersister) HashToken(t string) string                  { return "h:" + t }
func (p *revokeFailPersister) Insert(credstore.PersistedCredential) error { return nil }
func (p *revokeFailPersister) LoadActive() ([]credstore.PersistedCredential, error) {
	return nil, nil
}

func (p *revokeFailPersister) Revoke(string, string) error {
	if p.fail {
		return errors.New("store unavailable")
	}
	return nil
}

type signInFixture struct {
	s      *Server
	fake   *fakePlatformStatus
	path   string
	logs   *bytes.Buffer
	bearer string
}

func newSignInFixture(t *testing.T, fake *fakePlatformStatus, p credstore.Persister) signInFixture {
	t.Helper()
	s := New(Config{})
	if p != nil {
		if _, err := s.AttachCredstorePersistence(p); err != nil {
			t.Fatalf("persistence: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), platform.BootstrapTokenFile)
	if err := platform.WriteBootstrapToken(path, sampleFileToken); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	_, bearer, err := s.credStore.IssueRecoveryAdmin(uuid.NewString(), defaultRecoveryTTL, "")
	if err != nil {
		t.Fatalf("recovery key: %v", err)
	}
	logs := &bytes.Buffer{}
	s.AttachPlatformStatus(fake)
	s.AttachBootstrapTokenPath(path)
	s.AttachLogger(slog.New(slog.NewTextHandler(logs, nil)))
	return signInFixture{s: s, fake: fake, path: path, logs: logs, bearer: bearer}
}

func (f signInFixture) signIn() {
	f.s.endFirstInstallOnSignIn(context.Background(), uuid.New(), uuid.New())
	f.s.signInCleanup.Wait()
}

func (f signInFixture) fileExists() bool {
	_, err := os.Stat(f.path)
	return err == nil
}

func (f signInFixture) recoveryLive() bool {
	_, err := f.s.credStore.Authenticate(f.bearer)
	return err == nil
}

func (f signInFixture) assertNoSecretInLogs(t *testing.T) {
	t.Helper()
	for _, secret := range []string{sampleFileToken, f.bearer} {
		if strings.Contains(f.logs.String(), secret) {
			t.Errorf("a secret reached the log: %s", f.logs.String())
		}
	}
}

func TestSignInHook_AdminEndsFirstInstall(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t, &fakePlatformStatus{signInEnds: true, markDid: true}, nil)
	f.signIn()
	if f.fake.markCalls != 1 || f.fileExists() || f.recoveryLive() {
		t.Fatalf("mark=%d file=%t recovery=%t; want 1, gone, revoked", f.fake.markCalls, f.fileExists(), f.recoveryLive())
	}
	f.assertNoSecretInLogs(t)
}

func TestSignInHook_ChangesNothing(t *testing.T) {
	t.Parallel()
	cases := map[string]*fakePlatformStatus{
		"not an admin":        {},
		"eligibility unknown": {signInEnds: true, signInEndsErr: errors.New("db down")},
	}
	for name, fake := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSignInFixture(t, fake, nil)
			f.signIn()
			if fake.markCalls != 0 || !f.fileExists() || !f.recoveryLive() {
				t.Fatalf("mark=%d file=%t recovery=%t; want untouched", fake.markCalls, f.fileExists(), f.recoveryLive())
			}
		})
	}
}

func TestSignInHook_MarkFailureKeepsSecretsAndRetries(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t, &fakePlatformStatus{signInEnds: true, markErr: errors.New("db down")}, nil)
	f.signIn()
	if !f.fileExists() || !f.recoveryLive() {
		t.Fatal("secrets removed although the state did not end")
	}
	f.fake.markErr, f.fake.markDid = nil, true
	f.signIn()
	if f.fileExists() || f.recoveryLive() {
		t.Fatal("next admin sign-in did not finish the work")
	}
}

// The marker is set on the first try; the delete and the revoke fail and are
// done by the next admin sign-in, which no longer flips the marker.
func TestSignInHook_PartialFailureIsRetried(t *testing.T) {
	t.Parallel()
	p := &revokeFailPersister{fail: true}
	f := newSignInFixture(t, &fakePlatformStatus{signInEnds: true, markDid: true}, p)
	// A non-empty directory where the delete renames to makes it fail.
	blocker := f.path + ".consuming"
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.signIn()
	if !f.fileExists() || !f.recoveryLive() {
		t.Fatalf("setup: file=%t recovery=%t; want both to have failed", f.fileExists(), f.recoveryLive())
	}
	f.assertNoSecretInLogs(t)

	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	p.fail, f.fake.markDid = false, false
	f.signIn()
	if f.fileExists() || f.recoveryLive() {
		t.Fatalf("file=%t recovery=%t after retry", f.fileExists(), f.recoveryLive())
	}
}

// slowScanPersister holds the scan for active keys open until release is
// closed or the scan's context ends. It reports each scan's deadline.
type slowScanPersister struct {
	revokeFailPersister
	slow      atomic.Bool
	release   chan struct{}
	deadlines chan time.Time
}

func (p *slowScanPersister) LoadActive() ([]credstore.PersistedCredential, error) {
	return p.LoadActiveContext(context.Background())
}

func (p *slowScanPersister) LoadActiveContext(ctx context.Context) ([]credstore.PersistedCredential, error) {
	if !p.slow.Load() {
		return nil, nil
	}
	deadline, _ := ctx.Deadline()
	p.deadlines <- deadline
	select {
	case <-p.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSignInHook_DoesNotWaitForTheKeyScan(t *testing.T) {
	t.Parallel()
	p := &slowScanPersister{release: make(chan struct{}), deadlines: make(chan time.Time, 1)}
	f := newSignInFixture(t, &fakePlatformStatus{signInEnds: true, markDid: true}, p)
	p.slow.Store(true)

	started := time.Now()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		f.s.endFirstInstallOnSignIn(context.Background(), uuid.New(), uuid.New())
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(p.release)
		t.Fatal("the sign-in waited for the key scan")
	}
	if f.fileExists() {
		t.Error("token file still there when the sign-in returned")
	}
	select {
	case d := <-p.deadlines:
		if d.IsZero() || d.After(started.Add(signInCleanupTimeout+time.Second)) {
			t.Errorf("scan deadline %v; want within %v of the sign-in", d, signInCleanupTimeout)
		}
	case <-time.After(2 * time.Second):
		t.Error("the key scan never ran")
	}
	close(p.release)
	f.s.signInCleanup.Wait()
	if f.recoveryLive() {
		t.Error("recovery key still live after the cleanup")
	}
}

// panicScanPersister panics in the scan for active keys while panics is set.
type panicScanPersister struct {
	revokeFailPersister
	panics atomic.Bool
}

func (p *panicScanPersister) LoadActive() ([]credstore.PersistedCredential, error) {
	if p.panics.Load() {
		panic("sample scan panic")
	}
	return nil, nil
}

func TestSignInHook_PanicInTheKeyScanIsLogged(t *testing.T) {
	t.Parallel()
	p := &panicScanPersister{}
	f := newSignInFixture(t, &fakePlatformStatus{signInEnds: true, markDid: true}, p)
	p.panics.Store(true)
	f.signIn()
	if !strings.Contains(f.logs.String(), "sample scan panic") {
		t.Errorf("panic not logged: %s", f.logs.String())
	}
	f.assertNoSecretInLogs(t)
}
