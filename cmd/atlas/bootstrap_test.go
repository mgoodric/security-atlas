package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
)

const operatorToken = "0123456789abcdef-operator-token"

func signedIn(v bool, err error) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return v, err }
}

func firstInstall(v bool) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return v, nil }
}

func tokenFile(dir string) string { return filepath.Join(dir, "bootstrap-token") }

// The last four characters identify the key; nothing longer may show.
func assertNoToken(t *testing.T, log, token string) {
	t.Helper()
	if strings.Contains(log, token[len(token)-8:]) || strings.Contains(log, token[:8]) {
		t.Errorf("log shows the token:\n%s", log)
	}
}

func TestRegisterBootstrapAdmin_RegistersWithoutLoggingTheToken(t *testing.T) {
	t.Parallel()
	store := credstore.New(0)
	var log bytes.Buffer

	ok, err := registerBootstrapAdmin(store.IssueFixedAdmin, "tenant-a", operatorToken, &log)
	if err != nil || !ok {
		t.Fatalf("register = %v, %v; want true", ok, err)
	}
	if _, err := store.Authenticate(operatorToken); err != nil {
		t.Fatalf("token does not authenticate: %v", err)
	}
	assertNoToken(t, log.String(), operatorToken)
}

func TestRegisterBootstrapAdmin_RegistersNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tenant, token, says string }{
		{"tenant-a", "changeme", "placeholder"},
		{"tenant-a", "CHANGE_ME", "placeholder"},
		{"tenant-a", " changeme ", "placeholder"},
		{"tenant-a", "none", "turned off"},
		{"tenant-a", " None ", "turned off"},
		{"tenant-a", "changeme-changeme-changeme-changeme", "placeholder"},
		{"tenant-a", "", "ATLAS_BOOTSTRAP_TOKEN is not set"},
		{"", operatorToken, "ATLAS_BOOTSTRAP_TENANT empty"},
		{"", "", ""},
	} {
		store := credstore.New(0)
		var log bytes.Buffer
		ok, err := registerBootstrapAdmin(store.IssueFixedAdmin, tc.tenant, tc.token, &log)
		if err != nil || ok {
			t.Errorf("%q/%q: register = %v, %v; want false", tc.tenant, tc.token, ok, err)
		}
		if _, err := store.Authenticate(tc.token); err == nil {
			t.Errorf("%q authenticates", tc.token)
		}
		if tc.says == "" && log.Len() != 0 {
			t.Errorf("unconfigured install logged: %s", log.String())
		}
		if !strings.Contains(log.String(), tc.says) {
			t.Errorf("%q/%q: log does not say %q:\n%s", tc.tenant, tc.token, tc.says, log.String())
		}
	}
}

func TestSyncBootstrapTokenFile_WritesBeforeAnyoneSignsIn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var log bytes.Buffer
	syncBootstrapTokenFile(context.Background(), firstInstall(true), signedIn(false, nil), operatorToken, dir, &log)
	got, err := os.ReadFile(tokenFile(dir))
	if err != nil || string(got) != operatorToken {
		t.Errorf("token file = %q, %v; want the token", got, err)
	}
	assertNoToken(t, log.String(), operatorToken)
}

func TestSyncBootstrapTokenFile_AfterSignInRemovesTheFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(tokenFile(dir), []byte(operatorToken), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	for range 2 { // the second start finds no file
		syncBootstrapTokenFile(context.Background(), firstInstall(true), signedIn(true, nil), operatorToken, dir, &log)
		if _, err := os.Stat(tokenFile(dir)); !os.IsNotExist(err) {
			t.Fatalf("token file still there: %v", err)
		}
	}
	assertNoToken(t, log.String(), operatorToken)
}

// Once first install has ended no file is good, whatever it holds: a replica's
// recovery key, or a token that has since been turned off.
func TestSyncBootstrapTokenFile_EndedRemovesAnyValue(t *testing.T) {
	t.Parallel()
	for name, token := range map[string]string{"token configured": operatorToken, "token off": ""} {
		for _, held := range []string{"a-recovery-key", operatorToken} {
			t.Run(name+"/"+held, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				if err := os.WriteFile(tokenFile(dir), []byte(held), 0o600); err != nil {
					t.Fatal(err)
				}
				var log bytes.Buffer
				syncBootstrapTokenFile(context.Background(), firstInstall(false), signedIn(true, nil), token, dir, &log)
				if _, err := os.Stat(tokenFile(dir)); !os.IsNotExist(err) {
					t.Fatalf("token file still there: %v", err)
				}
				assertNoToken(t, log.String(), held)
			})
		}
	}
}

func TestSyncBootstrapTokenFile_UnreadableMarkerChangesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(tokenFile(dir), []byte("a-recovery-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	broken := func(context.Context) (bool, error) { return false, errors.New("db down") }
	syncBootstrapTokenFile(context.Background(), broken, signedIn(false, nil), operatorToken, dir, &log)
	got, err := os.ReadFile(tokenFile(dir))
	if err != nil || string(got) != "a-recovery-key" {
		t.Errorf("token file = %q, %v; want it untouched", got, err)
	}
}

func TestSyncBootstrapTokenFile_TokenOffWritesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var log bytes.Buffer
	syncBootstrapTokenFile(context.Background(), firstInstall(true), signedIn(false, nil), "", dir, &log)
	if _, err := os.Stat(tokenFile(dir)); !os.IsNotExist(err) {
		t.Errorf("token file written: %v", err)
	}
}

// reset-bootstrap writes a recovery key to the same path, and unsets the
// marker.
func TestSyncBootstrapTokenFile_AfterResetKeepsAnotherValue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(tokenFile(dir), []byte("a-recovery-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	syncBootstrapTokenFile(context.Background(), firstInstall(true), signedIn(true, nil), operatorToken, dir, &log)
	got, err := os.ReadFile(tokenFile(dir))
	if err != nil || string(got) != "a-recovery-key" {
		t.Errorf("token file = %q, %v; want it untouched", got, err)
	}
}

func TestSyncBootstrapTokenFile_UnknownSignInStateWritesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var log bytes.Buffer
	syncBootstrapTokenFile(context.Background(), firstInstall(true), signedIn(false, errors.New("db down")), operatorToken, dir, &log)
	if _, err := os.Stat(tokenFile(dir)); !os.IsNotExist(err) {
		t.Errorf("token file written: %v", err)
	}
	if !strings.Contains(log.String(), "db down") {
		t.Errorf("log does not say why:\n%s", log.String())
	}
	assertNoToken(t, log.String(), operatorToken)
}
