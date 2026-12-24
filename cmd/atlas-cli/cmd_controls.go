package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/cmd/atlas-cli/cmdhttp"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/control/bundletest"
	sdk "github.com/mgoodric/security-atlas/pkg/sdk-go"
	"github.com/mgoodric/security-atlas/pkg/sdk-go/oauth"
)

// controlsAuthState holds the slice-196 OAuth client_credentials
// authentication state for `atlas-cli controls upload`. When
// `--client-id` + `--client-secret` are both set, the upload routes
// through pkg/sdk-go/oauth.NewClient to acquire a JWT bearer;
// otherwise the legacy slice-037 `--token` path is used.
//
// Package-global so the cobra flag bindings can populate it. The
// resetControlsAuth helper in cmd_controls_test.go clears it between
// tests.
type controlsAuthState struct {
	clientID     string
	clientSecret string
	issuer       string
	useOAuth     bool // set by resolveControlsAuth when OAuth flags select the OAuth path
}

var controlsAuth controlsAuthState

// acquireControlsBearer returns the bearer string to present on the
// upload request. When controlsAuth.useOAuth is true (set by
// resolveControlsAuth when --client-id + --client-secret are paired),
// the bearer is a JWT acquired from /oauth/token via the slice 191
// pkg/sdk-go/oauth helper. Otherwise, the legacy --token / env value
// is returned verbatim.
//
// The acquire path establishes a short-lived oauth.Client per upload
// invocation — atlas-cli is single-shot so cache + refresh do not
// matter. The client carries the slice 188 60-second refresh leeway
// and 30-second HTTP timeout by default.
func acquireControlsBearer(ctx context.Context) (string, error) {
	if !controlsAuth.useOAuth {
		return common.token, nil
	}
	cli, err := oauth.NewClient(oauth.Config{
		ClientID:     controlsAuth.clientID,
		ClientSecret: controlsAuth.clientSecret,
		IssuerURL:    controlsAuth.issuer,
		// #2257: the client secret goes to the issuer; cmdhttp refuses a
		// non-loopback http:// issuer before it is sent.
		HTTPClient: cmdhttp.Client(oauth.DefaultHTTPTimeout),
	})
	if err != nil {
		return "", fmt.Errorf("oauth client: %w", err)
	}
	tok, err := cli.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("acquire oauth token: %w", err)
	}
	return tok, nil
}

// resolveControlsAuth picks the authentication strategy for
// `controls upload` based on the flags + env. Returns:
//
//   - nil error + controlsAuth.useOAuth=true   when --client-id +
//     --client-secret are both set (OAuth client_credentials path).
//   - nil error + controlsAuth.useOAuth=false  when --client-id +
//     --client-secret are both UNSET and --token / SECURITY_ATLAS_TOKEN
//     resolves successfully (legacy slice-037 path).
//   - non-nil error                            when --client-id is set
//     alone (or --client-secret alone), or when neither auth path
//     resolves.
//
// The OAuth issuer URL defaults to --endpoint when --issuer is not
// supplied — the bootstrap container always points both at the same
// in-network atlas URL.
func resolveControlsAuth() error {
	// AC-2 of slice 196: --client-id + --client-secret select the OAuth
	// path. Both must be set together — a partial pair is a
	// misconfiguration the CLI calls out explicitly rather than letting
	// the server return a confusing 401.
	if controlsAuth.clientID != "" || controlsAuth.clientSecret != "" {
		if controlsAuth.clientID == "" {
			return fmt.Errorf("--client-id is required when --client-secret is set")
		}
		if controlsAuth.clientSecret == "" {
			return fmt.Errorf("--client-secret is required when --client-id is set")
		}
		// --endpoint is still required for the upload URL itself even
		// in the OAuth path — the JWT is acquired from the issuer and
		// then presented to the same atlas /v1 upload endpoint.
		if common.endpoint == "" {
			common.endpoint = os.Getenv("SECURITY_ATLAS_ENDPOINT")
		}
		if common.endpoint == "" {
			return fmt.Errorf("--endpoint or SECURITY_ATLAS_ENDPOINT is required")
		}
		if controlsAuth.issuer == "" {
			controlsAuth.issuer = common.endpoint
		}
		controlsAuth.useOAuth = true
		return nil
	}
	// AC-4 transitional: --token still drives the legacy slice-037 path.
	// resolveHTTP enforces --endpoint and a bearer.
	return resolveHTTP()
}

