// review.go — #3229: what a pending proposal would create or change, in
// plain words, for the person deciding it.
//
// The proposed side is what the applier would read from tool_input. Every
// tool_input key this file does not name is shown too, so nothing is
// approved unseen. All of it is data: the strings come from a model and are
// only ever shown as text.

package writeproposals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// Change is one field a proposal would set. Current is nil when the
// proposal creates a record rather than changing one.
type Change struct {
	Field    string  `json:"field"`
	Current  *string `json:"current,omitempty"`
	Proposed string  `json:"proposed"`
}

// Review is a proposal in plain words.
type Review struct {
	// Summary is one sentence: what approving does.
	Summary string   `json:"summary"`
	Changes []Change `json:"changes"`
}

// none stands for an empty value.
const none = "none"

// Review describes p against the records as they are now.
func (s *Store) Review(ctx context.Context, p Proposal) (Review, error) {
	var out Review
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		var err error
		out, err = describe(ctx, tx, tenantID, p)
		return err
	})
	return out, err
}

// describer collects the fields of one proposal. A tool_input key is
// "seen" once a line names it; the rest are appended verbatim.
type describer struct {
	ctx      context.Context
	tx       pgx.Tx
	q        *dbx.Queries
	tenantID uuid.UUID
	raw      map[string]json.RawMessage
	seen     map[string]bool
	out      Review
	// err is the first failed lookup. A record that is not there is not an
	// error: the proposal is still shown, naming the missing id.
	err error
}

func describe(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p Proposal) (Review, error) {
	d := &describer{
		ctx: ctx, tx: tx, q: dbx.New(tx), tenantID: tenantID,
		seen: map[string]bool{}, out: Review{Changes: []Change{}},
	}
	// A tool_input that is not an object has no fields to name.
	if err := json.Unmarshal(p.ToolInput, &d.raw); err != nil {
		d.out.Summary = "Run " + p.ToolName
		d.add("Input", nil, string(p.ToolInput))
		return d.out, nil
	}
	switch p.ToolName {
	case ToolCreateRisk:
		d.createRisk()
	case ToolUpdateRiskTreatment:
		d.riskTreatment()
	case ToolLinkChildRisks:
		d.linkChildren()
	case ToolUnlinkChildRisk:
		d.unlinkChild()
	case ToolUpdateControlState:
		d.controlState()
	case ToolPushEvidence:
		d.pushEvidence()
	default:
		d.out.Summary = "Run " + p.ToolName
	}
	d.rest()
	return d.out, d.err
}

func (d *describer) add(field string, current *string, proposed string) {
	d.out.Changes = append(d.out.Changes, Change{Field: field, Current: current, Proposed: proposed})
}

// text is the value of key as shown: a string as it is, anything else as
// indented JSON. ok is false when the key is absent, null or "".
func (d *describer) text(key string) (string, bool) {
	raw, present := d.raw[key]
	if !present {
		return "", false
	}
	d.seen[key] = true
	v := jsonText(raw)
	return v, v != ""
}

func jsonText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") != nil {
		return string(raw)
	}
	return buf.String()
}

// field adds key under label when the proposal sets it.
func (d *describer) field(label, key string) {
	if v, ok := d.text(key); ok {
		d.add(label, nil, v)
	}
}

// change is field on an existing record: current beside proposed.
func (d *describer) change(label, key, current string) {
	if v, ok := d.text(key); ok {
		d.add(label, &current, v)
	}
}

