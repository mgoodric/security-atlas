package oscalexport

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/oscal"
)

// signedBundle builds a really-signed bundle whose SSP carries the
// characters encoding/json escapes by default, plus a freeze revision
// (part of the signed digest since #1742).
func signedBundle(t *testing.T) *oscal.Bundle {
	t.Helper()
	member := func(name, model, body string) oscal.BundleMember {
		sum := sha256.Sum256([]byte(body))
		return oscal.BundleMember{Filename: name, ModelType: model, JSON: []byte(body), SHA256: hex.EncodeToString(sum[:])}
	}
	b := &oscal.Bundle{
		AuditPeriodID:  uuid.MustParse(fixedPeriodID),
		FrozenAt:       "2026-01-01T00:00:00Z",
		FreezeRevision: 2,
		RevisionHash:   "abcd",
		AmendReason:    "historical import",
		OSCALVersion:   oscal.OSCALVersion,
		Members: []oscal.BundleMember{
			member("ssp.json", "system-security-plan", `{"title":"Access <Control> & Audit \u0026"}`),
			member("assessment-plan.json", "assessment-plan", `{}`),
			member("assessment-results.json", "assessment-results", `{}`),
			member("poam.json", "plan-of-action-and-milestones", `{}`),
		},
	}
	signer, err := oscal.NewEphemeralSigner()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	if b.Signature, err = signer.SignBundle(b); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return b
}

// TestDownload_SavedFileVerifies pins that the file an operator saves from
// the download verb verifies as it is, and stops verifying once edited.
func TestDownload_SavedFileVerifies(t *testing.T) {
	rec := httptest.NewRecorder()
	newDownloadRouter(&fakeExporter{bundle: signedBundle(t)}).ServeHTTP(rec, newDownloadRequest(""))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	verify := func(body string) error {
		path := filepath.Join(t.TempDir(), "bundle.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		b, err := oscal.ReadBundle(path)
		if err != nil {
			t.Fatalf("ReadBundle: %v", err)
		}
		return oscal.VerifyBundle(b)
	}

	saved := rec.Body.String()
	if err := verify(saved); err != nil {
		t.Fatalf("saved download does not verify: %v", err)
	}
	if err := verify(strings.Replace(saved, "Audit", "Edited", 1)); err == nil {
		t.Fatal("an edited member must fail verification")
	}
	if err := verify(strings.Replace(saved, `"freeze_revision":2`, `"freeze_revision":3`, 1)); err == nil {
		t.Fatal("a relabelled freeze revision must fail verification")
	}
}
