package oscal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// signedFourMember is a signed bundle shaped like an export: the four
// documents and a freeze revision.
func signedFourMember(t *testing.T) *Bundle {
	t.Helper()
	b := testBundle(t)
	b.Members = fourDocuments()
	b.FreezeRevision, b.RevisionHash = 1, "abcd"
	signer, err := NewEphemeralSigner()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	if b.Signature, err = signer.SignBundle(b); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return b
}

// fourDocuments returns an export's members in the order indexed below:
// ssp, assessment plan, assessment results, poam.
func fourDocuments() []BundleMember {
	return []BundleMember{
		newMember("ssp.json", "system-security-plan", []byte(`{"ssp":1}`)),
		newMember("assessment-plan.json", "assessment-plan", []byte(`{"ap":1}`)),
		newMember("assessment-results.json", "assessment-results", []byte(`{"ar":1}`)),
		newMember("poam.json", "plan-of-action-and-milestones", []byte(`{"poam":1}`)),
	}
}

// downloadJSON renders b as the oscal-export:download envelope.
func downloadJSON(t *testing.T, b *Bundle) string {
	t.Helper()
	sig, err := json.Marshal(b.Signature)
	if err != nil {
		t.Fatalf("marshal signature: %v", err)
	}
	members := make([]string, 0, len(b.Members))
	for _, m := range b.Members {
		name, _ := json.Marshal(m.Filename)
		members = append(members, fmt.Sprintf(`{"filename":%s,"model_type":%q,"sha256":%q,"oscal":%s}`,
			name, m.ModelType, m.SHA256, m.JSON))
	}
	rev := ""
	if b.FreezeRevision > 0 {
		rev = fmt.Sprintf(`"freeze_revision":%d,"revision_hash":%q,`, b.FreezeRevision, b.RevisionHash)
	}
	return fmt.Sprintf(`{"audit_period_id":%q,%s"signature":%s,"members":[%s]}`,
		b.AuditPeriodID, rev, sig, strings.Join(members, ","))
}

func verifyDownload(t *testing.T, body string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	b, err := ReadBundle(path)
	if err != nil {
		return err
	}
	return VerifyBundle(b)
}

func verifyDirectory(t *testing.T, b *Bundle) error {
	t.Helper()
	dir := t.TempDir()
	if _, err := b.WriteBundle(dir); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	got, err := ReadBundle(dir)
	if err != nil {
		return err
	}
	return VerifyBundle(got)
}

// Other JSON tools take keys literally, so a file they read differently
// from the verifier must not verify.
func TestReadBundle_RefusesAmbiguousKeys(t *testing.T) {
	t.Parallel()
	b := signedFourMember(t)
	good := downloadJSON(t, b)
	if err := verifyDownload(t, good); err != nil {
		t.Fatalf("the unaltered download must verify: %v", err)
	}
	first := string(b.Members[0].JSON)
	for name, c := range map[string][2]string{
		"altered oscal shadowed by OSCAL": {`"oscal":` + first, `"oscal":{"altered":true},"OSCAL":` + first},
		"duplicate oscal":                 {`"oscal":` + first, `"oscal":{"altered":true},"oscal":` + first},
		"members shadowed by Members":     {`"members":[`, `"members":[],"Members":[`},
		"signature shadowed by Signature": {`"signature":{`, `"signature":{},"Signature":{`},
		"wrong-case key in signature":     {`"digest":`, `"Digest":`},
		"duplicate key in signature":      {`"digest":`, `"digest":"00","digest":`},
		"unknown top-level key":           {`"members":[`, `"note":"x","members":[`},
		"unknown member key":              {`"model_type":`, `"note":"x","model_type":`},
	} {
		altered := strings.Replace(good, c[0], c[1], 1)
		if altered == good {
			t.Fatalf("%s: alteration did not apply", name)
		}
		if err := verifyDownload(t, altered); err == nil {
			t.Errorf("%s: verified", name)
		}
	}
}

func TestReadBundle_RefusesAmbiguousManifestKeys(t *testing.T) {
	t.Parallel()
	b := signedFourMember(t)
	dir := t.TempDir()
	path, err := b.WriteBundle(dir)
	if err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	man, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	altered := strings.Replace(string(man), `"members": [`, `"members": [],
  "Members": [`, 1)
	if altered == string(man) {
		t.Fatal("alteration did not apply")
	}
	if err := os.WriteFile(path, []byte(altered), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if _, err := ReadBundle(dir); err == nil {
		t.Error("a manifest with members and Members was accepted")
	}
}

// The digest joins "filename:hash" lines, so a filename holding a newline
// reproduces the lines of a dropped member without changing the digest.
func TestReadBundle_RefusesFilenameStandingInForMissingMember(t *testing.T) {
	t.Parallel()
	b := signedFourMember(t)
	ap, ar, poam, ssp := b.Members[1], b.Members[2], b.Members[3], b.Members[0]
	poam.Filename = fmt.Sprintf("%s:%s\nfreeze_revision:1:abcd\n%s", ar.Filename, ar.SHA256, poam.Filename)
	forged := *b
	forged.FreezeRevision, forged.RevisionHash = 0, ""
	forged.Members = []BundleMember{ssp, ap, poam}
	if err := VerifyBundle(&forged); err != nil {
		t.Fatalf("precondition: the forged bundle keeps the signed digest: %v", err)
	}
	if err := verifyDownload(t, downloadJSON(t, &forged)); err == nil {
		t.Error("download with a member missing verified")
	}
	if err := verifyDirectory(t, &forged); err == nil {
		t.Error("directory with a member missing verified")
	}
}

func TestReadBundle_WantsTheFourDocumentsOnceEach(t *testing.T) {
	t.Parallel()
	m := fourDocuments()
	for name, members := range map[string][]BundleMember{
		"one missing": {m[0], m[1], m[2]},
		"one twice":   {m[0], m[1], m[2], m[3], m[3]},
		"one renamed": {m[0], m[1], m[2], newMember("other.json", "x", []byte(`{}`))},
	} {
		b := signedFourMember(t)
		b.Members = members
		// The reader itself must refuse: the stale signature would fail
		// verification whatever the reader did.
		path := filepath.Join(t.TempDir(), "bundle.json")
		if err := os.WriteFile(path, []byte(downloadJSON(t, b)), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := ReadBundle(path); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// A bundle with no freeze revision, signed by the current digest, still
// verifies; only a failing one is told it may be from an older release.
func TestVerifyBundle_NoFreezeRevisionSuggestsReExport(t *testing.T) {
	t.Parallel()
	b := signedFourMember(t)
	b.FreezeRevision, b.RevisionHash = 0, ""
	signer, err := NewEphemeralSigner()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	if b.Signature, err = signer.SignBundle(b); err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := verifyDownload(t, downloadJSON(t, b)); err != nil {
		t.Fatalf("a signed bundle without a freeze revision must verify: %v", err)
	}
	b.Members[0] = newMember("ssp.json", "system-security-plan", []byte(`{"ssp":2}`))
	err = verifyDownload(t, downloadJSON(t, b))
	if err == nil || !strings.Contains(err.Error(), "older release") || !strings.Contains(err.Error(), "do not rely on this file") {
		t.Errorf("error = %v, want the older-release hint", err)
	}
	// A directory bundle never came from the download route.
	err = verifyDirectory(t, b)
	if err == nil || strings.Contains(err.Error(), "older release") {
		t.Errorf("directory error = %v, want a plain digest mismatch", err)
	}
}