// rest appends every tool_input key no line has named.
func (d *describer) rest() {
	keys := make([]string, 0, len(d.raw))
	for k := range d.raw {
		if !d.seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		d.add("Other input "+k, nil, jsonText(d.raw[k]))
	}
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

// named is how a record reads: its title in quotes, or the id when there is
// no such record.
func named(title string, found bool, id string) string {
	if !found {
		return fmt.Sprintf("%s (not found)", id)
	}
	return `"` + title + `"`
}

func (d *describer) riskName(id string) string {
	title, ok := d.lookup(`SELECT title FROM risks WHERE tenant_id = $1 AND id = $2`, id)
	return named(title, ok, id)
}

func (d *describer) controlName(id string) string {
	title, ok := d.lookup(`SELECT title FROM controls WHERE tenant_id = $1 AND id = $2`, id)
	return named(title, ok, id)
}

func (d *describer) personName(id string) string {
	name, ok := d.lookup(`SELECT COALESCE(NULLIF(display_name, ''), email) FROM users WHERE tenant_id = $1 AND id = $2`, id)
	if !ok {
		return fmt.Sprintf("%s (not found)", id)
	}
	return name
}

// categoryName is the category a create_risk names by slug or name, or the
// reference as proposed when none matches.
func (d *describer) categoryName(ref string) string {
	var name string
	err := d.tx.QueryRow(d.ctx, `
		SELECT name FROM org_risk_categories
		WHERE tenant_id = $1 AND (slug = $2 OR lower(name) = lower($2))
		ORDER BY (slug = $2) DESC LIMIT 1
	`, d.tenantID, ref).Scan(&name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ref
	case err != nil:
		d.fail(err)
	}
	return name
}

// words turns a stored value such as nist_800_30 or under_review into prose.
func words(v string) string {
	if v == "" {
		return none
	}
	return strings.ReplaceAll(v, "_", " ")
}

func orNone(v string) string {
	if v == "" {
		return none
	}
	return v
}

func (d *describer) createRisk() {
	title, _ := d.text("title")
	d.out.Summary = fmt.Sprintf("Create the risk %q", title)
	d.add("Title", nil, title)
	d.field("Description", "description")
	if v, ok := d.text("category"); ok {
		d.add("Category", nil, d.categoryName(v))
	}
	d.field("Methodology", "methodology")
	d.field("Inherent score", "inherent_score")
	treatment, ok := d.text("treatment")
	if !ok {
		treatment = string(dbx.RiskTreatmentUntreated)
	}
	d.add("Treatment", nil, words(treatment))
	d.field("Acceptance", "acceptance_status")
	d.field("Acceptance justification", "justification")
	d.field("Accepted until", "proposed_until")
	d.owner(nil)
}

// owner adds the owner line the applier would store: owner_user_id, which
// replaces treatment_owner when both are given (#2450).
func (d *describer) owner(current *string) {
	id, byUser := d.text("owner_user_id")
	text, byText := d.text("treatment_owner")
	switch {
	case byUser:
		d.add("Owner", current, d.personName(id))
	case byText:
		d.add("Owner", current, text)
	}
}

func (d *describer) riskTreatment() {
	id, _ := d.text("risk_id")
	var (
		r     dbx.Risk
		found bool
	)
	if riskID, err := uuid.Parse(id); err == nil {
		r, err = d.q.GetRiskByID(d.ctx, dbx.GetRiskByIDParams{
			TenantID: pgtype.UUID{Bytes: d.tenantID, Valid: true},
			ID:       pgtype.UUID{Bytes: riskID, Valid: true},
		})
		switch {
		case err == nil:
			found = true
		case !errors.Is(err, pgx.ErrNoRows):
			d.fail(err)
		}
	}
	d.out.Summary = "Change the treatment of the risk " + named(r.Title, found, id)
	d.add("Risk", nil, named(r.Title, found, id))

	status, until, justification := "", "", ""
	if r.AcceptanceStatus != nil {
		status = string(*r.AcceptanceStatus)
	}
	switch {
	case r.AcceptedUntil.Valid:
		until = r.AcceptedUntil.Time.Format(time.DateOnly)
	case r.AcceptanceProposedUntil.Valid:
		until = r.AcceptanceProposedUntil.Time.Format(time.DateOnly)
	}
	justification = r.AcceptanceJustification
	owner := r.TreatmentOwner
	if r.OwnerUserID.Valid {
		owner = d.personName(uuid.UUID(r.OwnerUserID.Bytes).String())
	}

	d.change("Treatment", "treatment", words(string(r.Treatment)))
	d.change("Acceptance", "acceptance_status", words(status))
	d.change("Acceptance justification", "justification", orNone(justification))
	d.change("Accepted until", "accepted_until", orNone(until))
	current := orNone(owner)
	d.owner(&current)
}

// childTitles names the risks now under parent, by id.
func (d *describer) childTitles(parent string) ([]uuid.UUID, []string) {
	parentID, err := uuid.Parse(parent)
	if err != nil {
		return nil, nil
	}
	rows, err := d.q.ListRiskChildLinks(d.ctx, dbx.ListRiskChildLinksParams{
		TenantID:     pgtype.UUID{Bytes: d.tenantID, Valid: true},
		ParentRiskID: pgtype.UUID{Bytes: parentID, Valid: true},
	})
	if err != nil {
		d.fail(err)
		return nil, nil
	}
	ids := make([]uuid.UUID, len(rows))
	titles := make([]string, len(rows))
	for i, r := range rows {
		ids[i], titles[i] = uuid.UUID(r.ID.Bytes), r.Title
	}
	return ids, titles
}

func list(titles []string) string {
	if len(titles) == 0 {
		return none
	}
	return strings.Join(titles, "\n")
}

func (d *describer) linkChildren() {
	parent, _ := d.text("parent_risk_id")
	name := d.riskName(parent)
	var add []string
	if raw, ok := d.raw["child_risk_ids"]; ok {
		var ids []string
		if json.Unmarshal(raw, &ids) == nil {
			d.seen["child_risk_ids"] = true
			for _, id := range ids {
				add = append(add, d.riskName(id))
			}
		}
	}
	d.out.Summary = fmt.Sprintf("Link %d child risk(s) under the risk %s", len(add), name)
	d.add("Parent risk", nil, name)
	_, titles := d.childTitles(parent)
	quoted := make([]string, len(titles))
	for i, t := range titles {
		quoted[i] = `"` + t + `"`
	}
	proposed := slices.Clone(quoted)
	for _, c := range add {
		if !slices.Contains(proposed, c) {
			proposed = append(proposed, c)
		}
	}
	current := list(quoted)
	d.add("Child risks", &current, list(proposed))
}

func (d *describer) unlinkChild() {
	parent, _ := d.text("parent_risk_id")
	child, _ := d.text("child_risk_id")
	name, childName := d.riskName(parent), d.riskName(child)
	d.out.Summary = fmt.Sprintf("Unlink the risk %s from the risk %s", childName, name)
	d.add("Parent risk", nil, name)
	ids, titles := d.childTitles(parent)
	var before, after []string
	for i, t := range titles {
		before = append(before, `"`+t+`"`)
		if !strings.EqualFold(ids[i].String(), child) {
			after = append(after, `"`+t+`"`)
		}
	}
	current := list(before)
	d.add("Child risks", &current, list(after))
	d.add("Unlinked risk", nil, childName)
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

func (d *describer) controlState() {
	id, _ := d.text("control_id")
	name := d.controlName(id)
	state, _ := d.text("state")
	d.out.Summary = fmt.Sprintf("Record an override marking the control %s as %s", name, words(state))
	d.add("Control", nil, name)
	current := d.controlResults(id)
	d.add("State", &current, words(state))
	d.field("Rationale", "rationale")
}

func (d *describer) pushEvidence() {
	id, _ := d.text("control_id")
	name := d.controlName(id)
	d.out.Summary = "Add an evidence record to the control " + name
	d.add("Control", nil, name)
	d.field("Evidence kind", "kind")
	d.field("Schema version", "schema_version")
	d.field("Result", "result")
	d.field("Observed at", "observed_at")
	d.field("Payload", "payload")
}
