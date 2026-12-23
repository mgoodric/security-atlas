// review.go — #3229: what a pending proposal would create or change, in
// plain words, for the person deciding it.
//
// The proposed side is what the applier decodes: the same struct, through
// the same decoder, so the page cannot state one thing and confirm apply
// another. A tool_input the decoder refuses is shown raw and marked blocked.
// All of it is data: the strings come from a model, are only ever shown as
// text, and have their invisible characters written out.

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
	// Blocked is why confirm would refuse the input, empty when it can be
	// tried.
	Blocked string `json:"blocked,omitempty"`
	// Version names this exact content; confirm compares it.
	Version string `json:"version"`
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
	err error
}

func describe(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, p Proposal) (Review, error) {
	d := &describer{
		ctx: ctx, tx: tx, q: dbx.New(tx), tenantID: tenantID, p: p,
		out: Review{Changes: []Change{}},
	}
	var refused error
	switch p.ToolName {
	case ToolCreateRisk:
		refused = d.createRisk()
	case ToolUpdateRiskTreatment:
		refused = d.riskTreatment()
	case ToolLinkChildRisks:
		refused = d.linkChildren()
	case ToolUnlinkChildRisk:
		refused = d.unlinkChild()
	case ToolUpdateControlState:
		refused = d.controlState()
	case ToolPushEvidence:
		refused = d.pushEvidence()
	default:
		refused = fmt.Errorf("%w: %s", ErrUnknownTool, p.ToolName)
	}
	if refused != nil {
		d.out = Review{
			Summary: "This proposal cannot be applied. Reject it.",
			Blocked: visible(blockedReason(p.ToolName, refused)),
			Changes: []Change{{Field: "Input as filed", Proposed: jsonText(p.ToolInput)}},
		}
	}
	return d.finish()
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
// the result.
func (d *describer) finish() (Review, error) {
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
	content, err := json.Marshal(d.out)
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

// field adds a value of a new record, when the proposal sets it.
func (d *describer) field(label, v string) {
	if v != "" {
		d.add(label, nil, v)
	}
}

// change is field on an existing record: current beside proposed.
func (d *describer) change(label, v, current string) {
	if v != "" {
		d.add(label, &current, v)
	}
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

// named is how a record reads: its title in quotes, or the id when there is
// no such record.
func named(title string, found bool, id string) string {
	if !found {
		return line(id) + " (not found)"
	}
	return quoted(title)
}

func (d *describer) riskTitle(id string) (string, bool) {
	return d.lookup(`SELECT title FROM risks WHERE tenant_id = $1 AND id = $2`, id)
}

func (d *describer) riskName(id string) string {
	title, ok := d.riskTitle(id)
	return named(title, ok, id)
}

func (d *describer) controlName(id string) string {
	title, ok := d.lookup(`SELECT title FROM controls WHERE tenant_id = $1 AND id = $2`, id)
	return named(title, ok, id)
}

func (d *describer) personName(id string) string {
	name, ok := d.lookup(`SELECT COALESCE(NULLIF(display_name, ''), email) FROM users WHERE tenant_id = $1 AND id = $2`, id)
	if !ok {
		return line(id) + " (not found)"
	}
	return line(name)
}

// categoryName is the category a create_risk names by id, slug or name, or
// the reference as proposed when none matches.
func (d *describer) categoryName(ref string) string {
	var name string
	err := d.tx.QueryRow(d.ctx, `
		SELECT name FROM org_risk_categories
		WHERE tenant_id = $1 AND (id::text = $2 OR slug = $2 OR lower(name) = lower($2))
		ORDER BY (id::text = $2 OR slug = $2) DESC LIMIT 1
	`, d.tenantID, ref).Scan(&name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ref
	case err != nil:
		d.fail(err)
	}
	return name
}

// words turns a stored value such as under_review into prose.
func words(v string) string {
	return strings.ReplaceAll(v, "_", " ")
}

func orNone(v string) string {
	if v == "" {
		return none
	}
	return v
}

// owner is the owner the applier would store: owner_user_id, which replaces
// treatment_owner when both are given (#2450).
func (d *describer) owner(userID, text string) string {
	if userID != "" {
		return d.personName(userID)
	}
	return text
}

func (d *describer) createRisk() error {
	in, err := createRiskDecode(d.p.ToolInput)
	if err != nil {
		return err
	}
	inherent, _, err := createRiskScores(in)
	if err != nil {
		return err
	}
	d.out.Summary = "Create the risk " + quoted(in.Title)
	d.add("Title", nil, line(in.Title))
	d.field("Description", in.Description)
	if in.Category != "" {
		d.add("Category", nil, d.categoryName(in.Category))
	}
	d.field("Methodology", words(in.Methodology))
	if len(in.InherentScore) > 0 {
		d.add("Inherent score", nil, jsonText(inherent))
	}
	treatment := in.Treatment
	if treatment == "" {
		treatment = string(dbx.RiskTreatmentUntreated)
	}
	d.add("Treatment", nil, words(treatment))
	d.field("Acceptance", words(in.AcceptanceStatus))
	d.field("Acceptance justification", in.Justification)
	d.field("Accepted until", in.ProposedUntil)
	d.field("Owner", d.owner(in.OwnerUserID, in.TreatmentOwner))
	return nil
}

func (d *describer) riskTreatment() error {
	in, err := riskTreatmentDecode(d.p.ToolInput)
	if err != nil {
		return err
	}
	var (
		r     dbx.Risk
		found bool
	)
	if riskID, perr := uuid.Parse(in.RiskID); perr == nil {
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
	name := named(r.Title, found, in.RiskID)
	d.out.Summary = "Change the treatment of the risk " + name
	d.add("Risk", nil, name)

	status, until := "", ""
	if r.AcceptanceStatus != nil {
		status = string(*r.AcceptanceStatus)
	}
	switch {
	case r.AcceptedUntil.Valid:
		until = r.AcceptedUntil.Time.Format(time.DateOnly)
	case r.AcceptanceProposedUntil.Valid:
		until = r.AcceptanceProposedUntil.Time.Format(time.DateOnly)
	}
	owner := r.TreatmentOwner
	if r.OwnerUserID.Valid {
		owner = d.personName(uuid.UUID(r.OwnerUserID.Bytes).String())
	}

	d.change("Treatment", words(in.Treatment), orNone(words(string(r.Treatment))))
	d.change("Acceptance", words(in.AcceptanceStatus), orNone(words(status)))
	d.change("Acceptance justification", in.Justification, orNone(r.AcceptanceJustification))
	if in.AcceptedUntil != nil {
		d.change("Accepted until", *in.AcceptedUntil, orNone(until))
	}
	d.change("Owner", d.owner(in.OwnerUserID, in.TreatmentOwner), orNone(owner))
	return nil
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

func has(children []child, id uuid.UUID) bool {
	return slices.ContainsFunc(children, func(c child) bool { return c.id == id })
}

// lists renders two sets of risks, one name a line. A title that two of
// them share is followed by the start of each one's id.
func lists(before, after []child) (string, string) {
	ids := map[string]map[uuid.UUID]bool{}
	for _, c := range append(slices.Clone(before), after...) {
		if ids[c.title] == nil {
			ids[c.title] = map[uuid.UUID]bool{}
		}
		ids[c.title][c.id] = true
	}
	render := func(children []child) string {
		if len(children) == 0 {
			return none
		}
		names := make([]string, len(children))
		for i, c := range children {
			names[i] = quoted(c.title)
			if len(ids[c.title]) > 1 {
				names[i] += " (" + c.id.String()[:8] + ")"
			}
		}
		return strings.Join(names, "\n")
	}
	return render(before), render(after)
}

func (d *describer) linkChildren() error {
	var in LinkChildRisksInput
	if err := decodeInput(ToolLinkChildRisks, d.p.ToolInput, &in); err != nil {
		return err
	}
	name := d.riskName(in.ParentRiskID)
	before := d.childrenOf(in.ParentRiskID)
	after := slices.Clone(before)
	var missing []string
	for _, raw := range in.ChildRiskIDs {
		title, ok := d.riskTitle(raw)
		if !ok {
			missing = append(missing, named("", false, raw))
			continue
		}
		if id := uuid.MustParse(raw); !has(after, id) {
			after = append(after, child{id: id, title: title})
		}
	}
	d.out.Summary = fmt.Sprintf("Link %d child risk(s) under the risk %s", len(after)-len(before)+len(missing), name)
	d.add("Parent risk", nil, name)
	current, proposed := lists(before, after)
	if len(missing) > 0 {
		proposed = strings.Join(append(strings.Split(proposed, "\n"), missing...), "\n")
	}
	d.add("Child risks", &current, proposed)
	return nil
}

func (d *describer) unlinkChild() error {
	var in UnlinkChildRiskInput
	if err := decodeInput(ToolUnlinkChildRisk, d.p.ToolInput, &in); err != nil {
		return err
	}
	name, childName := d.riskName(in.ParentRiskID), d.riskName(in.ChildRiskID)
	d.out.Summary = fmt.Sprintf("Unlink the risk %s from the risk %s", childName, name)
	d.add("Parent risk", nil, name)
	before := d.childrenOf(in.ParentRiskID)
	childID, _ := uuid.Parse(in.ChildRiskID)
	after := slices.DeleteFunc(slices.Clone(before), func(c child) bool { return c.id == childID })
	current, proposed := lists(before, after)
	d.add("Child risks", &current, proposed)
	d.add("Unlinked risk", nil, childName)
	return nil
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

func (d *describer) controlState() error {
	if _, err := controlStateRecord(d.p); err != nil {
		return err
	}
	var in UpdateControlStateInput
	if err := decodeInput(ToolUpdateControlState, d.p.ToolInput, &in); err != nil {
		return err
	}
	name := d.controlName(in.ControlID)
	d.out.Summary = fmt.Sprintf("Record an override marking the control %s as %s", name, words(in.State))
	d.add("Control", nil, name)
	current := d.controlResults(in.ControlID)
	d.add("State", &current, words(in.State))
	d.field("Rationale", in.Rationale)
	return nil
}

func (d *describer) pushEvidence() error {
	rec, err := pushEvidenceRecord(d.p)
	if err != nil {
		return err
	}
	var in PushEvidenceInput
	if err := decodeInput(ToolPushEvidence, d.p.ToolInput, &in); err != nil {
		return err
	}
	name := d.controlName(in.ControlID)
	d.out.Summary = "Add an evidence record to the control " + name
	d.add("Control", nil, name)
	d.field("Evidence kind", rec.GetEvidenceKind())
	d.field("Schema version", rec.GetSchemaVersion())
	d.field("Result", in.Result)
	d.field("Observed at", in.ObservedAt)
	if len(in.Payload) > 0 {
		d.add("Payload", nil, jsonText(in.Payload))
	}
	return nil
}
