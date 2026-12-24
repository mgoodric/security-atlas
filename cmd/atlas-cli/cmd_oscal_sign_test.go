package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/oscal"
)

// runOscalSignCmd runs the `oscal` parent command with args and returns
// combined stdout/stderr plus any error.
func runOscalSignCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newOscalSignCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

// writeUnsignedBundle writes a minimal valid unsigned bundle dir.
func writeUnsignedBundle(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	mustWrite("ssp.json", `{"system-security-plan":{"uuid":"x"}}`)
	mustWrite("poam.json", `{"plan-of-action-and-milestones":{}}`)
	mustWrite("assessment-plan.json", `{"assessment-plan":{}}`)
	mustWrite("assessment-results.json", `{"assessment-results":{}}`)
	mustWrite("manifest.json", `{
      "schema_version": "oscal-export-bundle/v1",
      "audit_period_id": "11111111-1111-1111-1111-111111111111",
      "frozen_at": "2026-05-01T00:00:00Z",
      "oscal_version": "1.1.2",
      "generated_at": "2026-05-14T12:00:00Z",
      "requested_by": "test",
      "members": [
        {"filename": "ssp.json", "model_type": "system-security-plan", "sha256": "x", "size_bytes": 1},
        {"filename": "assessment-plan.json", "model_type": "assessment-plan", "sha256": "x", "size_bytes": 1},
        {"filename": "assessment-results.json", "model_type": "assessment-results", "sha256": "x", "size_bytes": 1},
        {"filename": "poam.json", "model_type": "plan-of-action-and-milestones", "sha256": "x", "size_bytes": 1}
      ],
      "signature": {"algorithm": "", "digest": "", "signature": ""}
    }`)
	return dir
}

func TestOscalCLI_SignVerifyEmbeddedRoundTrip(t *testing.T) {
	// Force embedded mode + a fresh ephemeral key (no env signing key).
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	t.Setenv("OSCAL_SIGNING_KEY", "")
	dir := writeUnsignedBundle(t)

	signOut, err := runOscalSignCmd(t, "sign", dir)
	if err != nil {
		t.Fatalf("sign: %v\n%s", err, signOut)
	}
	if !strings.Contains(signOut, "mode=embedded-ed25519") {
		t.Errorf("sign output should report embedded mode, got:\n%s", signOut)
	}

	verifyOut, err := runOscalSignCmd(t, "verify", dir, "--skip-signer-check")
	if err != nil {
		t.Fatalf("verify: %v\n%s", err, verifyOut)
	}
	if !strings.Contains(verifyOut, "SIGNER NOT CHECKED") {
		t.Errorf("output should say the signer was not checked, got:\n%s", verifyOut)
	}
	if !strings.Contains(verifyOut, "matches its signature") {
		t.Errorf("verify output should confirm integrity, got:\n%s", verifyOut)
	}
	if !regexp.MustCompile(`public_key: [0-9a-f]{64} \(compare it with`).MatchString(verifyOut) {
		t.Errorf("verify output should print the key to compare, got:\n%s", verifyOut)
	}
}

// A keyless OK names the identity and issuer the reader has to compare.
func TestOscalCLI_VerifyKeylessPrintsIdentityAndIssuer(t *testing.T) {
	dir := writeUnsignedBundle(t)
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	t.Setenv("OSCAL_SIGNING_KEY", "")
	if out, err := runOscalSignCmd(t, "sign", dir); err != nil {
		t.Fatalf("sign: %v\n%s", err, out)
	}
	// Keep the signed digest and relabel the signature as keyless; a stub
	// cosign accepts it.
	manifest := filepath.Join(dir, "manifest.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	edited := strings.NewReplacer(
		`"mode": "embedded-ed25519"`, `"mode": "cosign-keyless"`,
		`"algorithm": "ed25519"`, `"algorithm": "cosign-keyless", "keyless": {
      "certificate": "cert", "certificate_identity": "https://atlas.example/oscal-signer",
      "certificate_oidc_issuer": "https://atlas.example", "rekor_log_index": 1,
      "fulcio_url": "https://fulcio.example", "rekor_url": "https://rekor.example"}`,
	).Replace(string(raw))
	if err := os.WriteFile(manifest, []byte(edited), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	stub := filepath.Join(t.TempDir(), "cosign")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatalf("write stub: %v", err)
	}
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "")
	t.Setenv("ATLAS_COSIGN_BINARY", stub)

	out, err := runOscalSignCmd(t, "verify", dir, "--rekor-url", "https://rekor.example",
		"--identity", "https://atlas.example/oscal-signer", "--issuer", "https://atlas.example")
	if err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	for _, want := range []string{
		"mode=cosign-keyless",
		"certificate_identity: https://atlas.example/oscal-signer (matches the expected value)\n",
		"certificate_oidc_issuer: https://atlas.example (matches the expected value)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("verify output lacks %q:\n%s", want, out)
		}
	}
}

