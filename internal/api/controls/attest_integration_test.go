//go:build integration

// Slice 011 — HTTP-level integration tests for the manual control
// attestation endpoint. Real Postgres + real schema registry + real
// slice-013 ingest service. The optional artifact upload path is only
// exercised when MINIO_ENDPOINT is set; otherwise we skip the
// artifact_id sub-tests but still cover the no-file happy path.
//
// Mirrors the scaffold in internal/api/artifacts/integration_test.go.

package controls_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/artifact"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

// ----- tenant + SCF anchor scaffolding (mirrors slice-009) -----

// freshTenant returns a brand-new tenant id and registers cleanup. The
// cleanup is a pure tenant-scoped DELETE returning a string, so it
// delegates to dbtest.SeedTenant (slice 435 / 742 drain batch 23).
func freshTenant(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	return dbtest.SeedTenant(t, admin,
		"evidence_audit_log",
		"control_evaluations",
		"evidence_records",
		"controls",
	)
}

func seedSCFAnchor(t *testing.T, admin *pgxpool.Pool, code, family string) string {
	t.Helper()
	ctx := context.Background()

	frameworkID := dbtest.SCFFrameworkID(t, admin)

	var versionID uuid.UUID
	err := admin.QueryRow(ctx, `
		SELECT id FROM framework_versions
		WHERE framework_id = $1 AND status = 'current'
	`, frameworkID).Scan(&versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		versionID = uuid.New()
		if _, err := admin.Exec(ctx, `
			INSERT INTO framework_versions
				(id, tenant_id, framework_id, version, status)
			VALUES ($1, NULL, $2, 'test-1.0', 'current')
		`, versionID, frameworkID); err != nil {
			t.Fatalf("insert framework_version: %v", err)
		}
	} else if err != nil {
		t.Fatalf("lookup framework_version: %v", err)
	}

	id := uuid.New()
	if _, err := admin.Exec(ctx, `
		INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (framework_version_id, scf_id) DO NOTHING
	`, id, versionID, code, family, "Test anchor "+code); err != nil {
		t.Fatalf("insert anchor: %v", err)
	}
	return code
}

// ----- schema registry bootstrap (mirrors slice-013) -----

func bootRegistry(t *testing.T, admin *pgxpool.Pool) *schemaregistry.Service {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	conn, err := admin.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire admin conn: %v", err)
	}
	defer conn.Release()
	// Best-effort advisory lock; we don't strictly need to block
	// parallel test packages because the registry seed is idempotent
	// (ON CONFLICT DO NOTHING). The lock keeps log output clean.
	_ = advisorylock.SessionLock(ctx, conn, advisorylock.IntegrationTestSeed, advisorylock.TestKeyControlAttest)
	defer func() {
		_ = advisorylock.SessionUnlock(context.Background(), conn, advisorylock.IntegrationTestSeed, advisorylock.TestKeyControlAttest)
	}()

	platform, err := schemaregistry.LoadPlatformSchemas(schemaregistry.PlatformSchemasFS())
	if err != nil {
		t.Fatalf("LoadPlatformSchemas: %v", err)
	}
	for _, ps := range platform {
		anchors := ps.DefaultSCFAnchors
		if anchors == nil {
			anchors = []string{}
		}
		// parseSemverParts inline (avoid cross-package helper).
		major, minor, patch, perr := parseSemverParts(ps.Semver)
		if perr != nil {
			t.Fatalf("parse semver %s: %v", ps.Semver, perr)
		}
		_, err := conn.Exec(ctx, `
			INSERT INTO evidence_kind_schemas
				(id, tenant_id, kind, semver, major, minor, patch,
				 schema_json, owner, default_scf_anchors, created_by)
			VALUES
				(gen_random_uuid(), NULL, $1, $2, $3, $4, $5,
				 $6::jsonb, $7, $8, 'slice-011-test-bootstrap')
			ON CONFLICT (kind, semver) WHERE tenant_id IS NULL DO NOTHING
		`, ps.Kind, ps.Semver, major, minor, patch,
			string(ps.SchemaJSON), ps.Owner, anchors)
		if err != nil {
			t.Fatalf("seed %s/%s: %v", ps.Kind, ps.Semver, err)
		}
	}

	reg := schemaregistry.NewService(admin)
	if err := reg.LoadFromDB(ctx); err != nil {
		t.Fatalf("LoadFromDB: %v", err)
	}
	for _, v := range []string{"1.1.0", "1.2.0", "1.4.0"} {
		if !reg.IsRegistered("manual.attestation.v1", v) {
			t.Fatalf("boot: manual.attestation.v1/%s missing from cache", v)
		}
	}
	return reg
}

func parseSemverParts(s string) (major, minor, patch int, err error) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("semver must have three parts: %s", s)
	}
	_, err = fmt.Sscanf(s, "%d.%d.%d", &major, &minor, &patch)
	return
}

// ----- optional MinIO scaffolding (skip-aware) -----

