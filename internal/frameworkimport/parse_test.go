package frameworkimport

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func workbook(t *testing.T, rows [][]any, extraSheets ...string) []byte {
	t.Helper()
	f := excelize.NewFile()
	for i, r := range rows {
		cell, err := excelize.CoordinatesToCellName(1, i+1)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.SetSheetRow("Sheet1", cell, &r); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range extraSheets {
		if _, err := f.NewSheet(s); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParse_EveryRowIsAcceptedOrRejected(t *testing.T) {
	t.Parallel()
	raw := []byte("\ufeffRequirement Code,Requirement Title,Details\n" +
		"A.1,First,\"two\nlines\"\n" +
		",No code,\n" +
		"A.2,,no title\n" +
		"a.1,Dup,\n" +
		",,\n" +
		strings.Repeat("c", MaxCodeRunes+1) + ",Long,\n" +
		"A.3,Bad \xff,\n" +
		"A.4,Fourth,\n")
	p, err := Parse("r.CSV", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range p.Rows {
		got = append(got, r.Status+":"+r.Reason)
	}
	want := []string{
		"accepted:", "rejected:no code", "rejected:no title", "rejected:code already used on row 2",
		"rejected:code is longer than 100 characters", "rejected:not valid UTF-8 text; save the file as UTF-8", "accepted:",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("rows = %q", got)
	}
	if p.Accepted != 2 || p.Rejected != 5 || p.BlankRows != 1 {
		t.Fatalf("accepted=%d rejected=%d blank=%d", p.Accepted, p.Rejected, p.BlankRows)
	}
	// Row numbers are the file's lines, counting the quoted line break.
	if p.Rows[0].Description != "two\nlines" || p.Rows[1].Row != 4 {
		t.Fatalf("first=%+v second=%+v", p.Rows[0], p.Rows[1])
	}
}

func TestParse_ColumnsMatchedByHand(t *testing.T) {
	t.Parallel()
	raw := []byte("Our framework,,\nKennung,Bezeichnung,Name\nA.1,Erste,ignored\n")
	p, err := Parse("r.csv", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Missing, ",") != "code,title" || len(p.Rows) != 0 {
		t.Fatalf("missing=%v rows=%v", p.Missing, p.Rows)
	}
	p, err = Parse("r.csv", raw, map[string]string{FieldCode: "Kennung", FieldTitle: "Bezeichnung"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Accepted != 1 || p.HeaderRow != 2 || p.Rows[1].Title != "Erste" || p.Rows[0].Reason != "above the header row" {
		t.Fatalf("%+v", p)
	}
	for name, m := range map[string]map[string]string{
		"absent column":         {FieldCode: "nope"},
		"unknown field":         {"owner": "Name"},
		"one column two fields": {FieldCode: "Name", FieldTitle: "name"},
	} {
		if _, err := Parse("r.csv", raw, m); !errors.Is(err, ErrColumnMap) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An empty header says the file has no column for the field, so a wrongly
// recognised one can be removed.
func TestParse_ColumnMatchedToNone(t *testing.T) {
	t.Parallel()
	raw := []byte("Code,Title,Details\nA,One,not a description\n")
	p, err := Parse("r.csv", raw, map[string]string{FieldDescription: ""})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Mapping[FieldDescription]; ok || p.Accepted != 1 || p.Rows[0].Description != "" {
		t.Fatalf("%+v", p)
	}
}

// An empty match for code or title must not move the header row to the top.
func TestParse_EmptyRequiredMatchKeepsTheHeaderRow(t *testing.T) {
	t.Parallel()
	raw := []byte("House rules,,\nCode,Title,Details\nA,One,x\n")
	for _, field := range []string{FieldCode, FieldTitle} {
		p, err := Parse("r.csv", raw, map[string]string{field: ""})
		if err != nil {
			t.Fatal(err)
		}
		if p.HeaderRow != 2 || p.Accepted != 1 || len(p.Missing) != 0 {
			t.Fatalf("%s: header row %d, accepted %d, missing %v", field, p.HeaderRow, p.Accepted, p.Missing)
		}
	}
}

func TestParse_XLSX(t *testing.T) {
	t.Parallel()
	raw := workbook(t, [][]any{{"ID", "Name", "Description"}, {"1", "One", "d"}, {}, {"2", "Two"}}, "Notes")
	p, err := Parse("r.xlsx", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Accepted != 2 || p.BlankRows != 1 || p.Rows[1].Row != 4 || strings.Join(p.IgnoredSheets, ",") != "Notes" {
		t.Fatalf("%+v", p)
	}
}

func TestParse_FormulasAreNotEvaluated(t *testing.T) {
	t.Parallel()
	f := excelize.NewFile()
	_ = f.SetSheetRow("Sheet1", "A1", &[]any{"code", "title"})
	_ = f.SetCellValue("Sheet1", "A2", "A.1")
	if err := f.SetCellFormula("Sheet1", "B2", `CONCATENATE("comp","uted")`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatal(err)
	}
	p, err := Parse("r.xlsx", buf.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Rows[0].Status != StatusRejected || p.Rows[0].Reason != "no title" {
		t.Fatalf("%+v", p.Rows[0])
	}
}

func TestParse_Limits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		file string
		raw  []byte
		want error
	}{
		"size":    {"r.csv", bytes.Repeat([]byte("a"), MaxUploadBytes+1), ErrUploadTooLarge},
		"rows":    {"r.csv", []byte(strings.Repeat("a,b\n", MaxRows+1)), ErrTooManyRows},
		"columns": {"r.csv", []byte(strings.Repeat("a,", MaxColumns+1) + "a\n"), ErrTooManyColumns},
		"empty":   {"r.csv", []byte(",,\n"), ErrEmptyFile},
		"format":  {"r.pdf", []byte("x"), ErrUnsupported},
		"garbage": {"r.xlsx", []byte("not a zip"), ErrUnreadable},
	} {
		if _, err := Parse(c.file, c.raw, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSlugAndClashes(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"SOC 2": "org-soc-2", "  A:B / c ": "org-a-b-c", "--": ""} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q", in, got)
		}
	}
	const slug, name = "soc2", "SOC 2 (System and Organization Controls 2)"
	for _, clash := range []string{"soc2", "SOC 2", "Soc-2", name} {
		if !clashes(clash, slug, name) {
			t.Errorf("%q should clash", clash)
		}
	}
	for _, free := range []string{"SOC 2 internal", "House Rules"} {
		if clashes(free, slug, name) {
			t.Errorf("%q should not clash", free)
		}
	}
}