// newControlsCmd registers `security-atlas-cli controls {validate,upload}`.
//
// `validate` is local-only: no network, no auth. It parses the bundle and
// runs the structural validator. AC-2.
//
// `upload` ships the bundle to POST /v1/controls:upload-bundle. AC-3.
func newControlsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "controls",
		Short: "control-as-code bundle authoring (validate / upload) and control sheet import",
	}
	cmd.AddCommand(newControlsValidateCmd())
	cmd.AddCommand(newControlsUploadCmd())
	cmd.AddCommand(newControlsPinSCFReleaseCmd())
	cmd.AddCommand(newControlsCarryForwardCmd())
	cmd.AddCommand(newControlsTestCmd())
	cmd.AddCommand(newControlsImportCmd())
	return cmd
}

// newControlsTestCmd registers `controls test <bundle-dir>` — the slice-496
// control-bundle test runner. It is local-only: no network, no auth. It loads
// the bundle's tests/ directory, feeds each test case's fixture evidence
// through the SAME evaluation engine the live path uses (internal/eval), and
// reports per-case pass/fail. Exit code is non-zero on any failure or error so
// it slots into CI for community-contributed bundles (AC-5 / P0-496-6).
//
// The runner uses NO live database for Rego/JSON-path bundles (AC-9); a SQL
// query reports an actionable "needs a database" error rather than a false
// pass.
func newControlsTestCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "test <bundle-dir>",
		Short: "run a control bundle's test cases locally (fixture evidence -> expected pass/fail)",
		Long: "Execute the test cases in a control bundle's tests/ directory. Each case " +
			"declares fixture evidence records and an expected_state (pass|fail|na|inconclusive); " +
			"the runner feeds the fixtures through the live evaluation engine and asserts the " +
			"produced state matches. Exits non-zero on any failing or errored case.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runControlsTest(cmd, args[0], jsonOut)
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit the test report as JSON")
	return cmd
}

// runControlsTest executes the runner and renders the report. Returns a
// non-nil error (so cobra exits non-zero) when any case failed or errored.
func runControlsTest(cmd *cobra.Command, bundleDir string, jsonOut bool) error {
	rep, err := bundletest.Run(cmd.Context(), bundleDir, bundletest.Options{})
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return fmt.Errorf("encode report: %w", err)
		}
	} else {
		renderTestReportText(out, rep)
	}

	if len(rep.Cases) == 0 {
		// No tests is a warning, not a failure: a bundle may legitimately ship
		// without tests yet. Surface it on stderr so CI logs flag it.
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: bundle %q declares no test cases (tests/ is absent or empty)\n", rep.BundleID)
		return nil
	}
	if !rep.AllPassed() {
		// A plain error so cobra exits non-zero (AC-5 / P0-496-6). SilenceUsage
		// + SilenceErrors are set on root, so this prints nothing extra.
		return fmt.Errorf("%d failed, %d errored of %d test case(s)", rep.Failed, rep.Errored, len(rep.Cases))
	}
	return nil
}