func optionalArtifactStore(t *testing.T, app *pgxpool.Pool) *artifact.Store {
	t.Helper()
	endpoint := os.Getenv("MINIO_ENDPOINT")
	if endpoint == "" {
		return nil
	}
	bucket := os.Getenv("MINIO_BUCKET")
	if bucket == "" {
		bucket = "atlas-artifacts-test"
	}
	access := os.Getenv("MINIO_ACCESS_KEY")
	if access == "" {
		access = "minioadmin"
	}
	secret := os.Getenv("MINIO_SECRET_KEY")
	if secret == "" {
		secret = "minioadmin"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(access, secret, "")),
	)
	if err != nil {
		t.Fatalf("aws config: %v", err)
	}
	cli := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})
	if _, err := cli.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		if !strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") &&
			!strings.Contains(err.Error(), "BucketAlreadyExists") {
			t.Fatalf("CreateBucket: %v", err)
		}
	}
	store, err := artifact.NewStore(artifact.Config{
		Pool:      app,
		S3:        cli,
		Presigner: &artifact.S3Presigner{Bucket: bucket, Client: s3.NewPresignClient(cli)},
		Bucket:    bucket,
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

// ----- server harness -----

type setupResult struct {
	server    *httptest.Server
	adminBear string
	ownerBear string
	plainBear string
	// viewerBear is a live viewer's session (#2523).
	viewerBear string
	tenant     string
	// admin is the migrate pool; ownerUser is the user behind ownerBear,
	// whose live user_roles a test may change mid-session (#2523).
	admin     *pgxpool.Pool
	ownerUser uuid.UUID
	registry  *schemaregistry.Service
	hasMinIO  bool
	bucket    string
	// scfRelease is the SCF release the seeded IAC-37 anchor is in; every
	// fixture bundle declares it (#1774).
	scfRelease string
	// session issues a bearer for a new user holding the given live roles.
	session func(roles ...string) (uuid.UUID, string)
}

// scfReleaseOf returns the label of the current SCF release that holds
// code, where seedSCFAnchor put it.
func scfReleaseOf(t *testing.T, admin *pgxpool.Pool, code string) string {
	t.Helper()
	var label string
	if err := admin.QueryRow(context.Background(), `
		SELECT fv.version FROM scf_anchors a
		JOIN framework_versions fv ON fv.id = a.framework_version_id
		JOIN frameworks f ON f.id = fv.framework_id
		WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.status = 'current' AND a.scf_id = $1`,
		code).Scan(&label); err != nil {
		t.Fatalf("SCF release of %s: %v", code, err)
	}
	return label
}

// withSCFRelease adds `scf_release: release` after a manifest's
// scf_anchor_id line: upload requires it for a code (#1774).
func withSCFRelease(manifest, release string) string {
	i := strings.Index(manifest, "scf_anchor_id: ")
	if i < 0 {
		return manifest
	}
	eol := strings.IndexByte(manifest[i:], '\n')
	if eol < 0 {
		return manifest + "\nscf_release: " + release + "\n"
	}
	at := i + eol + 1
	return manifest[:at] + "scf_release: " + release + "\n" + manifest[at:]
}

const ownerRole = "control_owner"

// setupHTTP builds an HTTP test server with auth, authz, ingest, registry,
// optional artifact store. Four pre-issued credentials are returned:
// admin, owner (a user session holding live control_owner), plain (a user
// session holding live grc_engineer, which OPA lets write but which is not
// the control's owner_role) and viewer (live viewer, which OPA refuses).
//
// #2523: the attest gate counts a user session's live user_roles, which the
// authz middleware resolves, so the server runs it with a DB roles resolver.
// Each session's role claim matches its live roles at mint time.
func setupHTTP(t *testing.T) setupResult {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	reg := bootRegistry(t, admin)
	seedSCFAnchor(t, admin, "IAC-37", "IAC")
	scfRelease := scfReleaseOf(t, admin, "IAC-37")
	tenant := freshTenant(t, admin)

	ingester := ingest.New(app, reg)
	store := optionalArtifactStore(t, app)
	bucket := ""
	if store != nil {
		bucket = store.Bucket()
	}

	srv := api.New(api.Config{
		RotationGrace:  time.Hour,
		SchemaRegistry: reg,
		IngestService:  ingester,
		ArtifactStore:  store,
	})
	srv.AttachDB(app)
	engine, err := authz.NewEngine(context.Background(), authz.NewDBRolesResolver(app))
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	srv.AttachAuthz(engine, authz.NewAuditWriter(app))

	// Slice 197: JWT bearers via slice 190 path.
	tenantUUID := uuid.MustParse(tenant)
	session := func(roles ...string) (uuid.UUID, string) {
		u := seedRoleUser(t, admin, tenant, roles...)
		c := testjwt.OwnerFor(tenantUUID, roles)
		c.Subject = "user:" + u.String()
		return u, srv.IssueTestJWT(t, c)
	}
	adminBear := srv.IssueTestJWT(t, testjwt.AdminFor(tenantUUID))
	ownerUser, ownerBear := session(ownerRole)
	_, plainBear := session("grc_engineer")
	_, viewerBear := session("viewer")

	h := srv.HTTPHandlerForTests()
	if h == nil {
		t.Fatal("HTTPHandlerForTests nil")
	}
	ts := httptest.NewServer(h)
	t.Cleanup(func() {
		ts.Close()
	})
	return setupResult{
		server:     ts,
		adminBear:  adminBear,
		ownerBear:  ownerBear,
		plainBear:  plainBear,
		viewerBear: viewerBear,
		tenant:     tenant,
		admin:      admin,
		ownerUser:  ownerUser,
		registry:   reg,
		hasMinIO:   store != nil,
		bucket:     bucket,
		scfRelease: scfRelease,
		session:    session,
	}
}

// seedRoleUser inserts an active user in tenant holding roles in user_roles,
// removed at cleanup.
func seedRoleUser(t *testing.T, admin *pgxpool.Pool, tenant string, roles ...string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO users (id, tenant_id, email, display_name, status) VALUES ($1, $2, $3, 'attest user', 'active')`,
		id, tenant, "attest-"+id.String()+"@example.invalid"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2`, tenant, id.String())
		_, _ = admin.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	for _, r := range roles {
		grantRole(t, admin, tenant, id, r)
	}
	return id
}

func grantRole(t *testing.T, admin *pgxpool.Pool, tenant string, user uuid.UUID, role string) {
	t.Helper()
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, $3, 'test-attest')`,
		tenant, user.String(), role); err != nil {
		t.Fatalf("grant %s: %v", role, err)
	}
}

func revokeRole(t *testing.T, admin *pgxpool.Pool, tenant string, user uuid.UUID, role string) {
	t.Helper()
	if _, err := admin.Exec(context.Background(),
		`DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2 AND role = $3`,
		tenant, user.String(), role); err != nil {
		t.Fatalf("revoke %s: %v", role, err)
	}
}

// uploadBundle posts a manual control bundle owned by ownerRole and returns
// the new control id.
func uploadBundle(t *testing.T, s setupResult, bundleID string) string {
	t.Helper()
	return uploadBundleOwnedBy(t, s, bundleID, ownerRole)
}

// uploadBundleOwnedBy posts a manual control bundle whose owner_role is role
// and returns the new control id.
func uploadBundleOwnedBy(t *testing.T, s setupResult, bundleID, role string) string {
	t.Helper()
	yaml := `bundle_schema_version: "1"
bundle_id: ` + bundleID + `
title: "Manual review of access list"
implementation_type: manual_attested
scf_anchor_id: IAC-37
scf_release: ` + s.scfRelease + `
owner_role: ` + role + `
freshness_class: quarterly
manual_evidence_schema:
  type: object
  required: [reviewer]
  properties:
    reviewer:
      type: string
      minLength: 1
    notes:
      type: string
`
	body, _ := json.Marshal(map[string]string{"manifest_yaml": yaml})
	req, _ := http.NewRequestWithContext(context.Background(),
		http.MethodPost, s.server.URL+"/v1/controls:upload-bundle", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.adminBear)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload bundle: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("upload bundle: status %d body=%s", resp.StatusCode, raw)
	}
	var up struct {
		ControlID string `json:"control_id"`
	}
	if err := json.Unmarshal(raw, &up); err != nil {
		t.Fatalf("decode upload: %v body=%s", err, raw)
	}
	return up.ControlID
}

func uploadArtifact(t *testing.T, s setupResult, content []byte) string {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="evidence.pdf"`)
	h.Set("Content-Type", "application/pdf")
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	req, _ := http.NewRequestWithContext(context.Background(),
		http.MethodPost, s.server.URL+"/v1/artifacts:upload", &buf)
	req.Header.Set("Authorization", "Bearer "+s.ownerBear)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload artifact: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload artifact: status %d body=%s", resp.StatusCode, raw)
	}
	var up struct {
		Artifact struct {
			ID         string `json:"id"`
			PayloadURI string `json:"payload_uri"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(raw, &up); err != nil {
		t.Fatalf("decode artifact: %v body=%s", err, raw)
	}
	wantPrefix := "s3://" + s.bucket + "/tenant-" + s.tenant + "/"
	if !strings.HasPrefix(up.Artifact.PayloadURI, wantPrefix) {
		t.Fatalf("artifact payload_uri prefix: got %q want %q", up.Artifact.PayloadURI, wantPrefix)
	}
	return up.Artifact.ID
}

// httpJSON posts a JSON body to path and returns (status, raw body).
func httpJSON(t *testing.T, s setupResult, method, path, bearer string, body any) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(context.Background(), method, s.server.URL+path, rdr)
	req.Header.Set("Authorization", "Bearer "+bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// ----- tests -----

// AC-2 + AC-6 + ISC-7..ISC-12, ISC-24..ISC-26: full no-file happy path.
func TestAttest_HappyPath_NoArtifact(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_happy_noart")

	body := map[string]any{
		"statement": "I attest the quarterly access review was completed on time.",
		"attestation_data": map[string]any{
			"reviewer": "sample-user@example.com",
			"notes":    "no exceptions found",
		},
	}
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, body)
	if status != http.StatusCreated {
		t.Fatalf("expected 201; got %d body=%s", status, raw)
	}
	var resp struct {
		RecordID     string `json:"record_id"`
		Hash         string `json:"hash"`
		IngestedAt   string `json:"ingested_at"`
		CredentialID string `json:"credential_id"`
		Deduplicated bool   `json:"deduplicated"`
		PayloadURI   string `json:"payload_uri"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode resp: %v body=%s", err, raw)
	}
	if resp.RecordID == "" || resp.Hash == "" {
		t.Fatalf("record_id+hash must be populated: %+v", resp)
	}
	if resp.PayloadURI != "" {
		t.Fatalf("no-artifact path must yield empty payload_uri; got %q", resp.PayloadURI)
	}

	// Cross-check the ledger directly.
	admin := dbtest.NewMigratePool(t)
	var (
		kind          *string
		actorAttrib   []byte
		ingestionPath string
		payloadURI    *string
		hash          string
	)
	if err := admin.QueryRow(context.Background(), `
		SELECT evidence_kind, source_attribution, ingestion_path, payload_uri, hash
		FROM evidence_records WHERE id = $1
	`, resp.RecordID).Scan(&kind, &actorAttrib, &ingestionPath, &payloadURI, &hash); err != nil {
		t.Fatalf("verify row: %v", err)
	}
	if kind == nil || *kind != "manual.attestation.v1" {
		t.Fatalf("evidence_kind mismatch: %v", kind)
	}
	if ingestionPath != "manual_upload" {
		t.Fatalf("ingestion_path: got %q want manual_upload", ingestionPath)
	}
	if payloadURI != nil {
		t.Fatalf("payload_uri must be NULL when no artifact; got %q", *payloadURI)
	}
	if hash == "" {
		t.Fatalf("hash must be populated")
	}
	var src map[string]any
	if err := json.Unmarshal(actorAttrib, &src); err != nil {
		t.Fatalf("decode source_attribution: %v", err)
	}
	if got, _ := src["actor_type"].(string); got != "human" {
		t.Fatalf("actor_type: got %q want human", got)
	}
	// Slice 197: actor_id is the JWT subject (claims.Subject) routed
	// through jwtmw's credstore.Credential synthesis. The legacy
	// `key_` prefix from the credstore-issued bearer is gone; we now
	// assert only that an actor_id is present and non-empty.
	if got, _ := src["actor_id"].(string); got == "" {
		t.Fatalf("actor_id must be set on source_attribution; got empty")
	}

	// AC-6: audit-log row exists, decision=accepted.
	var decision, credID string
	var auditKind *string
	if err := admin.QueryRow(context.Background(), `
		SELECT decision, credential_id, evidence_kind
		FROM evidence_audit_log
		WHERE record_id = $1
	`, resp.RecordID).Scan(&decision, &credID, &auditKind); err != nil {
		t.Fatalf("verify audit: %v", err)
	}
	if decision != "accepted" {
		t.Fatalf("audit decision: got %q want accepted", decision)
	}
	// Slice 197: credential_id is the jwtmw-synthesized id (`jwt:<jti>`)
	// rather than the legacy credstore `key_<hex>` shape. We assert it
	// is non-empty.
	if credID == "" {
		t.Fatalf("audit credential_id: empty")
	}
	if auditKind == nil || *auditKind != "manual.attestation.v1" {
		t.Fatalf("audit evidence_kind: %v", auditKind)
	}
}

