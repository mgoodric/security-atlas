package main

// #3248: the reader for the sign-in `login` saves. The token is used only
// when no explicit one is given, only by commands that call the HTTP API
// (gRPC accepts API keys only), and only for the server that issued it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// savedSignInPath is where `login` writes. ok is false with no home
// directory, which means there is no saved sign-in.
func savedSignInPath() (path string, ok bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	return filepath.Join(home, loginCredentialsDir, loginCredentialsFile), true
}

// signInAgain is the command that replaces a saved sign-in.
func signInAgain(issuer string) string {
	if issuer == "" {
		issuer = "<issuer URL>"
	}
	return fmt.Sprintf("`security-atlas-cli login --issuer %s --client-id <client id>`", issuer)
}

// savedSignInToken returns the saved access token for a request to
// targetURL, or "" when nothing is saved. A saved sign-in that cannot be
// used is an error. No error carries any of the file's token.
func savedSignInToken(targetURL string) (string, error) {
	path, ok := savedSignInPath()
	if !ok {
		return "", nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read saved sign-in: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read saved sign-in: %w", err)
	}
	// Windows mode bits do not describe who can read the file.
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm&0o077 != 0 {
		return "", fmt.Errorf("saved sign-in %s is open to other users (mode %04o): run `chmod 600 %s`", path, perm, path)
	}

	var saved loginCredentials
	// The decode error is dropped: it can quote the file's contents.
	if err := json.NewDecoder(f).Decode(&saved); err != nil || saved.AccessToken == "" {
		return "", fmt.Errorf("saved sign-in %s is not valid: sign in again with %s", path, signInAgain(""))
	}
	expires, err := time.Parse(time.RFC3339, saved.ExpiresAt)
	if err != nil {
		return "", fmt.Errorf("saved sign-in %s has no valid expiry: sign in again with %s", path, signInAgain(saved.Issuer))
	}
	if !time.Now().Before(expires) {
		return "", fmt.Errorf("saved sign-in expired at %s: sign in again with %s", saved.ExpiresAt, signInAgain(saved.Issuer))
	}

	issuer, ok := urlOrigin(saved.Issuer)
	if !ok {
		return "", fmt.Errorf("saved sign-in %s has no valid issuer: sign in again with %s", path, signInAgain(""))
	}
	target, ok := urlOrigin(targetURL)
	if target != issuer {
		// Signing in elsewhere is only an option for an http(s) target:
		// `login` cannot use a gRPC host:port.
		shown, elsewhere := target, ", or sign in there with "+signInAgain(target)
		if !ok {
			shown, elsewhere = fmt.Sprintf("%q", targetURL), ""
		}
		return "", fmt.Errorf("saved sign-in is for %s and is not sent to %s: point --endpoint or --http-endpoint at %s, pass --token%s",
			issuer, shown, issuer, elsewhere)
	}
	return saved.AccessToken, nil
}

// urlOrigin is raw's scheme, host and port, with the default port filled in.
func urlOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch {
	case scheme != "http" && scheme != "https":
		return "", false
	case port == "" && scheme == "http":
		port = "80"
	case port == "":
		port = "443"
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), true
}

// writeSavedSignIn replaces path with body, readable by its owner only. It
// renames a new file over the old one, so a file that already had a wider
// mode does not keep it.
func writeSavedSignIn(path string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".credentials-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename
	_, werr := tmp.Write(body)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