// renderTestReportText prints a human-readable per-case report.
func renderTestReportText(out io.Writer, rep *bundletest.Report) {
	_, _ = fmt.Fprintf(out, "bundle: %s\n", rep.BundleID)
	for _, c := range rep.Cases {
		switch {
		case c.Err != "":
			_, _ = fmt.Fprintf(out, "  ERROR %s — %s\n", c.Name, c.Err)
		case c.Passed:
			_, _ = fmt.Fprintf(out, "  PASS  %s (state=%s)\n", c.Name, c.ActualState)
		default:
			_, _ = fmt.Fprintf(out, "  FAIL  %s (expected=%s actual=%s)\n", c.Name, c.ExpectedState, c.ActualState)
		}
	}
	for _, w := range rep.Warnings {
		_, _ = fmt.Fprintf(out, "  WARN  %s\n", w)
	}
	_, _ = fmt.Fprintf(out, "%d passed, %d failed, %d errored of %d\n",
		rep.Passed, rep.Failed, rep.Errored, len(rep.Cases))
}

// gateRejectionBody mirrors the controls API gateRejectionResp shape so the CLI
// can decode a 400 from the slice-574 upload test-gate and render its per-case
// report (AC-5).
type gateRejectionBody struct {
	Error  string             `json:"error"`
	Reason string             `json:"reason"`
	Report *bundletest.Report `json:"test_report"`
}

// renderGateRejection decodes an upload-gate 400 body and renders its per-case
// test report as text. Returns ("", false) when the body is not a gate
// rejection (no test_report), so the caller falls back to the raw message.
func renderGateRejection(body []byte) (string, bool) {
	var gr gateRejectionBody
	if err := json.Unmarshal(body, &gr); err != nil || gr.Report == nil {
		return "", false
	}
	var sb strings.Builder
	if gr.Error != "" {
		_, _ = fmt.Fprintf(&sb, "%s\n", gr.Error)
	}
	renderTestReportText(&sb, gr.Report)
	return strings.TrimRight(sb.String(), "\n"), true
}

func newControlsValidateCmd() *cobra.Command {
	var catalogs []string
	cmd := &cobra.Command{
		Use:   "validate <path>",
		Short: "validate a control bundle locally (no network call)",
		Long: "Parse and validate a control bundle locally. Reports the SCF release the bundle " +
			"declares (scf_release). With --scf-catalog (repeatable; the same JSON catalogs " +
			"`catalog import-scf` loads), also flags a scf_anchor_id whose meaning changed in " +
			"a release later than the declared one: renamed, split, reused for another control, " +
			"renumbered or withdrawn. Flags are warnings; they do not fail validation. " +
			"A scf_anchor_id code with no scf_release does fail it, as upload refuses it; " +
			"every such bundle is listed in one run. " +
			"A directory with no control.yaml of its own validates every bundle directory " +
			"directly under it, as `controls import export` writes them. A symlink to a " +
			"bundle directory counts as one; a broken symlink is named as skipped.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			paths, _, broken, err := bundlePathsAndSkipped(args[0])
			printBroken(out, broken)
			if err != nil {
				return err
			}
			var noRelease []string
			for _, p := range paths {
				missing, err := validateBundle(out, p, catalogs)
				if err != nil {
					if len(paths) > 1 {
						return fmt.Errorf("%s: %w", p, err)
					}
					return err
				}
				if missing {
					noRelease = append(noRelease, p)
				}
			}
			return missingSCFReleaseError(noRelease)
		},
	}
	cmd.Flags().StringArrayVar(&catalogs, "scf-catalog", nil,
		"SCF catalog JSON (repeatable); flags scf_anchor_id codes whose meaning changed in a release later than the bundle's scf_release")
	return cmd
}

// missingSCFReleaseError is the validate failure naming every bundle whose
// scf_anchor_id code has no scf_release (#1774), or nil for none.
func missingSCFReleaseError(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	return fmt.Errorf("%d bundle(s) name scf_anchor_id as an SCF code but declare no scf_release, which upload refuses: %s; add `scf_release: <release>` to each control.yaml, naming the SCF release its code is from (e.g. `scf_release: test-2026.3`)",
		len(paths), strings.Join(paths, ", "))
}