// AC-3 + ISC-14..ISC-16: artifact upload path. Skips when MinIO is absent.
func TestAttest_HappyPath_WithArtifact(t *testing.T) {
	s := setupHTTP(t)
	if !s.hasMinIO {
		t.Skip("MINIO_ENDPOINT not set; skipping artifact path")
	}
	controlID := uploadBundle(t, s, "attest_happy_art")
	artifactID := uploadArtifact(t, s, []byte("pretend PDF bytes "+uuid.NewString()))

	body := map[string]any{
		"statement":   "I attest with attached signed PDF.",
		"artifact_id": artifactID,
		"attestation_data": map[string]any{
			"reviewer": "sample-user@example.com",
		},
	}
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, body)
	if status != http.StatusCreated {
		t.Fatalf("expected 201; got %d body=%s", status, raw)
	}
	var resp struct {
		PayloadURI string `json:"payload_uri"`
	}
	_ = json.Unmarshal(raw, &resp)
	wantPrefix := "s3://" + s.bucket + "/tenant-" + s.tenant + "/"
	if !strings.HasPrefix(resp.PayloadURI, wantPrefix) {
		t.Fatalf("payload_uri prefix: got %q want %q", resp.PayloadURI, wantPrefix)
	}
}

// AC-5 + ISC-19: owner-role gate rejects callers without the role.
func TestAttest_Rejects_WhenCallerLacksOwnerRole(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_no_role")
	body := map[string]any{
		"statement": "I shouldn't be allowed to do this.",
		"attestation_data": map[string]any{
			"reviewer": "sample-user@example.com",
		},
	}
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.plainBear, body)
	if status != http.StatusForbidden {
		t.Fatalf("expected 403; got %d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), ownerRole) {
		t.Fatalf("403 body should name the owner_role; got %s", raw)
	}
}

