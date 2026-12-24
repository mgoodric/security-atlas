// review.go — #3229: what the person deciding a proposal reads.
//
// The page shows the stored effect, not a description of the applier: the
// applier runs on the records as they are, in a transaction that is rolled
// back, and the rows it wrote are compared with the rows before. So a rule
// added to an applier, a database default or a trigger is on the page
// without being written here a second time. Confirm runs it again, in the
// transaction it commits, and refuses if the result differs from the one
// shown (Review.Version).
//
// All of it is data: strings from a model are only ever shown as text, with
// their invisible characters written out.

package writeproposals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/routed"
)

// Change is one field a proposal would store. Current is nil when the
// proposal creates a record rather than changing one.
type Change struct {
	Field    string  `json:"field"`
	Current  *string `json:"current,omitempty"`
	Proposed string  `json:"proposed"`
}

// Review is a proposal in plain words.
type Review struct {
	// Summary names the operation and its target, claiming no effect.
	Summary string   `json:"summary"`
	Changes []Change `json:"changes"`
	// Blocked is why approving would be refused now, empty when it can be
	// tried.
	Blocked string `json:"blocked,omitempty"`
	// Version names this exact content; confirm compares it.
	Version string `json:"version"`
	// Refusal is the error behind Blocked, for a caller that has its own
	// words for it.
	Refusal error `json:"-"`
}

const (
	// none stands for an empty value.
	none = "none"
	// atApproval stands for a value made when the applier runs.
	atApproval = "set at approval"
)

// reviewTimeout bounds one trial run.
const reviewTimeout = 8 * time.Second

// errRollback ends a transaction that must leave nothing behind.
var errRollback = errors.New("roll back")

// Review shows what confirming p as by would store, and stores nothing.
func (s *Store) Review(ctx context.Context, p Proposal, by Confirmer) (Review, error) {
	apply, ok := s.trials[p.ToolName]
	if !ok {
		return Review{}, fmt.Errorf("%w: no trial registered for %s", ErrUnknownTool, p.ToolName)
	}
	p.Confirmer = by
	// The limit covers the wait for a connection too.
	ctx, cancel := context.WithTimeout(ctx, reviewTimeout)
	defer cancel()
	if warm, ok := s.warm[p.ToolName]; ok {
		warm(ctx, p)
	}
	// Nothing is flushed: the run is rolled back.
	ctx, _ = ingest.WithAuditOutbox(ctx)
	var out Review
	var record *reviewedRecord
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		// Opening a page waits on no one and runs no long query.
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'; SET LOCAL statement_timeout = '5s'`); err != nil {
			return err
		}
		got, err := effect(ctx, tx, tenantID, p, apply)
		if err != nil {
			return err
		}
		out, record = got.review, got.record
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		return Review{}, err
	}
	// Outside the transaction: the rule lookup may need a connection.
	s.redactReview(ctx, p, &out, record)
	return out, nil
}

// Summary names what p does and to which record, for a list. It runs
// nothing.
func (s *Store) Summary(ctx context.Context, p Proposal) (string, error) {
	var out string
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		d := newDescriber(ctx, tx, tenantID, p)
		out = d.summary()
		return d.err
	})
	return out, err
}

// outcome is one run of an applier: what it would store, or why it refused.
type outcome struct {
	review  Review
	subject string
	refused error
	// record is the evidence record the review shows, nil for other tools.
	record *reviewedRecord
}

// describer collects the fields of one proposal.
type describer struct {
	ctx      context.Context
	tx       pgx.Tx
	q        *dbx.Queries
	tenantID uuid.UUID
	p        Proposal
	out      Review
	// err is the first failed lookup. A record that is not there is not an
	// error: the proposal is still shown, naming the missing id.
	err    error
	record *reviewedRecord
}

func newDescriber(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p Proposal) *describer {
	return &describer{
		ctx: ctx, tx: tx, q: dbx.New(tx), tenantID: tenantID, p: p,
		out: Review{Changes: []Change{}},
	}
}