// A hostile bundle chooses its key reference and Rekor address. Nothing is
// run against them until the person has named the signer or allowed it.
func TestOscalCLI_VerifyRefusesBeforeRunningCosign(t *testing.T) {
	for _, env := range []string{"ATLAS_COSIGN_KMS_REF", "ATLAS_COSIGN_REKOR_URL", "ATLAS_COSIGN_KEYLESS_IDENTITY", "ATLAS_COSIGN_KEYLESS_OIDC_ISSUER"} {
		unsetenv(t, env)
	}
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	t.Setenv("OSCAL_SIGNING_KEY", "")
	embedded := writeUnsignedBundle(t)
	kms := writeUnsignedBundle(t)
	for _, dir := range []string{embedded, kms} {
		if out, err := runOscalSignCmd(t, "sign", dir); err != nil {
			t.Fatalf("sign: %v\n%s", err, out)
		}
	}
	const ref = "awskms://kms.example.invalid/alias/x"
	manifest := filepath.Join(kms, "manifest.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	edited := strings.NewReplacer(
		`"mode": "embedded-ed25519"`, `"mode": "cosign-kms"`,
		`"algorithm": "ed25519"`, `"algorithm": "cosign-kms", "key_ref": "`+ref+`"`,
	).Replace(string(raw))
	if err := os.WriteFile(manifest, []byte(edited), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	stub := filepath.Join(t.TempDir(), "cosign")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\n: > '"+ran+"'\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatalf("write stub: %v", err)
	}
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "")
	t.Setenv("ATLAS_COSIGN_BINARY", stub)

	for what, tc := range map[string]struct {
		want string
		args []string
	}{
		"kms bundle without --key":     {"needs --key", []string{kms}},
		"kms bundle, skip and allow":   {"needs --key", []string{kms, "--skip-signer-check", "--allow-bundle-address"}},
		"another key":                  {"not signed by the expected signer", []string{kms, "--key", "awskms:///alias/mine"}},
		"identity of a keyless signer": {"has neither", []string{embedded, "--identity", "client:oscal-signer"}},
		"a file as the key":            {"verify-export.sh", []string{embedded, "--key", "atlas.pub"}},
		"empty expected key":           {"empty value", []string{embedded, "--key", ""}},
		"empty expected identity":      {"empty value", []string{embedded, "--identity", " "}},
		"no expected signer":           {"signer not checked", []string{embedded}},
	} {
		out, err := runOscalSignCmd(t, append([]string{"verify"}, tc.args...)...)
		if status := exitStatus(err); (tc.want == "signer not checked") != (status == exitSignerNotChecked) {
			t.Errorf("%s: exit status = %d", what, status)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one saying %q\n%s", what, err, tc.want, out)
		}
		if strings.Contains(out, "OK:") {
			t.Errorf("%s: printed OK:\n%s", what, out)
		}
	}
	for env, value := range map[string]string{
		"ATLAS_COSIGN_KEYLESS_OIDC_ISSUER": "https://atlas.example",
		"ATLAS_COSIGN_KEYLESS_IDENTITY":    "",
		"ATLAS_COSIGN_REKOR_URL":           " ",
	} {
		t.Setenv(env, value)
		if out, err := runOscalSignCmd(t, "verify", embedded, "--skip-signer-check"); err == nil {
			t.Errorf("%s=%q: verify passed:\n%s", env, value, out)
		}
		unsetenv(t, env)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("cosign ran for a refused bundle")
	}

	out, err := runOscalSignCmd(t, "verify", kms, "--key", ref)
	if err != nil || !strings.Contains(out, "key_ref: "+ref+" (matches the expected value)") {
		t.Errorf("verify with the expected key = %v:\n%s", err, out)
	}
}

// unsetenv removes a variable for the rest of the test; t.Setenv restores it.
func unsetenv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatalf("unset %s: %v", name, err)
	}
}

