package controlimport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mgoodric/security-atlas/internal/tenancy"
)

var (
	ErrFrameworkRequired = errors.New("controlimport: framework is required")
	ErrUnknownFramework  = errors.New("controlimport: framework has no current version")
	ErrBatchNotFound     = errors.New("controlimport: import batch not found")
	// ErrSuggestionsNoLongerPending is a run whose batch left pending before
	// the run saved, because the sweeper failed it. Failed is final: the run
	// is dropped and writes nothing (#2038).
	ErrSuggestionsNoLongerPending = errors.New("controlimport: batch suggestions are no longer pending")
)

// BatchStatusStaged is a batch whose rows are staged and awaiting review.
const BatchStatusStaged = "staged"

// RowStatusPending is a staged row awaiting review.
const RowStatusPending = "pending"

// FrameworkRef is the framework version that tested-under codes resolve in.
type FrameworkRef struct {
	Slug      string `json:"slug"`
	VersionID string `json:"version_id"`
	Version   string `json:"version"`
}

// Requirement is one resolved tested-under criterion.
type Requirement struct {
	Code          string `json:"code"`
	RequirementID string `json:"requirement_id"`
}

// BatchControl is a staged row as persisted in an import batch.
type BatchControl struct {
	ID                 string        `json:"id"`
	RowNumber          int           `json:"row_number"`
	ExternalID         string        `json:"external_id"`
	Title              string        `json:"title"`
	Description        string        `json:"description"`
	TestedUnder        []Requirement `json:"tested_under"`
	ImplementationType string        `json:"implementation_type,omitempty"`
	Applicability      string        `json:"applicability,omitempty"`
	Status             string        `json:"status"`
	// Candidates are the row's ranked SCF anchor suggestions (#1780).
	Candidates []Candidate `json:"candidates"`
	// NoCandidateReaches flags a row with tested criteria that no
	// candidate reaches: it may need a tenant overlay edge or an anchor_fit
	// note.
	NoCandidateReaches bool `json:"no_candidate_reaches"`
	// LLMRerank is off when no LLM was asked, applied when it reordered
	// and explained the candidates, and unavailable when it was asked and
	// failed: the candidates are then the deterministic list, without
	// rationales (#1781).
	LLMRerank string `json:"llm_rerank"`
	// LLMProvider names where an applied rerank was generated
	// (ai_generations.model_provider, e.g. "anthropic" or "ollama-local"),
	// so a reviewer sees which provider the row's text was routed to. It is
	// empty unless LLMRerank is applied (#2079).
	LLMProvider string `json:"llm_provider,omitempty"`
	// The row's decision (#1782): who decided; for an approved row the
	// control it created and the SCF code it bound, for a duplicate the
	// existing control, and for a rejected row the reason.
	DecidedBy     string `json:"decided_by,omitempty"`
	ControlID     string `json:"control_id,omitempty"`
	ApprovedSCFID string `json:"approved_scf_id,omitempty"`
	// NotMapped is a row approved as not mapped yet (#3214): a control with
	// no SCF code.
	NotMapped       bool   `json:"not_mapped,omitempty"`
	RejectionReason string `json:"rejection_reason,omitempty"`
}

// Batch is one upload: its counts, staged rows and rejected rows. Every
// non-blank data row of the file is in exactly one of Staged or Rejected, so
// TotalRows == StagedCount + RejectedCount.
type Batch struct {
	ID              string       `json:"id"`
	Framework       FrameworkRef `json:"framework"`
	SourceFilename  string       `json:"source_filename"`
	SourceFormat    string       `json:"source_format"`
	UploadedBy      string       `json:"uploaded_by"`
	Status          string       `json:"status"`
	TotalRows       int          `json:"total_rows"`
	StagedCount     int          `json:"staged_count"`
	RejectedCount   int          `json:"rejected_count"`
	UnmappedColumns []string     `json:"unmapped_columns"`
	// SCFRelease is the SCF catalog version the candidates are drawn from;
	// nil when no current SCF release existed at staging time.
	SCFRelease        *SCFRelease    `json:"scf_release"`
	SuggestionsStatus string         `json:"suggestions_status"`
	CreatedAt         time.Time      `json:"created_at"`
	Staged            []BatchControl `json:"staged"`
	Rejected          []RejectedRow  `json:"rejected"`
}

