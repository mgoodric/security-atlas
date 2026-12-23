package oscal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Manifest is the bundle's manifest.json: it lists every member, records
// the export provenance, and carries the bundle signature. An auditor
// reading the bundle starts here.
type Manifest struct {
	// SchemaVersion identifies the manifest shape. Bumped on any
	// breaking change to this struct.
	SchemaVersion string `json:"schema_version"`
	// AuditPeriodID is the frozen period the bundle was generated from.
	AuditPeriodID string `json:"audit_period_id"`
	// FrozenAt is the period's freeze horizon, RFC-3339. Every member
	// was generated from data at or before this instant (invariant 10).
	FrozenAt string `json:"frozen_at"`
	// OSCALVersion is the OSCAL spec version every member conforms to.
	OSCALVersion string `json:"oscal_version"`
	// GeneratedAt is the wall-clock instant the export ran, RFC-3339.
	GeneratedAt string `json:"generated_at"`
	// RequestedBy is the credential / user id that triggered the export.
	RequestedBy string `json:"requested_by"`
	// FreezeRevision and RevisionHash name the period's freeze revision
	// the bundle was generated from (1 = the original freeze), and its hex
	// hash; both are covered by the signature. AmendedByImport and
	// AmendReason state a revision above 1 and the admin's reason (#1742).
	// Absent in bundles exported before #1742.
	FreezeRevision  int    `json:"freeze_revision,omitempty"`
	RevisionHash    string `json:"revision_hash,omitempty"`
	AmendedByImport bool   `json:"amended_by_import,omitempty"`
	AmendReason     string `json:"amend_reason,omitempty"`
	// Members lists each OSCAL document in the bundle with its content
	// hash.
	Members []ManifestMember `json:"members"`
	// Signature is the detached signature over the bundle digest. It is
	// ALWAYS present in a written manifest — Exporter.Export aborts
	// before WriteBundle if signing failed (AC-5, P0 anti-criterion).
	Signature Signature `json:"signature"`
}

// ManifestMember is one OSCAL document's manifest entry.
type ManifestMember struct {
	Filename  string `json:"filename"`
	ModelType string `json:"model_type"`
	SHA256    string `json:"sha256"`
	SizeBytes int    `json:"size_bytes"`
}

// ManifestFilename is the fixed name of the manifest inside the bundle.
const ManifestFilename = "manifest.json"

// SchemaVersion is the current manifest schema version.
const SchemaVersion = "oscal-export-bundle/v1"

// newMember builds a BundleMember, computing the content hash.
func newMember(filename, modelType string, jsonBytes []byte) BundleMember {
	sum := sha256.Sum256(jsonBytes)
	return BundleMember{
		Filename:  filename,
		ModelType: modelType,
		JSON:      jsonBytes,
		SHA256:    hex.EncodeToString(sum[:]),
	}
}

// assembleBundle builds the in-memory Bundle from the aggregate and the
// serialized members. The Signature is left zero here — Exporter.Export
// fills it immediately after via Signer.SignBundle, and refuses to
// return a Bundle whose signing failed.
func assembleBundle(agg *aggregate, members []BundleMember, requestedBy string) *Bundle {
	return &Bundle{
		AuditPeriodID:  uuidFromPg(agg.period.ID),
		FrozenAt:       agg.frozenAt.UTC().Format(time.RFC3339),
		FreezeRevision: agg.freezeRevision,
		RevisionHash:   hex.EncodeToString(agg.revisionHash),
		AmendReason:    agg.amendReason,
		OSCALVersion:   OSCALVersion,
		GeneratedAt:    time.Now().UTC().Format(time.RFC3339),
		RequestedBy:    requestedBy,
		Members:        members,
	}
}

// Manifest renders the bundle's manifest.json content.
func (b *Bundle) Manifest() Manifest {
	members := make([]ManifestMember, 0, len(b.Members))
	for _, m := range b.Members {
		members = append(members, ManifestMember{
			Filename:  m.Filename,
			ModelType: m.ModelType,
			SHA256:    m.SHA256,
			SizeBytes: len(m.JSON),
		})
	}
	return Manifest{
		SchemaVersion:   SchemaVersion,
		AuditPeriodID:   b.AuditPeriodID.String(),
		FrozenAt:        b.FrozenAt,
		FreezeRevision:  b.FreezeRevision,
		RevisionHash:    b.RevisionHash,
		AmendedByImport: b.FreezeRevision > 1,
		AmendReason:     b.AmendReason,
		OSCALVersion:    b.OSCALVersion,
		GeneratedAt:     b.GeneratedAt,
		RequestedBy:     b.RequestedBy,
		Members:         members,
		Signature:       b.Signature,
	}
}

// WriteBundle persists the bundle to dir: one file per OSCAL member plus
// manifest.json. dir is created if absent. Returns the manifest path.
//
// WriteBundle refuses to write a bundle whose Signature is zero — a
// belt-and-braces enforcement of the P0 anti-criterion at the
// persistence layer (Exporter.Export already aborts before reaching
// here on a signing failure).
func (b *Bundle) WriteBundle(dir string) (string, error) {
	if b.Signature.Algorithm == "" || b.Signature.Signature == "" {
		return "", fmt.Errorf("%w: refusing to write an unsigned bundle", ErrSigningFailed)
	}
	if len(b.Members) == 0 {
		return "", fmt.Errorf("oscal: refusing to write an empty bundle")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("oscal: create bundle dir: %w", err)
	}
	for _, m := range b.Members {
		path := filepath.Join(dir, m.Filename)
		if err := os.WriteFile(path, m.JSON, 0o640); err != nil {
			return "", fmt.Errorf("oscal: write %s: %w", m.Filename, err)
		}
	}
	manifestBytes, err := json.MarshalIndent(b.Manifest(), "", "  ")
	if err != nil {
		return "", fmt.Errorf("oscal: marshal manifest: %w", err)
	}
	manifestPath := filepath.Join(dir, ManifestFilename)
	if err := os.WriteFile(manifestPath, manifestBytes, 0o640); err != nil {
		return "", fmt.Errorf("oscal: write manifest: %w", err)
	}
	return manifestPath, nil
}