// AC-5 + ISC-21: admin acts as wildcard for any owner_role.
func TestAttest_Admin_IsWildcard(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_admin_ok")
	body := map[string]any{
		"statement": "Admin attestation.",
		"attestation_data": map[string]any{
			"reviewer": "admin@example.com",
		},
	}
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.adminBear, body)
	if status != http.StatusCreated {
		t.Fatalf("expected 201; got %d body=%s", status, raw)
	}
}

// ISC-13: idempotency-key reuse with same payload returns dedup receipt.
// The body must be byte-identical across retries; we pin observed_at so
// the handler doesn't mint a fresh time.Now() and shift the canonical
// hash, which would (correctly) trip the idempotency-mismatch path.
func TestAttest_Idempotency_Dedup(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_idem")
	body := map[string]any{
		"statement":       "Same attestation twice.",
		"idempotency_key": "manual-test-" + uuid.NewString()[:8],
		"observed_at":     time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano),
		"attestation_data": map[string]any{
			"reviewer": "sample-user@example.com",
		},
	}
	status1, raw1 := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, body)
	if status1 != http.StatusCreated {
		t.Fatalf("first: expected 201; got %d body=%s", status1, raw1)
	}
	var r1 struct {
		RecordID     string `json:"record_id"`
		Deduplicated bool   `json:"deduplicated"`
	}
	_ = json.Unmarshal(raw1, &r1)
	if r1.Deduplicated {
		t.Fatalf("first request must not be deduplicated")
	}
	status2, raw2 := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, body)
	if status2 != http.StatusOK {
		t.Fatalf("second: expected 200 (dedup); got %d body=%s", status2, raw2)
	}
	var r2 struct {
		RecordID     string `json:"record_id"`
		Deduplicated bool   `json:"deduplicated"`
	}
	_ = json.Unmarshal(raw2, &r2)
	if !r2.Deduplicated {
		t.Fatalf("second request must be deduplicated")
	}
	if r1.RecordID != r2.RecordID {
		t.Fatalf("dedup must return same record_id; got %q vs %q", r1.RecordID, r2.RecordID)
	}
}