// validateBundle validates one bundle and prints its report. missing reports
// a scf_anchor_id code with no scf_release (#1774); the caller collects
// those across a directory rather than stopping at the first.
func validateBundle(out io.Writer, path string, catalogs []string) (missing bool, err error) {
	bundle, err := loadBundleFromPath(path)
	if err != nil {
		return false, err
	}
	_, _ = fmt.Fprintf(out, "OK bundle_id=%s title=%q implementation_type=%s manifest_hash=%s\n",
		bundle.Manifest.BundleID,
		bundle.Manifest.Title,
		bundle.Manifest.ImplementationType,
		bundle.ManifestHashHex,
	)
	if len(bundle.Manifest.EvidenceQueries) > 0 {
		_, _ = fmt.Fprintf(out, "    evidence_queries=%d\n", len(bundle.Manifest.EvidenceQueries))
	}
	for _, w := range bundle.Manifest.UnkindedQueryWarnings() {
		_, _ = fmt.Fprintf(out, "    WARN %s\n", w)
	}
	fixtureWarnings, err := kindlessFixtureWarnings(path, bundle)
	if err != nil {
		return false, err
	}
	for _, w := range fixtureWarnings {
		_, _ = fmt.Fprintf(out, "    WARN %s\n", w)
	}
	if err := bundle.ValidateApplicabilityExpr(); err != nil {
		return false, err
	}
	return bundle.Manifest.MissingSCFRelease(), reportSCFRelease(out, &bundle.Manifest, catalogs)
}

// kindlessFixtureWarnings loads the bundle's test cases (tests/ beside a
// directory's control.yaml, or the tarball's tests/*.yaml) and returns
// bundletest.KindlessRecordWarnings for them (#2882).
func kindlessFixtureWarnings(path string, bundle *control.Bundle) ([]string, error) {
	var cases []bundletest.TestCase
	var err error
	if info, serr := os.Stat(path); serr == nil && info.IsDir() {
		cases, err = bundletest.LoadTestCases(path)
	} else {
		cases, err = bundletest.LoadTestCasesFromFiles(bundle.TestFiles)
	}
	if err != nil {
		return nil, err
	}
	qs := make([]bundletest.ManifestQuery, 0, len(bundle.Manifest.EvidenceQueries))
	for _, q := range bundle.Manifest.EvidenceQueries {
		qs = append(qs, bundletest.ManifestQuery{Language: q.Language, Expression: q.Expression, EvidenceKind: q.EvidenceKind})
	}
	return bundletest.KindlessRecordWarnings(bundletest.QueriesFromManifest(qs), cases), nil
}

// bundlePathsAndSkipped returns path itself unless it is a directory without a
// control.yaml; then it returns each directory directly under it that has one,
// in name order (#1784), and refuses a directory with none. It also counts the
// directories directly under a folder of bundles that have no control.yaml;
// `controls upload` reports that count as "skipped" (#3129). A symlink to a directory is
// followed (os.Stat), as the old bootstrap `*/` glob did; a broken symlink is
// counted in skipped and its path is returned in broken, so the caller can
// name it (#3155).
func bundlePathsAndSkipped(path string) (bundles []string, skipped int, broken []string, err error) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return []string{path}, 0, nil, nil
	}
	if _, err := os.Stat(filepath.Join(path, "control.yaml")); err == nil {
		return []string{path}, 0, nil, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("read %s: %w", path, err)
	}
	for _, e := range entries {
		p := filepath.Join(path, e.Name())
		if e.Type()&os.ModeSymlink != 0 {
			target, serr := os.Stat(p)
			if serr != nil {
				// Hidden names are not counted, as for a hidden directory below.
				if !strings.HasPrefix(e.Name(), ".") {
					skipped++
					broken = append(broken, p)
				}
				continue
			}
			if !target.IsDir() {
				continue
			}
		} else if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(p, "control.yaml")); err == nil {
			bundles = append(bundles, p)
		} else if !strings.HasPrefix(e.Name(), ".") {
			// Hidden directories without a control.yaml (.git, .cache) are not counted as skipped.
			skipped++
		}
	}
	if len(bundles) == 0 {
		return nil, 0, broken, fmt.Errorf("%s has no control.yaml, and no bundle directory under it has one", path)
	}
	return bundles, skipped, broken, nil
}