// BatchStore persists import batches. Implementations apply the caller's
// tenant context to every batch read and write (RLS); framework and
// requirement reads are global catalog reads.
type BatchStore interface {
	// ResolveFramework returns the current version of the framework slug.
	ResolveFramework(ctx context.Context, slug string) (FrameworkRef, bool, error)
	// ResolveRequirements maps each code it finds in the framework version to
	// its requirement, keyed by the lower-cased code.
	ResolveRequirements(ctx context.Context, versionID string, codes []string) (map[string]Requirement, error)
	// CreateBatch persists the batch with its staged and rejected rows and
	// returns it with server-assigned IDs and timestamps.
	CreateBatch(ctx context.Context, b Batch) (Batch, error)
	// GetBatch reads one batch of the caller's tenant, or ErrBatchNotFound.
	GetBatch(ctx context.Context, id string) (Batch, error)
	// ResolveSCFRelease returns the current SCF catalog release.
	ResolveSCFRelease(ctx context.Context) (SCFRelease, bool, error)
	// CrosswalkAnchors returns every mapping from the given requirements to
	// an anchor of the SCF release.
	CrosswalkAnchors(ctx context.Context, scfVersionID string, requirementIDs []string) ([]CrosswalkEdge, error)
	// KeywordAnchors retrieves anchors of one SCF release matching any
	// keyword (the question-mapping catalog retrieval).
	KeywordAnchors(ctx context.Context, scfVersionID string, keywords []string) ([]AnchorCandidate, error)
	// SaveSuggestions stores each row's candidates and flag, and sets the
	// batch's suggestions status.
	SaveSuggestions(ctx context.Context, batchID string, rows []RowSuggestions, status string) error
	// ListRows reads a batch's staged rows with their candidates, filtered.
	ListRows(ctx context.Context, batchID string, f RowFilter) ([]BatchControl, error)
}

// RowList is a batch's filtered staged rows with their candidates, the body
// of GET /v1/controls/imports/{id}/rows.
type RowList struct {
	BatchID           string         `json:"batch_id"`
	SCFRelease        *SCFRelease    `json:"scf_release"`
	SuggestionsStatus string         `json:"suggestions_status"`
	Rows              []BatchControl `json:"rows"`
}

// RowFilter narrows ListRows. Empty Status matches every status;
// NoCandidateReaches keeps only flagged rows.
type RowFilter struct {
	Status             string
	NoCandidateReaches bool
}

// RowStatuses are the staged-row statuses a RowFilter may name.
var RowStatuses = []string{"pending", "approved", "rejected", "duplicate"}

// ErrInvalidRowStatus is a RowFilter status outside RowStatuses.
var ErrInvalidRowStatus = errors.New("controlimport: unknown row status")

// AsyncSuggestThreshold is the staged-row count above which candidates are
// computed in the background after the upload returns.
const AsyncSuggestThreshold = 200

// StageInput is one upload to stage.
type StageInput struct {
	Filename      string
	Raw           []byte
	FrameworkSlug string
	ColumnMap     map[string]string
	// Ignore lists headers kept unmapped whatever their alias (#2836).
	Ignore     []string
	UploadedBy string
}

// Stager turns an uploaded control sheet into a persisted import batch.
type Stager struct {
	store          BatchStore
	asyncThreshold int
	// reranker, when set, reranks candidates for organisations whose
	// cloud-LLM opt-in allows it (#1781).
	reranker *Reranker
	// background receives the error of each background suggestion run;
	// nil discards it after logging. Tests set it to observe completion.
	background func(batchID string, err error)
	// runs caps concurrent suggestion runs, inline and background alike
	// (#2038), and shares the slots fairly between tenants (#2329). A run
	// takes a slot for its whole computation, LLM rerank included, so
	// anything bounding import LLM calls shares this cap.
	runs *runSlots
	// inlineSlotWait bounds how long an inline run waits for a slot before
	// it is deferred to the background (#2329).
	inlineSlotWait time.Duration
	// backgroundSlotWait bounds how long a background run waits for a slot
	// (#2569). Its context never ends, so without it the queued runs are
	// bounded only by upload rate.
	backgroundSlotWait time.Duration
}

// MaxConcurrentSuggestionRuns is the default cap on suggestion runs in
// flight in one process.
const MaxConcurrentSuggestionRuns = 4

// InlineSlotWait is how long an inline suggestion run waits for a slot.
// When none frees in time the run moves to the background and the batch is
// returned pending, so a busy process delays a batch but never fails it.
const InlineSlotWait = 2 * time.Second