// target is the ids tool_input names. It only says which rows to read and
// lock; what happens to them is the applier's answer.
type target struct {
	Risk    string `json:"risk_id"`
	Parent  string `json:"parent_risk_id"`
	Child   string `json:"child_risk_id"`
	Control string `json:"control_id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Seen    string `json:"observed_at"`
}

func (d *describer) target() target {
	var t target
	// An input that does not decode is the applier's to refuse.
	_ = json.Unmarshal(d.p.ToolInput, &t)
	return t
}

// state is the stored rows a proposal can change.
type state struct {
	row      map[string]json.RawMessage
	children []child
}

// lock holds the rows a run reads until the transaction ends, taking them in
// the order the applier does.
func (d *describer) lock(t target) error {
	switch d.p.ToolName {
	case ToolLinkChildRisks, ToolUnlinkChildRisk:
		return d.q.LockRiskHierarchy(d.ctx, pgtype.UUID{Bytes: d.tenantID, Valid: true})
	case ToolUpdateRiskTreatment:
		id, err := uuid.Parse(t.Risk)
		if err != nil {
			return nil
		}
		_, err = d.q.LockRiskByID(d.ctx, dbx.LockRiskByIDParams{
			TenantID: pgtype.UUID{Bytes: d.tenantID, Valid: true},
			ID:       pgtype.UUID{Bytes: id, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	return nil
}

func (d *describer) row(table, id string) map[string]json.RawMessage {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil
	}
	var raw []byte
	err = d.tx.QueryRow(d.ctx,
		`SELECT to_jsonb(t) FROM `+table+` t WHERE tenant_id = $1 AND id = $2`,
		d.tenantID, parsed).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		d.fail(err)
		return nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		d.fail(err)
	}
	return out
}

// recordFor is the evidence record already written for proposal id.
func (d *describer) recordFor(id uuid.UUID) map[string]json.RawMessage {
	var recordID uuid.UUID
	err := d.tx.QueryRow(d.ctx,
		`SELECT id FROM evidence_records WHERE tenant_id = $1 AND idempotency_key = $2`,
		d.tenantID, idempotencyKey(id)).Scan(&recordID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		d.fail(err)
		return nil
	}
	return d.row("evidence_records", recordID.String())
}

// snapshot reads the rows of p's tool; subject is empty before the run.
func (d *describer) snapshot(t target, subject string) state {
	switch d.p.ToolName {
	case ToolCreateRisk:
		return state{row: d.row("risks", subject)}
	case ToolUpdateRiskTreatment:
		return state{row: d.row("risks", t.Risk)}
	case ToolLinkChildRisks, ToolUnlinkChildRisk:
		return state{children: d.childrenOf(t.Parent)}
	default:
		if subject == "" {
			// A record an earlier confirm wrote for this proposal stays as
			// it is (ingestProposalRecord).
			return state{row: d.recordFor(d.p.ID)}
		}
		return state{row: d.row("evidence_records", subject)}
	}
}

// effect runs apply in tx and reports the difference it made. The caller
// commits or rolls back. An error is a fault; a refusal is in the outcome,
// after which tx must be rolled back.
func effect(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p Proposal, apply Applier) (outcome, error) {
	d := newDescriber(ctx, tx, tenantID, p)
	t := d.target()
	if err := d.lock(t); err != nil {
		return outcome{}, fmt.Errorf("lock the records: %w", err)
	}
	d.out.Summary = d.summary()
	before := d.snapshot(t, "")
	if d.err != nil {
		return outcome{}, d.err
	}
	subject, err := apply(ctx, tx, p)
	if err != nil {
		// A value the database refused is named, not quoted.
		err = refusedValue(ctx, p.ToolInput, err)
		if fault(err) {
			return outcome{}, err
		}
		d.out.Blocked = visible(blockedReason(p.ToolName, err))
		d.out.Changes = []Change{}
		review, verr := d.finish(before)
		// Added after versioning: a refused proposal cannot be approved, and
		// Review replaces the value with the one a reader may see.
		review.Changes = []Change{{Field: inputAsFiled, Proposed: visible(jsonText(p.ToolInput))}}
		review.Refusal = err
		return outcome{review: review, refused: err}, verr
	}
	after := d.snapshot(t, subject)
	switch p.ToolName {
	case ToolCreateRisk:
		d.riskRow(nil, after.row)
	case ToolUpdateRiskTreatment:
		d.add("Risk", nil, d.riskName(t.Risk))
		d.riskRow(before.row, after.row)
	case ToolLinkChildRisks, ToolUnlinkChildRisk:
		d.add("Parent risk", nil, d.riskName(t.Parent))
		current, proposed := lists(before.children), lists(after.children)
		d.add("Child risks", &current, proposed)
		if p.ToolName == ToolUnlinkChildRisk {
			d.add("Unlinked risk", nil, d.riskName(t.Child))
		}
	default:
		d.evidenceRow(t, before.row != nil, after.row)
	}
	review, verr := d.finish(before)
	return outcome{review: review, subject: subject, record: d.record}, verr
}

// fault reports an error that says nothing about the proposal: the database
// or a dependency failed, or the run timed out. err has been through
// refusedValue.
func fault(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrIngestUnavailable)
}

// summary is the operation and its target.
func (d *describer) summary() string {
	t := d.target()
	switch d.p.ToolName {
	case ToolCreateRisk:
		return "Create the risk " + quoted(t.Title)
	case ToolUpdateRiskTreatment:
		return "Change the treatment of the risk " + d.riskName(t.Risk)
	case ToolLinkChildRisks:
		return "Link child risks under the risk " + d.riskName(t.Parent)
	case ToolUnlinkChildRisk:
		return fmt.Sprintf("Unlink the risk %s from the risk %s", d.riskName(t.Child), d.riskName(t.Parent))
	case ToolUpdateControlState:
		return fmt.Sprintf("Record a %s override naming the control %s", line(t.State), d.controlName(t.Control))
	case ToolPushEvidence:
		return fmt.Sprintf("Add %s evidence naming the control %s", line(t.Kind), d.controlName(t.Control))
	}
	return "AI proposal: " + line(d.p.ToolName)
}

// blockedReason is a refusal in words for a person: what follows the
// applier's "apply <tool>: " prefix, which names the field. A parser's or a
// score validator's own wording is left to the server's log.
func blockedReason(tool string, err error) string {
	_, reason, ok := strings.Cut(err.Error(), "apply "+tool+": ")
	if !ok || strings.HasPrefix(reason, "parse input: ") {
		return "The input is not in the form this tool takes."
	}
	return reason
}

// finish writes out the invisible characters of every value and versions
// the result together with the rows it was made from, so a change to any of
// them is a new version even when the page would read the same.
func (d *describer) finish(before state) (Review, error) {
	if d.err != nil {
		return Review{}, d.err
	}
	for i, c := range d.out.Changes {
		d.out.Changes[i].Proposed = visible(c.Proposed)
		if c.Current != nil {
			current := visible(*c.Current)
			d.out.Changes[i].Current = &current
		}
	}
	delete(before.row, "updated_at")
	children := make([]string, len(before.children))
	for i, c := range before.children {
		children[i] = c.id.String() + c.title
	}
	// The reason for a refusal can carry the time of the run, and a refused
	// proposal cannot be approved, so it is not part of the version.
	versioned := d.out
	versioned.Blocked = ""
	// tool_input is fixed for a proposal id, and hashing it would let a
	// reader test guesses at a redacted value.
	content, err := json.Marshal([]any{d.p.ID, versioned, before.row, children})
	if err != nil {
		return Review{}, fmt.Errorf("describe proposal: %w", err)
	}
	sum := sha256.Sum256(content)
	d.out.Version = hex.EncodeToString(sum[:])
	return d.out, nil
}

// visible writes each character a reader cannot see, or that reorders the
// text around it, as ‹U+XXXX›. Newlines and tabs stay.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			fmt.Fprintf(&b, "‹U+%04X›", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func hidden(r rune) bool {
	switch r {
	case '\n', '\t', ' ':
		return false
	case 0x2800: // the blank braille pattern
		return true
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zs, unicode.Zl, unicode.Zp,
		unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// quoted is a name in quotes that nothing inside it can close or break.
func quoted(name string) string {
	name = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(name)
	return `"` + visible(name) + `"`
}

// line is a free-text name on one line of a list.
func line(v string) string {
	return visible(strings.NewReplacer("\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(v))
}

func (d *describer) add(field string, current *string, proposed string) {
	d.out.Changes = append(d.out.Changes, Change{Field: field, Current: current, Proposed: proposed})
}

func jsonText(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") != nil {
		return string(raw)
	}
	return buf.String()
}

// lookup runs a one-string query. An unparsable or unknown id is ok=false.
func (d *describer) lookup(sql, id string) (string, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", false
	}
	var out string
	err = d.tx.QueryRow(d.ctx, sql, d.tenantID, parsed).Scan(&out)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false
	case err != nil:
		d.fail(err)
		return "", false
	}
	return out, true
}

func (d *describer) fail(err error) {
	if d.err == nil {
		d.err = fmt.Errorf("describe proposal: %w", err)
	}
}

// shortID is enough of an id to tell two records of one name apart.
func shortID(id string) string {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()[:8]
	}
	return line(id)
}

// named is how a record reads: its name in quotes and its short id, or the
// id when there is no such record.
func named(title string, found bool, id string) string {
	if !found {
		return line(id) + " (not found)"
	}
	return quoted(title) + " (" + shortID(id) + ")"
}

func (d *describer) riskTitle(id string) (string, bool) {
	return d.lookup(`SELECT title FROM risks WHERE tenant_id = $1 AND id = $2`, id)
}

func (d *describer) riskName(id string) string {
	title, ok := d.riskTitle(id)
	return named(title, ok, id)
}

func (d *describer) controlName(id string) string {
	// #3344: the control's own ID leads its title.
	title, ok := d.lookup(`SELECT CASE WHEN control_own_id(external_refs) <> ''
		THEN control_own_id(external_refs) || ' ' || title ELSE title END
		FROM controls WHERE tenant_id = $1 AND id = $2`, id)
	return named(title, ok, id)
}

// categoryName is a category by name and slug. Not by id: a tenant's
// default categories are made on first use, so a run that is rolled back
// gives them new ids each time.
func (d *describer) categoryName(id string) string {
	slug, ok := d.lookup(`SELECT slug FROM org_risk_categories WHERE tenant_id = $1 AND id = $2`, id)
	if !ok {
		return line(id) + " (not found)"
	}
	name, _ := d.lookup(`SELECT name FROM org_risk_categories WHERE tenant_id = $1 AND id = $2`, id)
	return quoted(name) + " (" + line(slug) + ")"
}

// person is a user by name and short id, or ok=false.
func (d *describer) person(id string) (string, bool) {
	name, ok := d.lookup(`SELECT COALESCE(NULLIF(display_name, ''), email) FROM users WHERE tenant_id = $1 AND id = $2`,
		strings.TrimPrefix(id, "user:"))
	if !ok {
		return "", false
	}
	return line(name) + " (" + shortID(strings.TrimPrefix(id, "user:")) + ")", true
}

// words turns a stored value such as under_review into prose.
func words(v string) string {
	return strings.ReplaceAll(v, "_", " ")
}

// column is how one stored column reads.
type column struct{ name, label string }

// The columns of each row in the order shown. A column in neither this list
// nor the hidden one is shown under its own name, so one added later is not
// approved unseen.
var riskColumns = []column{
	{"title", "Title"},
	{"description", "Description"},
	{"category_id", "Category"},
	{"methodology", "Methodology"},
	{"inherent_score", "Inherent score"},
	{"residual_score", "Residual score"},
	{"treatment", "Treatment"},
	{"acceptance_status", "Acceptance"},
	{"acceptance_justification", "Acceptance justification"},
	{"acceptance_proposed_by", "Acceptance proposed by"},
	{"acceptance_proposed_until", "Acceptance proposed until"},
	{"acceptance_proposed_at", "Acceptance proposed at"},
	{"accepted_until", "Accepted until"},
	{"accepter", "Accepted by"},
	{"acceptance_approved_at", "Acceptance approved at"},
	{"self_approved", "Self-approved"},
	{"owner_user_id", "Owner (user)"},
	{"treatment_owner", "Owner note (free text, not linked to a user)"},
	{"instrument_reference", "Instrument reference"},
	{"level", "Level"},
	{"status", "Status"},
	{"review_due_at", "Review due"},
}

var evidenceColumns = []column{
	{"evidence_kind", "Evidence kind"},
	{"schema_version", "Schema version"},
	{"result", "Result"},
	{"observed_at", "Observed at"},
	{"valid_until", "Valid until"},
	{"freshness_class", "Freshness"},
	{"payload", "Payload"},
	{"payload_uri", "Payload location"},
}

// hidden columns are ids of the row itself, bookkeeping, or shown another
// way (the control).
var hiddenColumns = []string{
	"id", "tenant_id", "created_at", "updated_at",
	"control_id", "control_ref", "hash", "idempotency_key", "ingested_at", "provenance",
	"source_attribution", "scope_canonical", "scope_id", "evidence_query_id",
	"observed_at_nanos", "credential_id", "ingestion_path",
}

// freshColumns are filled from the clock when the applier runs.
var freshColumns = []string{"acceptance_proposed_at", "acceptance_approved_at", "review_due_at", "closed_at"}

// proseColumns hold stored values such as under_review.
var proseColumns = []string{"methodology", "treatment", "acceptance_status", "level", "status", "closure_reason", "freshness_class"}

// acceptanceColumns are shown on a risk that has an acceptance, changed or
// not: they are what an approval accepts.
var acceptanceColumns = []string{"acceptance_status", "acceptance_justification", "acceptance_proposed_by", "acceptance_proposed_until", "accepted_until"}

// text is a stored value as a string, empty for null and empty containers.
func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	switch v := string(raw); v {
	case "", "null", "{}", "[]", "false":
		return ""
	default:
		// The stored JSON as it is: no number passes through a float.
		return jsonText(raw)
	}
}

// value is a stored column in words.
func (d *describer) value(name string, raw json.RawMessage) string {
	v := text(raw)
	if v == "" {
		if name == "inherent_score" {
			return "unscored"
		}
		return none
	}
	if v == none {
		return quoted(v)
	}
	switch name {
	case "owner_user_id", "acceptance_proposed_by", "accepter", "closed_by":
		if person, ok := d.person(v); ok {
			return person
		}
		return line(v)
	case "category_id":
		return d.categoryName(v)
	case "title", "treatment_owner":
		return line(v)
	}
	if slices.Contains(proseColumns, name) {
		return words(v)
	}
	return v
}

// columnsOf is the listed columns, then any the row has that no list names.
func columnsOf(listed []column, row map[string]json.RawMessage) []column {
	out := slices.Clone(listed)
	var rest []string
	for name := range row {
		if !slices.Contains(hiddenColumns, name) && !slices.ContainsFunc(listed, func(c column) bool { return c.name == name }) {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	for _, name := range rest {
		out = append(out, column{name, words(name)})
	}
	return out
}

// riskRow shows a risk as it will be stored: every set column of a new one,
// and of an existing one those that change plus its owner and acceptance.
func (d *describer) riskRow(before, after map[string]json.RawMessage) {
	accepting := text(before["acceptance_status"]) != "" || text(after["acceptance_status"]) != ""
	for _, c := range columnsOf(riskColumns, after) {
		was, now := text(before[c.name]), text(after[c.name])
		changed := was != now
		proposed := d.value(c.name, after[c.name])
		if changed && now != "" && slices.Contains(freshColumns, c.name) {
			proposed = atApproval
		}
		if before == nil {
			if now != "" || c.name == "inherent_score" {
				d.add(c.label, nil, proposed)
			}
			continue
		}
		context := c.name == "treatment" || c.name == "owner_user_id" || c.name == "treatment_owner" ||
			(accepting && slices.Contains(acceptanceColumns, c.name))
		if changed || (context && now != "") {
			current := d.value(c.name, before[c.name])
			d.add(c.label, &current, proposed)
		}
	}
}

// evidenceRow shows the record as it will be stored. The control is the one
// ingest links, which need not be the one the input names.
func (d *describer) evidenceRow(t target, existing bool, row map[string]json.RawMessage) {
	kind, linked, asked := text(row["evidence_kind"]), text(row["control_id"]), text(row["control_ref"])
	switch {
	case linked != "":
		d.add("Control", nil, d.controlName(linked))
	case routed.Kind(kind):
		d.add("Control", nil, "not linked to one control: it counts for every control that reads this kind")
	default:
		d.add("Control", nil, none)
	}
	if asked != "" && !strings.EqualFold(asked, linked) {
		d.add("Requested control", nil, d.controlName(asked))
	}
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(row["payload"], &payload)
	if d.p.ToolName == ToolUpdateControlState {
		// Approving writes a record, not a state: evaluation reads every
		// record in its window, or none of this kind. So the two are shown
		// apart. The state is that of the control the record is stored on.
		d.add("Control's state now", nil, d.controlResults(linked))
		d.add("Override recorded", nil, words(text(row["result"])))
		d.add("State afterwards", nil, "The state is recalculated from the evidence this control's evaluation reads and may not change.")
		if rationale := text(payload["rationale"]); rationale != "" {
			d.add("Rationale", nil, rationale)
		}
	}
	d.record = &reviewedRecord{kind: kind, version: text(row["schema_version"]), payload: row["payload"]}
	for _, c := range columnsOf(evidenceColumns, row) {
		v := d.value(c.name, row[c.name])
		switch {
		case text(row[c.name]) == "":
			continue
		case c.name == "observed_at" && t.Seen == "" && !existing:
			v = atApproval
		}
		d.add(c.label, nil, v)
	}
	d.add("Also recorded", nil, "The server sets the scope, source, credential and ingestion path.")
}

// child is one risk under a parent.
type child struct {
	id    uuid.UUID
	title string
}

// childrenOf is the risks now under parent.
func (d *describer) childrenOf(parent string) []child {
	parentID, err := uuid.Parse(parent)
	if err != nil {
		return nil
	}
	rows, err := d.q.ListRiskChildLinks(d.ctx, dbx.ListRiskChildLinksParams{
		TenantID:     pgtype.UUID{Bytes: d.tenantID, Valid: true},
		ParentRiskID: pgtype.UUID{Bytes: parentID, Valid: true},
	})
	if err != nil {
		d.fail(err)
		return nil
	}
	out := make([]child, len(rows))
	for i, r := range rows {
		out[i] = child{id: uuid.UUID(r.ID.Bytes), title: r.Title}
	}
	return out
}

// lists renders a set of risks, one a line.
func lists(children []child) string {
	if len(children) == 0 {
		return none
	}
	names := make([]string, len(children))
	for i, c := range children {
		names[i] = named(c.title, true, c.id.String())
	}
	sort.Strings(names)
	return strings.Join(names, "\n")
}

// controlResults is the latest evaluation of a control, one result per
// scope cell.
func (d *describer) controlResults(id string) string {
	controlID, err := uuid.Parse(id)
	if err != nil {
		return "not evaluated"
	}
	rows, err := d.q.ListLatestControlEvaluations(d.ctx, dbx.ListLatestControlEvaluationsParams{
		TenantID:    pgtype.UUID{Bytes: d.tenantID, Valid: true},
		ControlID:   pgtype.UUID{Bytes: controlID, Valid: true},
		EvaluatedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
	})
	if err != nil {
		d.fail(err)
	}
	if len(rows) == 0 {
		return "not evaluated"
	}
	counts := map[string]int{}
	for _, r := range rows {
		counts[string(r.Result)]++
	}
	parts := make([]string, 0, len(counts))
	for result, n := range counts {
		if len(rows) > 1 {
			result = fmt.Sprintf("%s (%d scope cells)", result, n)
		}
		parts = append(parts, result)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