// printBroken names each broken symlink bundlePathsAndSkipped found (#3155).
func printBroken(out io.Writer, broken []string) {
	for _, b := range broken {
		_, _ = fmt.Fprintf(out, "%s: skipped: broken symlink\n", b)
	}
}

func newControlsUploadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upload <path>",
		Short: "upload a control bundle, or every bundle directory under a folder, to the platform",
		Long: "Upload a control bundle (a directory with control.yaml, or a .tar.gz/.tgz). " +
			"A directory with no control.yaml of its own uploads every bundle directory " +
			"directly under it, as `controls validate` does. A folder upload continues past " +
			"a bundle that fails, prints `<path>: uploaded` or `<path>: failed: <reason>` per bundle, then `uploaded N, skipped N, failed N` (skipped counts " +
			"non-hidden subdirectories without a control.yaml, and broken symlinks, which are also named as `<path>: skipped: broken symlink`), " +
			"and exits non-zero if any bundle failed. A symlink to a bundle directory is followed.",
		Args: cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			return resolveControlsAuth()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runControlsUpload(cmd.OutOrStdout(), args[0], uploadBundleHTTP)
		},
	}
	// Slice 196: OAuth client_credentials flags. When both --client-id +
	// --client-secret are set, the upload acquires a JWT via the slice
	// 191 oauth.NewClient (pkg/sdk-go/oauth) and presents that JWT to
	// /v1/controls:upload-bundle instead of the legacy slice-037
	// --token bearer. The bootstrap container uses these flags.
	cmd.Flags().StringVar(&controlsAuth.clientID, "client-id", "",
		"OAuth client_id (paired with --client-secret to select OAuth client_credentials)")
	cmd.Flags().StringVar(&controlsAuth.clientSecret, "client-secret", "",
		"OAuth client_secret (paired with --client-id to select OAuth client_credentials)")
	cmd.Flags().StringVar(&controlsAuth.issuer, "issuer", "",
		"OAuth issuer URL (defaults to --endpoint when unset)")
	return cmd
}

// runControlsUpload uploads the bundle at path, or each bundle under a folder
// of bundles (#3129). A single bundle behaves as it always did: the local
// validation or upload error is returned as is and no summary is printed. A
// folder continues past a failing bundle, prints one line per bundle (path and
// outcome) and then the summary line, and
// returns an error naming every failure if any bundle failed.
func runControlsUpload(out io.Writer, path string, upload func(string) error) error {
	paths, skipped, broken, err := bundlePathsAndSkipped(path)
	printBroken(out, broken)
	if err != nil {
		return err
	}
	send := func(p string) error {
		// Validate locally first so we never burn a network round trip
		// on a malformed bundle.
		if _, err := loadBundleFromPath(p); err != nil {
			return err
		}
		return upload(p)
	}
	if len(paths) == 1 && paths[0] == path {
		return send(path)
	}
	var failures []string
	uploaded := 0
	for _, p := range paths {
		if err := send(p); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", p, err))
			// First line only: a test-gate rejection is a multi-line report,
			// which the final error below carries in full.
			reason, _, _ := strings.Cut(err.Error(), "\n")
			_, _ = fmt.Fprintf(out, "%s: failed: %s\n", p, reason)
			continue
		}
		uploaded++
		_, _ = fmt.Fprintf(out, "%s: uploaded\n", p)
	}
	_, _ = fmt.Fprintf(out, "uploaded %d, skipped %d, failed %d\n", uploaded, skipped, len(failures))
	if len(failures) > 0 {
		return fmt.Errorf("%d of %d bundle(s) failed to upload:\n%s", len(failures), len(paths), strings.Join(failures, "\n"))
	}
	return nil
}