func NewStager(store BatchStore) *Stager {
	return &Stager{
		store:          store,
		asyncThreshold: AsyncSuggestThreshold,
		runs:           newRunSlots(MaxConcurrentSuggestionRuns),
		inlineSlotWait: InlineSlotWait,
		// The sweeper fails a batch pending this long anyway, so a run
		// still waiting then gives up and fails it itself.
		backgroundSlotWait: DefaultStaleSuggestionsAfter,
	}
}

// WithRunLimit replaces the cap on concurrent suggestion runs. Call it
// before the stager is used.
func (s *Stager) WithRunLimit(n int) *Stager {
	s.runs = newRunSlots(n)
	return s
}

// Stage parses the upload, resolves each row's tested-under codes against the
// framework's current version, and persists the batch. A row with an unknown
// code becomes a rejected row; nothing is dropped.
func (s *Stager) Stage(ctx context.Context, in StageInput) (Batch, error) {
	tenant, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return Batch{}, err
	}
	slug := strings.TrimSpace(in.FrameworkSlug)
	if slug == "" {
		return Batch{}, ErrFrameworkRequired
	}
	if len(in.Raw) > MaxUploadBytes {
		return Batch{}, ErrUploadTooLarge
	}
	parsed, err := Parse(in.Filename, in.Raw, ParseOptions{ColumnMap: in.ColumnMap, Ignore: in.Ignore})
	if err != nil {
		return Batch{}, err
	}
	fw, ok, err := s.store.ResolveFramework(ctx, slug)
	if err != nil {
		return Batch{}, fmt.Errorf("controlimport: resolve framework: %w", err)
	}
	if !ok {
		return Batch{}, fmt.Errorf("%w: %q", ErrUnknownFramework, slug)
	}
	release, haveRelease, err := s.store.ResolveSCFRelease(ctx)
	if err != nil {
		return Batch{}, fmt.Errorf("controlimport: resolve SCF release: %w", err)
	}
	resolved, err := s.store.ResolveRequirements(ctx, fw.VersionID, allCodes(parsed.Controls))
	if err != nil {
		return Batch{}, fmt.Errorf("controlimport: resolve tested-under codes: %w", err)
	}

	b := Batch{
		Framework:       fw,
		SourceFilename:  in.Filename,
		SourceFormat:    FormatOf(in.Filename),
		UploadedBy:      in.UploadedBy,
		Status:          BatchStatusStaged,
		UnmappedColumns: parsed.UnmappedColumns,
		Staged:          make([]BatchControl, 0, len(parsed.Controls)),
		Rejected:        append(make([]RejectedRow, 0, len(parsed.Rejected)), parsed.Rejected...),
	}
	for _, c := range parsed.Controls {
		reqs, unknown := resolveCodes(c.TestedUnder, resolved)
		if len(unknown) > 0 {
			b.Rejected = append(b.Rejected, RejectedRow{
				RowNumber: c.RowNumber, ExternalID: c.ExternalID,
				Reason: RejectUnknownTestedUnder,
				Detail: fmt.Sprintf("%s %s not in %s %s", strings.Join(unknown, ", "), codeNoun(len(unknown)), fw.Slug, fw.Version),
			})
			continue
		}
		b.Staged = append(b.Staged, BatchControl{
			RowNumber:          c.RowNumber,
			ExternalID:         c.ExternalID,
			Title:              c.Title,
			Description:        c.Description,
			TestedUnder:        reqs,
			ImplementationType: c.ImplementationType,
			Applicability:      c.Applicability,
			Status:             RowStatusPending,
		})
	}
	sort.SliceStable(b.Rejected, func(i, j int) bool { return b.Rejected[i].RowNumber < b.Rejected[j].RowNumber })
	b.StagedCount = len(b.Staged)
	b.RejectedCount = len(b.Rejected)
	b.TotalRows = b.StagedCount + b.RejectedCount
	switch {
	case !haveRelease:
		b.SuggestionsStatus = SuggestionsUnavailable
	case b.StagedCount == 0:
		b.SCFRelease = &release
		b.SuggestionsStatus = SuggestionsReady
	default:
		b.SCFRelease = &release
		b.SuggestionsStatus = SuggestionsPending
	}
	created, err := s.store.CreateBatch(ctx, b)
	if err != nil || created.SuggestionsStatus != SuggestionsPending {
		return created, err
	}
	rerank := s.reranker.allowed(ctx)
	if created.StagedCount > s.asyncThreshold || rerank && created.StagedCount > rerankAsyncThreshold {
		go s.suggestInBackground(context.WithoutCancel(ctx), created, rerankBudget(rerank, rerankBackgroundBudget))
		return created, nil
	}
	// The inline run waits a short while for a slot. When the process is
	// busy (another tenant's reranks, or this tenant's own backlog) it is
	// deferred to the background rather than failed (#2329).
	releaseSlot, ok := s.runs.acquire(ctx, tenant, s.inlineSlotWait)
	if !ok {
		slog.InfoContext(ctx, "controlimport: no suggestion slot free; suggesting in background", "batch_id", created.ID)
		go s.suggestInBackground(context.WithoutCancel(ctx), created, rerankBudget(rerank, rerankBackgroundBudget))
		return created, nil
	}
	rows, err := func() ([]RowSuggestions, error) {
		// Deferred so a panic in the run, which the HTTP server recovers,
		// still frees the slot (#2569).
		defer releaseSlot()
		return s.suggestHeld(ctx, created, rerankBudget(rerank, rerankInlineBudget))
	}()
	if err != nil {
		// The batch and its rows are committed; only the candidates failed.
		slog.ErrorContext(ctx, "controlimport: suggest candidates", "batch_id", created.ID, "error", err)
		created.SuggestionsStatus = SuggestionsFailed
		return created, nil
	}
	created.SuggestionsStatus = SuggestionsReady
	applySuggestions(created.Staged, rows)
	return created, nil
}