// downloadedBundle is the single-file form of a bundle: the JSON the
// oscal-export:download route returns, with each member inline.
type downloadedBundle struct {
	Manifest
	Members []struct {
		Filename  string          `json:"filename"`
		ModelType string          `json:"model_type"`
		SHA256    string          `json:"sha256"` // recomputed from OSCAL
		OSCAL     json.RawMessage `json:"oscal"`
	} `json:"members"`
}

// readDownloadedBundle loads a saved download. Each member stays a
// json.RawMessage so its bytes are hashed exactly as they were signed.
func readDownloadedBundle(path string) (*Bundle, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied local path
	if err != nil {
		return nil, fmt.Errorf("oscal: read bundle file: %w", err)
	}
	var d downloadedBundle
	if err := unmarshalStrict(raw, &d); err != nil {
		return nil, fmt.Errorf("oscal: parse bundle file: %w", err)
	}
	members := make([]BundleMember, 0, len(d.Members))
	for _, m := range d.Members {
		members = append(members, newMember(m.Filename, m.ModelType, m.OSCAL))
	}
	b, err := bundleFromManifest(d.Manifest, members)
	if err != nil {
		return nil, err
	}
	b.fromDownload = true
	return b, nil
}

// memberFilenames are the documents every export holds.
var memberFilenames = []string{"ssp.json", "assessment-plan.json", "assessment-results.json", "poam.json"}

// checkMemberFilenames requires each export document exactly once. The
// digest joins "filename:hash" lines, so a free-form filename holding a
// newline could stand in for a dropped member.
func checkMemberFilenames(members []BundleMember) error {
	seen := map[string]bool{}
	for _, m := range members {
		if !slices.Contains(memberFilenames, m.Filename) || seen[m.Filename] {
			return fmt.Errorf("oscal: unexpected or repeated member %q", m.Filename)
		}
		seen[m.Filename] = true
	}
	if len(seen) != len(memberFilenames) {
		return fmt.Errorf("oscal: bundle holds %d of the %d documents %s",
			len(seen), len(memberFilenames), strings.Join(memberFilenames, ", "))
	}
	return nil
}

// bundleFromManifest joins a parsed manifest with members read from
// either on-disk form.
func bundleFromManifest(man Manifest, members []BundleMember) (*Bundle, error) {
	if err := checkMemberFilenames(members); err != nil {
		return nil, err
	}
	periodID, err := uuid.Parse(man.AuditPeriodID)
	if err != nil {
		return nil, fmt.Errorf("oscal: manifest audit_period_id is not a UUID: %w", err)
	}
	return &Bundle{
		AuditPeriodID:  periodID,
		FrozenAt:       man.FrozenAt,
		FreezeRevision: man.FreezeRevision,
		RevisionHash:   man.RevisionHash,
		AmendReason:    man.AmendReason,
		OSCALVersion:   man.OSCALVersion,
		GeneratedAt:    man.GeneratedAt,
		RequestedBy:    man.RequestedBy,
		Members:        members,
		Signature:      man.Signature,
	}, nil
}

// ReadBundle loads a written bundle back from dir: it parses manifest.json
// and re-reads every member file so the verifier can recompute the digest
// from the actual on-disk bytes. It is the inverse of WriteBundle and the
// loader the CLI `verify` command uses.
//
// ReadBundle does NOT itself verify — it only reconstructs the in-memory
// Bundle (including its recorded Signature, with whatever Mode the
// manifest carries, or none for a pre-413 manifest). The caller then runs
// VerifyBundle / VerifyBundleWithCosign.
//
// dir may also name the single .json file saved from the
// oscal-export:download route.
func ReadBundle(dir string) (*Bundle, error) {
	if info, err := os.Stat(dir); err == nil && info.Mode().IsRegular() {
		return readDownloadedBundle(dir)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(dir, ManifestFilename)) //nolint:gosec // dir is an operator-supplied local path
	if err != nil {
		return nil, fmt.Errorf("oscal: read manifest: %w", err)
	}
	var man Manifest
	if err := unmarshalStrict(manifestBytes, &man); err != nil {
		return nil, fmt.Errorf("oscal: parse manifest: %w", err)
	}
	members := make([]BundleMember, 0, len(man.Members))
	for _, mm := range man.Members {
		if mm.Filename == ManifestFilename || mm.Filename == "" {
			return nil, fmt.Errorf("oscal: invalid member filename %q in manifest", mm.Filename)
		}
		// Guard against path traversal in a hostile manifest: the member
		// filename must be a bare basename, not an absolute or parent path.
		if filepath.Base(mm.Filename) != mm.Filename {
			return nil, fmt.Errorf("oscal: member filename %q must be a bare name (no path separators)", mm.Filename)
		}
		jsonBytes, err := os.ReadFile(filepath.Join(dir, mm.Filename)) //nolint:gosec // basename validated above
		if err != nil {
			return nil, fmt.Errorf("oscal: read member %s: %w", mm.Filename, err)
		}
		// Re-derive the member hash from the actual bytes (newMember), so a
		// member-file tamper changes the digest and verification fails.
		members = append(members, newMember(mm.Filename, mm.ModelType, jsonBytes))
	}
	return bundleFromManifest(man, members)
}