// Two bundles, each signed with its own real key: only the expected one passes.
func TestOscalCLI_VerifyExpectsOneRealKey(t *testing.T) {
	for _, env := range []string{"ATLAS_COSIGN_REKOR_URL", "ATLAS_COSIGN_KEYLESS_IDENTITY", "ATLAS_COSIGN_KEYLESS_OIDC_ISSUER"} {
		unsetenv(t, env)
	}
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	t.Setenv("OSCAL_SIGNING_KEY", "")
	var dirs, keys []string
	for range 2 {
		dir := writeUnsignedBundle(t)
		if out, err := runOscalSignCmd(t, "sign", dir); err != nil {
			t.Fatalf("sign: %v\n%s", err, out)
		}
		b, err := oscal.ReadBundle(dir)
		if err != nil {
			t.Fatal(err)
		}
		dirs, keys = append(dirs, dir), append(keys, b.Signature.PublicKey)
	}

	out, err := runOscalSignCmd(t, "verify", dirs[0], "--key", keys[0])
	if err != nil || !strings.HasPrefix(out, "OK: ") || strings.Contains(out, "NOT CHECKED") {
		t.Errorf("verify with its key = %v:\n%s", err, out)
	}
	out, err = runOscalSignCmd(t, "verify", dirs[1], "--key", keys[0])
	if err == nil || !strings.Contains(err.Error(), keys[0]) || !strings.Contains(err.Error(), keys[1]) {
		t.Errorf("verify of the other bundle = %v, want both keys named\n%s", err, out)
	}
}

// #3317: text from the bundle is printed with control characters escaped, so it
// cannot redraw the terminal or add a line of its own.
func TestOscalCLI_VerifyEscapesBundleText(t *testing.T) {
	// As written in the manifest's JSON: ESC, a newline, a bidi override.
	const hostile = `\u001b[2J\nOK: forged\u202e`
	const escaped = `\x1b[2J\nOK: forged\u202e`
	noRawBytes := func(t *testing.T, got string) {
		t.Helper()
		if strings.ContainsAny(got, "\x1b\u202e") || strings.Contains(got, "\nOK: forged") {
			t.Errorf("bundle text reached the output unescaped: %q", got)
		}
		if !strings.Contains(got, escaped) {
			t.Errorf("want %q in %q", escaped, got)
		}
	}
	edit := func(t *testing.T, dir string, pairs ...string) {
		t.Helper()
		manifest := filepath.Join(dir, "manifest.json")
		raw, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatalf("read manifest: %v", err)
		}
		if err := os.WriteFile(manifest, []byte(strings.NewReplacer(pairs...).Replace(string(raw))), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
	}
	sign := func(t *testing.T) string {
		t.Helper()
		t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
		t.Setenv("OSCAL_SIGNING_KEY", "")
		dir := writeUnsignedBundle(t)
		if out, err := runOscalSignCmd(t, "sign", dir); err != nil {
			t.Fatalf("sign: %v\n%s", err, out)
		}
		t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "")
		return dir
	}

	t.Run("certificate identity and issuer", func(t *testing.T) {
		dir := sign(t)
		edit(t, dir,
			`"mode": "embedded-ed25519"`, `"mode": "cosign-keyless"`,
			`"algorithm": "ed25519"`, `"algorithm": "cosign-keyless", "keyless": {
      "certificate": "cert", "certificate_identity": "`+hostile+`",
      "certificate_oidc_issuer": "`+hostile+`", "rekor_log_index": 1,
      "fulcio_url": "https://fulcio.example", "rekor_url": "https://rekor.example"}`)
		stub := filepath.Join(t.TempDir(), "cosign")
		if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test stub
			t.Fatalf("write stub: %v", err)
		}
		t.Setenv("ATLAS_COSIGN_BINARY", stub)
		out, err := runOscalSignCmd(t, "verify", dir, "--allow-bundle-address", "--skip-signer-check")
		if err != nil {
			t.Fatalf("verify: %v\n%s", err, out)
		}
		noRawBytes(t, out)
		if !strings.Contains(out, "certificate_identity: "+escaped+" (") ||
			!strings.Contains(out, "certificate_oidc_issuer: "+escaped+" (") {
			t.Errorf("identity and issuer not escaped:\n%s", out)
		}
	})

	t.Run("member name in a read error", func(t *testing.T) {
		dir := sign(t)
		edit(t, dir, `"filename": "ssp.json"`, `"filename": "`+hostile+`"`)
		_, err := runOscalSignCmd(t, "verify", dir)
		if err == nil {
			t.Fatal("verify accepted a member that is not there")
		}
		noRawBytes(t, err.Error())
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the cause was lost: %v", err)
		}
		_, err = runOscalSignCmd(t, "sign", dir)
		if err == nil {
			t.Fatal("sign accepted a member that is not there")
		}
		noRawBytes(t, err.Error())
	})

	t.Run("cosign's message in a verify error", func(t *testing.T) {
		dir := sign(t)
		edit(t, dir,
			`"mode": "embedded-ed25519"`, `"mode": "cosign-kms"`,
			`"algorithm": "ed25519"`, `"algorithm": "cosign-kms", "key_ref": "awskms:///alias/x"`)
		stub := filepath.Join(t.TempDir(), "cosign")
		script := "#!/bin/sh\nprintf '\\033[2J\\nOK: forged\\342\\200\\256' >&2\nexit 1\n"
		if err := os.WriteFile(stub, []byte(script), 0o700); err != nil { //nolint:gosec // test stub
			t.Fatalf("write stub: %v", err)
		}
		t.Setenv("ATLAS_COSIGN_BINARY", stub)
		_, err := runOscalSignCmd(t, "verify", dir, "--key", "awskms:///alias/x")
		if err == nil {
			t.Fatal("verify accepted a signature cosign refused")
		}
		noRawBytes(t, err.Error())
	})
}