// AC-1 + ISC-1..ISC-4: GET form metadata.
func TestAttestForm_HappyPath(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_form_ok")
	status, raw := httpJSON(t, s, http.MethodGet,
		"/v1/controls/"+controlID+"/attest-form", s.ownerBear, nil)
	if status != http.StatusOK {
		t.Fatalf("expected 200; got %d body=%s", status, raw)
	}
	var form struct {
		ControlID            string         `json:"control_id"`
		OwnerRole            string         `json:"owner_role"`
		ImplementationType   string         `json:"implementation_type"`
		ManualEvidenceSchema map[string]any `json:"manual_evidence_schema"`
		CallerCanAttest      bool           `json:"caller_can_attest"`
	}
	if err := json.Unmarshal(raw, &form); err != nil {
		t.Fatalf("decode form: %v body=%s", err, raw)
	}
	if form.OwnerRole != ownerRole {
		t.Fatalf("owner_role: got %q want %q", form.OwnerRole, ownerRole)
	}
	if form.ImplementationType != "manual_attested" {
		t.Fatalf("implementation_type: got %q", form.ImplementationType)
	}
	if !form.CallerCanAttest {
		t.Fatalf("owner must be able to attest")
	}
	if form.ManualEvidenceSchema == nil {
		t.Fatalf("manual_evidence_schema absent")
	}
}

// ISC-3: cross-tenant control id → 404.
func TestAttest_CrossTenant_NotFound(t *testing.T) {
	s := setupHTTP(t)
	// Bundle is owned by tenant A; bearer below is for tenant B.
	controlID := uploadBundle(t, s, "attest_cross_tenant")

	admin := dbtest.NewMigratePool(t)
	tenantB := freshTenant(t, admin)
	ingest := ingest.New(dbtest.NewAppPool(t), s.registry)
	srvB := api.New(api.Config{
		RotationGrace:  time.Hour,
		SchemaRegistry: s.registry,
		IngestService:  ingest,
	})
	srvB.AttachDB(dbtest.NewAppPool(t))
	bearerB := srvB.IssueTestJWT(t, testjwt.OwnerFor(uuid.MustParse(tenantB), []string{ownerRole}))
	h := srvB.HTTPHandlerForTests()
	tsB := httptest.NewServer(h)
	defer tsB.Close()

	req, _ := http.NewRequestWithContext(context.Background(),
		http.MethodGet, tsB.URL+"/v1/controls/"+controlID+"/attest-form", nil)
	req.Header.Set("Authorization", "Bearer "+bearerB)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get cross-tenant: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 404; got %d body=%s", resp.StatusCode, raw)
	}
}

// ISC-27: schema-validation rejects attestation_data missing a required
// per-control field (the control declares `reviewer` required).
func TestAttest_Rejects_MissingRequiredAttestationData(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_missing_req")
	body := map[string]any{
		"statement": "Missing reviewer field.",
		"attestation_data": map[string]any{
			// reviewer omitted on purpose
			"notes": "I forgot the reviewer.",
		},
	}
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, body)
	if status != http.StatusBadRequest {
		t.Fatalf("expected 400; got %d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), "reviewer") {
		t.Fatalf("error must mention reviewer; got %s", raw)
	}
}

// ----- #2111: attestation pass / fail -----

// attestWire is the slice of the submit response the #2111 tests read.
type attestWire struct {
	RecordID  string `json:"record_id"`
	Result    string `json:"result"`
	Evaluated bool   `json:"evaluated"`
}