// rerankBudget is the wall-clock budget of a run's rerank, zero when the
// batch is not reranked.
func rerankBudget(rerank bool, budget time.Duration) time.Duration {
	if !rerank {
		return 0
	}
	return budget
}

func (s *Stager) suggestInBackground(ctx context.Context, b Batch, budget time.Duration) {
	_, err := s.suggest(ctx, b, budget)
	switch {
	case errors.Is(err, ErrSuggestionsNoLongerPending):
		slog.InfoContext(ctx, "controlimport: background suggestions dropped; batch no longer pending", "batch_id", b.ID)
	case err != nil:
		slog.ErrorContext(ctx, "controlimport: suggest candidates in background", "batch_id", b.ID, "error", err)
	}
	if s.background != nil {
		s.background(b.ID, err)
	}
}

func applySuggestions(staged []BatchControl, rows []RowSuggestions) {
	byRow := make(map[string]RowSuggestions, len(rows))
	for _, r := range rows {
		byRow[r.RowID] = r
	}
	for i := range staged {
		r := byRow[staged[i].ID]
		staged[i].Candidates = nonNilCandidates(r.Candidates)
		staged[i].NoCandidateReaches = r.NoCandidateReaches
		staged[i].LLMRerank = r.LLMRerank
		staged[i].LLMProvider = r.LLMProvider
	}
}

// ListRows reads a batch's staged rows with their candidates, filtered by
// status and by the no-candidate-reaches flag.
func (s *Stager) ListRows(ctx context.Context, batchID string, f RowFilter) (Batch, []BatchControl, error) {
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		return Batch{}, nil, err
	}
	if f.Status != "" && !slices.Contains(RowStatuses, f.Status) {
		return Batch{}, nil, fmt.Errorf("%w %q (want one of %s)", ErrInvalidRowStatus, f.Status, strings.Join(RowStatuses, ", "))
	}
	b, err := s.store.GetBatch(ctx, batchID)
	if err != nil {
		return Batch{}, nil, err
	}
	rows, err := s.store.ListRows(ctx, batchID, f)
	if err != nil {
		return Batch{}, nil, err
	}
	return b, nonNilControls(rows), nil
}

// Get reads one batch of the caller's tenant.
func (s *Stager) Get(ctx context.Context, id string) (Batch, error) {
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		return Batch{}, err
	}
	return s.store.GetBatch(ctx, id)
}

func allCodes(controls []StagedControl) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range controls {
		for _, code := range c.TestedUnder {
			if !seen[code] {
				seen[code] = true
				out = append(out, code)
			}
		}
	}
	return out
}

func resolveCodes(codes []string, resolved map[string]Requirement) ([]Requirement, []string) {
	reqs := make([]Requirement, 0, len(codes))
	var unknown []string
	for _, code := range codes {
		r, ok := resolved[strings.ToLower(code)]
		if !ok {
			unknown = append(unknown, code)
			continue
		}
		reqs = append(reqs, r)
	}
	return reqs, unknown
}

func codeNoun(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