func TestOscalCLI_VerifyDetectsTamper(t *testing.T) {
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	t.Setenv("OSCAL_SIGNING_KEY", "")
	dir := writeUnsignedBundle(t)
	if out, err := runOscalSignCmd(t, "sign", dir); err != nil {
		t.Fatalf("sign: %v\n%s", err, out)
	}
	// Tamper a member file on disk after signing.
	if err := os.WriteFile(filepath.Join(dir, "ssp.json"), []byte(`{"evil":true}`), 0o600); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	_, err := runOscalSignCmd(t, "verify", dir, "--skip-signer-check")
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("verify of a tampered member = %v, want a digest mismatch", err)
	}
	if got := exitStatus(err); got != 1 {
		t.Errorf("exit status of a failed bundle = %d, want 1", got)
	}
}

func TestOscalCLI_ConfigCheckEmbedded(t *testing.T) {
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	out, err := runOscalSignCmd(t, "config-check")
	if err != nil {
		t.Fatalf("config-check: %v\n%s", err, out)
	}
	if !strings.Contains(out, "embedded-ed25519") || !strings.Contains(out, "OK") {
		t.Errorf("config-check output unexpected:\n%s", out)
	}
}

func TestOscalCLI_ConfigCheckKMSNoBinaryOverrideMissing(t *testing.T) {
	// Point at a nonexistent cosign binary so Available() is false, with a
	// well-formed KMS ref — config-check must report the missing binary.
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "cosign-kms")
	t.Setenv("ATLAS_COSIGN_KMS_REF", "awskms:///alias/atlas-oscal")
	t.Setenv("ATLAS_COSIGN_BINARY", "/nonexistent/cosign-xyz")
	_, err := runOscalSignCmd(t, "config-check")
	if err == nil {
		t.Fatal("config-check must fail when the configured cosign binary is absent")
	}
}

func TestOscalCLI_ConfigCheckRejectsKeylessWithoutEndpoints(t *testing.T) {
	// Keyless selected but no private Fulcio/Rekor configured → rejected
	// (opt-in is not satisfied; P0-414-3). Clear any inherited endpoints.
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "cosign-keyless")
	t.Setenv("ATLAS_COSIGN_FULCIO_URL", "")
	t.Setenv("ATLAS_COSIGN_REKOR_URL", "")
	if _, err := runOscalSignCmd(t, "config-check"); err == nil {
		t.Fatal("config-check must reject cosign-keyless without private Sigstore endpoints")
	}
}

func TestOscalCLI_ConfigCheckKeylessOptIn(t *testing.T) {
	// Keyless opt-in with private endpoints configured. The cosign binary is
	// pointed at a nonexistent path so the check fails on "binary not found"
	// rather than attempting a real keyless sign — which is the correct
	// behavior to assert here (the mode resolves; the prerequisite check
	// runs).
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "cosign-keyless")
	t.Setenv("ATLAS_COSIGN_FULCIO_URL", "https://fulcio.atlas.internal")
	t.Setenv("ATLAS_COSIGN_REKOR_URL", "https://rekor.atlas.internal")
	t.Setenv("ATLAS_COSIGN_BINARY", "/nonexistent/cosign-xyz")
	out, err := runOscalSignCmd(t, "config-check")
	if err == nil {
		t.Fatal("config-check must fail when the cosign binary is missing")
	}
	// The resolved-mode line should still have printed before the failure.
	if !strings.Contains(out, "cosign-keyless") {
		t.Errorf("output should report the resolved keyless mode, got %q", out)
	}
}