func attestBody(statement string, extra map[string]any) map[string]any {
	body := map[string]any{
		"statement":        statement,
		"attestation_data": map[string]any{"reviewer": "sample-user@example.com"},
	}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// ledgerResult reads one record's result column, payload.result and
// schema_version.
func ledgerResult(t *testing.T, recordID string) (column string, payloadResult *string, schemaVersion string) {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	if err := admin.QueryRow(context.Background(), `
		SELECT result::text, payload->>'result', schema_version
		FROM evidence_records WHERE id = $1
	`, recordID).Scan(&column, &payloadResult, &schemaVersion); err != nil {
		t.Fatalf("read ledger row: %v", err)
	}
	return column, payloadResult, schemaVersion
}

// latestControlResult reads the control's most recent evaluation result.
func latestControlResult(t *testing.T, controlID string) string {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	var result string
	if err := admin.QueryRow(context.Background(), `
		SELECT result::text FROM control_evaluations
		WHERE control_id = $1
		ORDER BY evaluated_at DESC, created_at DESC
		LIMIT 1
	`, controlID).Scan(&result); err != nil {
		t.Fatalf("read control evaluation: %v", err)
	}
	return result
}

// A 1.2.0 fail without a fail_reason is refused, and nothing is written.
func TestAttest_FailWithoutReason_Refused(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_fail_no_reason")
	for _, extra := range []map[string]any{
		{"result": "fail"},
		{"result": "fail", "fail_reason": "  "},
	} {
		status, raw := httpJSON(t, s, http.MethodPost,
			"/v1/controls/"+controlID+"/attestations", s.ownerBear, attestBody("Review found a gap.", extra))
		if status != http.StatusBadRequest {
			t.Fatalf("%v: expected 400; got %d body=%s", extra, status, raw)
		}
		if !strings.Contains(string(raw), "fail_reason") {
			t.Fatalf("error must mention fail_reason; got %s", raw)
		}
	}
	admin := dbtest.NewMigratePool(t)
	var n int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM evidence_records WHERE control_id = $1`, controlID).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("refused attestation wrote %d ledger rows", n)
	}
}

// The schema refuses the same payload on the ledger side, so a pusher that
// skips the attest handler cannot record a fail without a reason.
func TestAttestSchema_120_FailWithoutReason_Refused(t *testing.T) {
	s := setupHTTP(t)
	bad := []byte(`{"attestor":"u","statement":"s","result":"fail"}`)
	if err := s.registry.ValidatePayload(context.Background(), s.tenant, "manual.attestation.v1", "1.2.0", bad); err == nil {
		t.Fatalf("1.2.0 fail without fail_reason validated")
	}
	ok := []byte(`{"attestor":"u","statement":"s","result":"fail","fail_reason":"r"}`)
	if err := s.registry.ValidatePayload(context.Background(), s.tenant, "manual.attestation.v1", "1.2.0", ok); err != nil {
		t.Fatalf("1.2.0 fail with fail_reason: %v", err)
	}
}

// A 1.1.0 payload (no result) still validates, and the attest handler
// records a body without result as a pass.
func TestAttest_Payload110_AcceptedAsPass(t *testing.T) {
	s := setupHTTP(t)
	v110 := []byte(`{"attestor":"u","statement":"s","attestation_data":{"reviewer":"r"}}`)
	if err := s.registry.ValidatePayload(context.Background(), s.tenant, "manual.attestation.v1", "1.1.0", v110); err != nil {
		t.Fatalf("1.1.0 payload: %v", err)
	}

	controlID := uploadBundle(t, s, "attest_110_pass")
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, attestBody("Review complete.", nil))
	if status != http.StatusCreated {
		t.Fatalf("expected 201; got %d body=%s", status, raw)
	}
	var resp attestWire
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode: %v body=%s", err, raw)
	}
	if resp.Result != "pass" {
		t.Fatalf("response result: got %q want pass", resp.Result)
	}
	column, payloadResult, version := ledgerResult(t, resp.RecordID)
	if column != "pass" || payloadResult == nil || *payloadResult != "pass" {
		t.Fatalf("ledger: result=%q payload.result=%v; want pass", column, payloadResult)
	}
	if version != "1.4.0" {
		t.Fatalf("schema_version: got %q want 1.4.0", version)
	}
}

// Fail then pass then fail: the record carries the submitted result, the
// control is evaluated right after each attestation, and the latest one
// decides.
func TestAttest_LatestAttestationDecidesControlState(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_latest_decides")
	base := time.Now().UTC().Add(-time.Hour)

	post := func(statement string, extra map[string]any) attestWire {
		t.Helper()
		status, raw := httpJSON(t, s, http.MethodPost,
			"/v1/controls/"+controlID+"/attestations", s.ownerBear, attestBody(statement, extra))
		if status != http.StatusCreated {
			t.Fatalf("expected 201; got %d body=%s", status, raw)
		}
		var resp attestWire
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v body=%s", err, raw)
		}
		if !resp.Evaluated {
			t.Fatalf("control was not evaluated after the attestation: %s", raw)
		}
		return resp
	}

	failed := post("Review found two stale accounts.", map[string]any{
		"result":      "fail",
		"fail_reason": "two leavers still had console access",
		"observed_at": base.Format(time.RFC3339Nano),
	})
	if failed.Result != "fail" {
		t.Fatalf("response result: got %q want fail", failed.Result)
	}
	column, payloadResult, _ := ledgerResult(t, failed.RecordID)
	if column != "fail" || payloadResult == nil || *payloadResult != "fail" {
		t.Fatalf("ledger: result=%q payload.result=%v; want fail", column, payloadResult)
	}
	if got := latestControlResult(t, controlID); got != "fail" {
		t.Fatalf("after fail: control result %q, want fail", got)
	}

	post("Stale accounts removed; review clean.", map[string]any{
		"result":      "pass",
		"observed_at": base.Add(30 * time.Minute).Format(time.RFC3339Nano),
	})
	if got := latestControlResult(t, controlID); got != "pass" {
		t.Fatalf("fail then pass: control result %q, want pass", got)
	}

	post("Re-check found a new gap.", map[string]any{
		"result":      "fail",
		"fail_reason": "a contractor account was re-enabled",
		"observed_at": base.Add(45 * time.Minute).Format(time.RFC3339Nano),
	})
	if got := latestControlResult(t, controlID); got != "fail" {
		t.Fatalf("pass then fail: control result %q, want fail", got)
	}
}

// #2509: a retry of the same body, with no idempotency_key and no
// observed_at, returns the first receipt instead of a 409, and does not
// evaluate the control again.
func TestAttest_RetryWithoutKeyOrObservedAt_Dedupes(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_retry_dedupes")
	body := attestBody("Quarterly review complete.", map[string]any{})
	path := "/v1/controls/" + controlID + "/attestations"

	// The server key covers a fixed 5-minute window; two posts straddling
	// its boundary are two attestations by design. Start clear of one.
	const window = 5 * time.Minute
	if left := window - time.Duration(time.Now().UnixNano())%window; left < 5*time.Second {
		time.Sleep(left + time.Second)
	}

	status1, raw1 := httpJSON(t, s, http.MethodPost, path, s.ownerBear, body)
	if status1 != http.StatusCreated {
		t.Fatalf("first: expected 201; got %d body=%s", status1, raw1)
	}
	status2, raw2 := httpJSON(t, s, http.MethodPost, path, s.ownerBear, body)
	if status2 != http.StatusOK {
		t.Fatalf("retry: expected 200 (dedup); got %d body=%s", status2, raw2)
	}
	var r1, r2 struct {
		RecordID     string `json:"record_id"`
		Deduplicated bool   `json:"deduplicated"`
		Evaluated    bool   `json:"evaluated"`
	}
	_ = json.Unmarshal(raw1, &r1)
	_ = json.Unmarshal(raw2, &r2)
	if !r2.Deduplicated || r2.RecordID != r1.RecordID {
		t.Fatalf("retry must return the first receipt: first=%+v retry=%+v", r1, r2)
	}
	if r2.Evaluated {
		t.Fatalf("a replay must not evaluate the control again: %s", raw2)
	}
}

// #2509: attesting the same text again after a different attestation is a
// new attestation (the web form sends a fresh key per submission), so a
// pass, a fail and the same pass again leave the control passing.
func TestAttest_SameTextAgain_IsRecorded(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_same_text_again")
	path := "/v1/controls/" + controlID + "/attestations"
	post := func(statement string, extra map[string]any) attestWire {
		t.Helper()
		extra["idempotency_key"] = "attest-web-" + uuid.NewString()
		status, raw := httpJSON(t, s, http.MethodPost, path, s.ownerBear, attestBody(statement, extra))
		if status != http.StatusCreated {
			t.Fatalf("expected 201; got %d body=%s", status, raw)
		}
		var resp attestWire
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v body=%s", err, raw)
		}
		return resp
	}

	first := post("Review clean.", map[string]any{"result": "pass"})
	post("Found a stale account.", map[string]any{"result": "fail", "fail_reason": "leaver still active"})
	if got := latestControlResult(t, controlID); got != "fail" {
		t.Fatalf("after fail: control result %q, want fail", got)
	}
	again := post("Review clean.", map[string]any{"result": "pass"})
	if again.RecordID == first.RecordID {
		t.Fatalf("the same text again must be a new record, got the first one back")
	}
	if got := latestControlResult(t, controlID); got != "pass" {
		t.Fatalf("same pass again: control result %q, want pass", got)
	}
}

// #2509: observed_at more than five minutes ahead of server time is refused
// with 422 and nothing is written.
func TestAttest_FutureObservedAt_Refused(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_future_refused")
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear,
		attestBody("Dated tomorrow.", map[string]any{
			"observed_at": time.Now().UTC().Add(20 * time.Hour).Format(time.RFC3339Nano),
		}))
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422; got %d body=%s", status, raw)
	}
	admin := dbtest.NewMigratePool(t)
	var n int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM evidence_records WHERE control_id = $1`, controlID).Scan(&n); err != nil {
		t.Fatalf("count records: %v", err)
	}
	if n != 0 {
		t.Fatalf("a refused attestation must write nothing; got %d records", n)
	}
}