// uploadRoleHint tells an OAuth client that was refused for its roles how to
// get the upload role. The server's body says only "forbidden".
func uploadRoleHint(status int, body []byte) string {
	var refusal struct {
		Error string `json:"error"`
	}
	if status != http.StatusForbidden || !controlsAuth.useOAuth ||
		json.Unmarshal(body, &refusal) != nil || refusal.Error != "forbidden" {
		return ""
	}
	return fmt.Sprintf("\nuploading takes the admin role; grant it with: atlas-cli oauth grant-role %s admin", controlsAuth.clientID)
}

// loadBundleFromPath dispatches on path shape: directory -> ParseDirectory,
// tarball (.tar.gz / .tgz file) -> ParseTarball.
func loadBundleFromPath(path string) (*control.Bundle, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if info.IsDir() {
		return control.ParseDirectory(path)
	}
	low := strings.ToLower(path)
	if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", path, err)
		}
		defer func() { _ = f.Close() }()
		return control.ParseTarball(f)
	}
	return nil, fmt.Errorf("bundle path must be a directory or *.tar.gz/*.tgz file: %s", path)
}

// uploadBundleHTTP sends the bundle to the platform. For tarballs we POST
// multipart with the file part; for directories we tar them in-process and
// POST the tarball. JSON inline mode is also available via the API but the
// CLI prefers tarballs so the manifest hash matches what the server stores.
func uploadBundleHTTP(path string) error {
	tarBytes, err := buildTarballForUpload(path)
	if err != nil {
		return err
	}

	endpoint := strings.TrimRight(common.endpoint, "/")
	url := endpoint + "/v1/controls:upload-bundle"
	body := &bytes.Buffer{}
	mp := multipart.NewWriter(body)
	part, err := mp.CreateFormFile("bundle.tar.gz", filepath.Base(path)+".tar.gz")
	if err != nil {
		return fmt.Errorf("multipart create: %w", err)
	}
	if _, err := part.Write(tarBytes); err != nil {
		return fmt.Errorf("multipart write: %w", err)
	}
	if err := mp.Close(); err != nil {
		return fmt.Errorf("multipart close: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Content-Type", mp.FormDataContentType())

	// Slice 196: when --client-id + --client-secret are set, acquire a
	// JWT bearer via pkg/sdk-go/oauth (the slice 191 cache-and-refresh
	// helper) and present that instead of the legacy --token bearer.
	bearer, err := acquireControlsBearer(req.Context())
	if err != nil {
		return err
	}
	req.Header.Set(sdk.MetadataAuthorization, sdk.BearerPrefix+bearer)

	// #2257: cmdhttp refuses plain http:// to a non-loopback endpoint.
	resp, err := cmdhttp.Client(30 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	rspBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	if resp.StatusCode >= 400 {
		// Slice 574: when the upload test-gate rejects the bundle, the body is a
		// structured per-case report. Render it readably (AC-5) so the author
		// sees which fixture failed, not just a JSON blob.
		if msg, ok := renderGateRejection(rspBody); ok {
			return fmt.Errorf("upload failed: HTTP %d: bundle rejected by the upload test-gate\n%s", resp.StatusCode, msg)
		}
		return fmt.Errorf("upload failed: HTTP %d: %s%s", resp.StatusCode,
			strings.TrimSpace(string(rspBody)), uploadRoleHint(resp.StatusCode, rspBody))
	}

	// Pretty-print the JSON response.
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, rspBody, "", "  "); err == nil {
		fmt.Println(pretty.String())
	} else {
		fmt.Println(string(rspBody))
	}
	// Issue #1738: surface the no-framework-credit anchor warning on stderr so
	// it is not lost in the JSON.
	var warn struct {
		AnchorWarning string `json:"anchor_warning"`
	}
	if json.Unmarshal(rspBody, &warn) == nil && warn.AnchorWarning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warn.AnchorWarning)
	}
	return nil
}