// Both cosign modes report the version and fail on one atlas will not sign
// with, with no --probe (#3420).
func TestOscalCLI_ConfigCheckCosignVersion(t *testing.T) {
	for _, mode := range []string{"cosign-kms", "cosign-keyless"} {
		for version, ok := range map[string]bool{"v3.1.7": true, "v3.0.6": false} {
			bin := filepath.Join(t.TempDir(), "cosign")
			stub := "#!/bin/sh\necho '{\"gitVersion\":\"" + version + "\"}'\n"
			if err := os.WriteFile(bin, []byte(stub), 0o700); err != nil { //nolint:gosec // test stub
				t.Fatal(err)
			}
			t.Setenv("ATLAS_OSCAL_SIGNING_MODE", mode)
			t.Setenv("ATLAS_COSIGN_KMS_REF", "awskms:///alias/atlas-oscal")
			t.Setenv("ATLAS_COSIGN_FULCIO_URL", "https://fulcio.atlas.internal")
			t.Setenv("ATLAS_COSIGN_REKOR_URL", "https://rekor.atlas.internal")
			t.Setenv("ATLAS_COSIGN_BINARY", bin)
			out, err := runOscalSignCmd(t, "config-check")
			if ok {
				if err != nil || !strings.Contains(out, version) || !strings.Contains(out, "config-check: OK") {
					t.Errorf("%s %s: err = %v, out:\n%s", mode, version, err, out)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), "too old to sign") || strings.Contains(out, "config-check: OK") {
				t.Errorf("%s %s: err = %v, want a refusal, out:\n%s", mode, version, err, out)
			}
		}
	}
}

func TestOscalCLI_SignMissingBundle(t *testing.T) {
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	if _, err := runOscalSignCmd(t, "sign", t.TempDir()); err == nil {
		t.Fatal("sign must fail when manifest.json is absent")
	}
}

// Each half of a certificate name alone is not enough, and the Rekor address
// and both names can come from the environment.
func TestOscalCLI_VerifyKeylessSignerFromFlagsAndEnv(t *testing.T) {
	for _, env := range []string{"ATLAS_COSIGN_REKOR_URL", "ATLAS_COSIGN_KEYLESS_IDENTITY", "ATLAS_COSIGN_KEYLESS_OIDC_ISSUER"} {
		unsetenv(t, env)
	}
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "embedded-ed25519")
	t.Setenv("OSCAL_SIGNING_KEY", "")
	dir := writeUnsignedBundle(t)
	if out, err := runOscalSignCmd(t, "sign", dir); err != nil {
		t.Fatalf("sign: %v\n%s", err, out)
	}
	manifest := filepath.Join(dir, "manifest.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	edited := strings.NewReplacer(
		`"mode": "embedded-ed25519"`, `"mode": "cosign-keyless"`,
		`"algorithm": "ed25519"`, `"algorithm": "cosign-keyless", "keyless": {
      "certificate": "cert", "certificate_identity": "id", "certificate_oidc_issuer": "iss",
      "rekor_log_index": 1, "rekor_url": "https://rekor.example"}`,
	).Replace(string(raw))
	if err := os.WriteFile(manifest, []byte(edited), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	stub := filepath.Join(t.TempDir(), "cosign")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatalf("write stub: %v", err)
	}
	t.Setenv("ATLAS_OSCAL_SIGNING_MODE", "")
	t.Setenv("ATLAS_COSIGN_BINARY", stub)

	t.Setenv("ATLAS_COSIGN_REKOR_URL", "https://rekor.example")
	for _, half := range [][]string{{"--identity", "id"}, {"--issuer", "iss"}} {
		out, err := runOscalSignCmd(t, append([]string{"verify", dir}, half...)...)
		if err == nil || !strings.Contains(err.Error(), "signer not checked") {
			t.Errorf("%v alone: err = %v\n%s", half, err, out)
		}
	}
	t.Setenv("ATLAS_COSIGN_KEYLESS_IDENTITY", "id")
	t.Setenv("ATLAS_COSIGN_KEYLESS_OIDC_ISSUER", "iss")
	out, err := runOscalSignCmd(t, "verify", dir)
	if err != nil || !strings.HasPrefix(out, "OK: ") {
		t.Errorf("signer from the environment: err = %v\n%s", err, out)
	}
}