// #2523: the attest route through the real authz middleware, per role. A
// user whose only role is control_owner attests a control whose owner_role
// is control_owner (OPA's narrow control_owner attestations rule). A viewer
// is refused by OPA. A control_owner on a control owned by another role
// passes OPA and is refused by the handler's owner_role gate.
func TestAttest2523_RoleMatrix(t *testing.T) {
	s := setupHTTP(t)
	owned := uploadBundle(t, s, "attest_2523_matrix_owned")
	other := uploadBundleOwnedBy(t, s, "attest_2523_matrix_other", "security-engineering")
	post := func(controlID, bearer, stmt string) (int, []byte) {
		return httpJSON(t, s, http.MethodPost, "/v1/controls/"+controlID+"/attestations", bearer, attestBody(stmt, nil))
	}

	if status, raw := post(owned, s.ownerBear, "2523 control_owner, owner_role matches."); status != http.StatusCreated {
		t.Fatalf("control_owner on its control: %d body=%s; want 201", status, raw)
	}
	if status, raw := post(owned, s.viewerBear, "2523 viewer."); status != http.StatusForbidden || !strings.Contains(string(raw), `"forbidden"`) {
		t.Fatalf("viewer: %d body=%s; want 403 forbidden from authz", status, raw)
	}
	status, raw := post(other, s.ownerBear, "2523 control_owner, owner_role differs.")
	if status != http.StatusForbidden || !strings.Contains(string(raw), "security-engineering") {
		t.Fatalf("control_owner on another role's control: %d body=%s; want 403 from the owner_role gate", status, raw)
	}
}

// #2523: the attest gate reads the caller's live user_roles, not the role
// claim in its session. One session, minted while the user held
// control_owner, is held across a revoke and a re-grant; its claim says
// control_owner throughout. With control_owner revoked (the user also holds
// grc_engineer, so the authz middleware lets the write through to the handler)
// the owner_role gate refuses the attest with no re-login. Granted back, it
// is allowed.
func TestAttest2523_RevokedOwnerRole_RefusedWithoutRelogin(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_2523_revoke")
	path := "/v1/controls/" + controlID + "/attestations"
	attest := func(stmt string) (int, []byte) {
		return httpJSON(t, s, http.MethodPost, path, s.ownerBear, attestBody(stmt, nil))
	}

	// A second live role, so OPA still admits the write after control_owner
	// is revoked and the refusal is the handler's owner_role gate.
	grantRole(t, s.admin, s.tenant, s.ownerUser, "grc_engineer")
	if status, raw := attest("2523 live control_owner."); status != http.StatusCreated {
		t.Fatalf("live control_owner: %d body=%s; want 201", status, raw)
	}

	revokeRole(t, s.admin, s.tenant, s.ownerUser, ownerRole)
	status, raw := attest("2523 control_owner revoked.")
	if status != http.StatusForbidden {
		t.Fatalf("control_owner revoked, claim still holds it: %d body=%s; want 403", status, raw)
	}
	if !strings.Contains(string(raw), ownerRole) {
		t.Fatalf("the 403 should come from the owner_role gate, naming %q; got %s", ownerRole, raw)
	}

	grantRole(t, s.admin, s.tenant, s.ownerUser, ownerRole)
	if status, raw := attest("2523 control_owner granted back."); status != http.StatusCreated {
		t.Fatalf("control_owner granted back: %d body=%s; want 201", status, raw)
	}
}

// waitClearOfAttestWindowEdge sleeps past the server key's 5-minute window
// boundary when fewer than 10s of the current window remain, so a test's
// keyless posts all land in one window.
func waitClearOfAttestWindowEdge() {
	const window = 5 * time.Minute
	if left := window - time.Duration(time.Now().UnixNano())%window; left < 10*time.Second {
		time.Sleep(left + time.Second)
	}
}

// #2520: keyless fail, pass, fail inside one window. The second fail has
// the first fail's server key, but the pass overtook that record, so the
// second fail is recorded and evaluated and the control ends failing. A
// plain retry of the second fail still dedupes, onto the second fail.
func TestAttest_KeylessRepeatAfterNewer_IsRecorded(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_keyless_repeat_after_newer")
	path := "/v1/controls/" + controlID + "/attestations"
	failBody := attestBody("Found a stale account.", map[string]any{
		"result": "fail", "fail_reason": "leaver still active",
	})
	passBody := attestBody("Review clean.", map[string]any{"result": "pass"})
	type wire struct {
		RecordID     string `json:"record_id"`
		Deduplicated bool   `json:"deduplicated"`
		Evaluated    bool   `json:"evaluated"`
	}
	post := func(body map[string]any, want int) wire {
		t.Helper()
		status, raw := httpJSON(t, s, http.MethodPost, path, s.ownerBear, body)
		if status != want {
			t.Fatalf("expected %d; got %d body=%s", want, status, raw)
		}
		var resp wire
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v body=%s", err, raw)
		}
		return resp
	}

	waitClearOfAttestWindowEdge()
	fail1 := post(failBody, http.StatusCreated)
	post(passBody, http.StatusCreated)
	if got := latestControlResult(t, controlID); got != "pass" {
		t.Fatalf("fail then pass: control result %q, want pass", got)
	}
	fail2 := post(failBody, http.StatusCreated)
	if fail2.Deduplicated || fail2.RecordID == fail1.RecordID {
		t.Fatalf("a fail overtaken by a pass must not dedupe onto it: first=%+v again=%+v", fail1, fail2)
	}
	if !fail2.Evaluated {
		t.Fatalf("the repeated fail must be evaluated: %+v", fail2)
	}
	if got := latestControlResult(t, controlID); got != "fail" {
		t.Fatalf("fail, pass, fail: control result %q, want fail", got)
	}

	retry := post(failBody, http.StatusOK)
	if !retry.Deduplicated || retry.RecordID != fail2.RecordID {
		t.Fatalf("a retry of the repeated fail must return its receipt: fail2=%+v retry=%+v", fail2, retry)
	}
	if got := latestControlResult(t, controlID); got != "fail" {
		t.Fatalf("after retry: control result %q, want fail", got)
	}
}

// #2520: a client-supplied idempotency_key keeps strict dedupe. Reusing it
// after a newer attestation returns the first receipt, records nothing, and
// leaves the newer attestation standing.
func TestAttest_ClientKeyRepeatAfterNewer_StillDedupes(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_client_key_strict")
	path := "/v1/controls/" + controlID + "/attestations"
	key := "attest-client-" + uuid.NewString()
	failBody := attestBody("Found a stale account.", map[string]any{
		"result": "fail", "fail_reason": "leaver still active", "idempotency_key": key,
	})

	status1, raw1 := httpJSON(t, s, http.MethodPost, path, s.ownerBear, failBody)
	if status1 != http.StatusCreated {
		t.Fatalf("first: expected 201; got %d body=%s", status1, raw1)
	}
	status2, raw2 := httpJSON(t, s, http.MethodPost, path, s.ownerBear,
		attestBody("Review clean.", map[string]any{"result": "pass"}))
	if status2 != http.StatusCreated {
		t.Fatalf("pass: expected 201; got %d body=%s", status2, raw2)
	}
	status3, raw3 := httpJSON(t, s, http.MethodPost, path, s.ownerBear, failBody)
	if status3 != http.StatusOK {
		t.Fatalf("client-key repeat: expected 200 (dedup); got %d body=%s", status3, raw3)
	}
	var r1, r3 struct {
		RecordID     string `json:"record_id"`
		Deduplicated bool   `json:"deduplicated"`
	}
	_ = json.Unmarshal(raw1, &r1)
	_ = json.Unmarshal(raw3, &r3)
	if !r3.Deduplicated || r3.RecordID != r1.RecordID {
		t.Fatalf("client key must dedupe strictly: first=%+v repeat=%+v", r1, r3)
	}
	if got := latestControlResult(t, controlID); got != "pass" {
		t.Fatalf("client-key repeat: control result %q, want pass", got)
	}
}

// A caller's own idempotency_key may not use the reserved prefix.
func TestAttest_ReservedKeyRefused(t *testing.T) {
	s := setupHTTP(t)
	controlID := uploadBundle(t, s, "attest_reserved")
	status, raw := httpJSON(t, s, http.MethodPost,
		"/v1/controls/"+controlID+"/attestations", s.ownerBear, map[string]any{
			"statement":       "Sample attestation.",
			"idempotency_key": "mcp-proposal:" + uuid.NewString(),
			"attestation_data": map[string]any{
				"reviewer": "sample-user@example.com",
			},
		})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s, want 400", status, raw)
	}
}
