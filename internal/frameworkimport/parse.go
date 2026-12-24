// Package frameworkimport adds an organisation's own framework from a CSV or
// XLSX list of requirements (#3219). Parse reads the upload and accounts for
// every row; Store writes the accepted rows as a tenant-private framework
// version. Nothing here writes a mapping: a requirement arrives "Not mapped".
//
// The upload is untrusted. Its size, rows, columns and unpacked XLSX size are
// capped, formulas are never evaluated (excelize returns the cached value) and
// Go's XML decoder resolves no external entities.
package frameworkimport

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mgoodric/security-atlas/internal/xlsxbound"
)

const (
	MaxUploadBytes = 5 << 20
	// MaxRows counts every row read, the header included.
	MaxRows    = 5000
	MaxColumns = 100

	MaxCodeRunes        = 100
	MaxTitleRunes       = 500
	MaxDescriptionRunes = 10000

	maxUnzipBytes    = 64 << 20
	maxUnzipXMLBytes = 16 << 20
	// headerScanRows is how far down the file a header row is looked for.
	headerScanRows = 20
)

// Field names; also the keys of an explicit column map.
const (
	FieldCode        = "code"
	FieldTitle       = "title"
	FieldDescription = "description"
)

var fields = []string{FieldCode, FieldTitle, FieldDescription}

// aliases are the header spellings recognised for each field, best first.
var aliases = map[string][]string{
	FieldCode: {
		"code", "requirement code", "requirement id", "requirement number",
		"id", "reference", "ref", "control id", "clause", "number", "section",
	},
	FieldTitle: {"title", "requirement title", "requirement name", "name", "control title", "control name"},
	FieldDescription: {
		"description", "requirement description", "requirement text", "requirement",
		"text", "statement", "body", "details",
	},
}

var (
	ErrUploadTooLarge   = fmt.Errorf("the file is larger than the %d MiB limit", MaxUploadBytes>>20)
	ErrWorkbookTooLarge = fmt.Errorf("the workbook unpacks to more than the %d MiB limit", maxUnzipBytes>>20)
	ErrTooManyRows      = fmt.Errorf("the file has more than the %d row limit", MaxRows)
	ErrTooManyColumns   = fmt.Errorf("a row has more than the %d column limit", MaxColumns)
	ErrEmptyFile        = errors.New("the file has no rows")
	ErrUnsupported      = errors.New("the file must be .csv or .xlsx")
	ErrUnreadable       = errors.New("the file could not be read as CSV or XLSX")
	ErrColumnMap        = errors.New("invalid column match")
)

// Row statuses.
const (
	StatusAccepted = "accepted"
	StatusRejected = "rejected"
)

// Row is one row of the file and what becomes of it.
type Row struct {
	Row         int    `json:"row"`
	Code        string `json:"code"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Reason      string `json:"reason,omitempty"`
}

// Parsed is an upload read against a column match. Every row of the file is
// in Rows, except the header row and rows with no content, which BlankRows
// counts.
type Parsed struct {
	Headers []string `json:"headers"`
	// HeaderRow is the file row the headers were read from.
	HeaderRow int `json:"header_row"`
	// Mapping is field -> header for each field a column was found for.
	Mapping map[string]string `json:"mapping"`
	// Missing lists the required fields no column was found for. While it is
	// non-empty Rows is empty: the columns have to be matched by hand.
	Missing       []string `json:"missing_fields"`
	Rows          []Row    `json:"rows"`
	Accepted      int      `json:"accepted"`
	Rejected      int      `json:"rejected"`
	BlankRows     int      `json:"blank_rows"`
	IgnoredSheets []string `json:"ignored_sheets"`
}

type line struct {
	n     int
	cells []string
}

// Parse reads the upload. columnMap (field -> header text, empty for none) overrides header
// recognition for the fields it names.
func Parse(filename string, raw []byte, columnMap map[string]string) (*Parsed, error) {
	if len(raw) > MaxUploadBytes {
		return nil, ErrUploadTooLarge
	}
	var (
		lines   []line
		ignored = []string{}
		err     error
	)
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".csv":
		lines, err = readCSV(raw)
	case ".xlsx":
		lines, ignored, err = readXLSX(raw)
	default:
		return nil, ErrUnsupported
	}
	if err != nil {
		return nil, err
	}

	p := &Parsed{Headers: []string{}, Mapping: map[string]string{}, Missing: []string{}, Rows: []Row{}, IgnoredSheets: ignored}
	content := lines[:0:0]
	for _, l := range lines {
		if isBlank(l.cells) {
			p.BlankRows++
			continue
		}
		content = append(content, l)
	}
	if len(content) == 0 {
		return nil, ErrEmptyFile
	}

	wanted, err := normalizeColumnMap(columnMap)
	if err != nil {
		return nil, err
	}
	header, cols, err := findHeader(content, wanted)
	if err != nil {
		return nil, err
	}
	p.HeaderRow = content[header].n
	for _, h := range content[header].cells {
		p.Headers = append(p.Headers, strings.TrimSpace(h))
	}
	for field, i := range cols {
		p.Mapping[field] = p.Headers[i]
	}
	for _, f := range []string{FieldCode, FieldTitle} {
		if _, ok := cols[f]; !ok {
			p.Missing = append(p.Missing, f)
		}
	}
	if len(p.Missing) > 0 {
		return p, nil
	}

	firstRow := map[string]int{}
	for i, l := range content {
		if i == header {
			continue
		}
		cell := func(field string) string {
			c, ok := cols[field]
			if !ok || c >= len(l.cells) {
				return ""
			}
			return strings.TrimSpace(l.cells[c])
		}
		r := Row{Row: l.n, Code: cell(FieldCode), Title: cell(FieldTitle), Description: cell(FieldDescription), Status: StatusAccepted}
		key := strings.ToLower(r.Code)
		switch {
		case i < header:
			r.Reason = "above the header row"
		case !storable(r.Code) || !storable(r.Title) || !storable(r.Description):
			r.Reason = "not valid UTF-8 text; save the file as UTF-8"
			r.Code, r.Title, r.Description = "", "", ""
		case r.Code == "":
			r.Reason = "no code"
		case r.Title == "":
			r.Reason = "no title"
		case utf8.RuneCountInString(r.Code) > MaxCodeRunes:
			r.Reason = fmt.Sprintf("code is longer than %d characters", MaxCodeRunes)
		case utf8.RuneCountInString(r.Title) > MaxTitleRunes:
			r.Reason = fmt.Sprintf("title is longer than %d characters", MaxTitleRunes)
		case utf8.RuneCountInString(r.Description) > MaxDescriptionRunes:
			r.Reason = fmt.Sprintf("description is longer than %d characters", MaxDescriptionRunes)
		case firstRow[key] != 0:
			r.Reason = fmt.Sprintf("code already used on row %d", firstRow[key])
		}
		if r.Reason == "" {
			firstRow[key] = l.n
			p.Accepted++
		} else {
			r.Status = StatusRejected
			p.Rejected++
		}
		p.Rows = append(p.Rows, r)
	}
	return p, nil
}

// storable reports whether Postgres will take s as text.
func storable(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func isBlank(cells []string) bool {
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

func normalizeHeader(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '_' || r == '-'
	}), " ")
}

func normalizeColumnMap(m map[string]string) (map[string]string, error) {
	out := map[string]string{}
	used := map[string]string{}
	for field, header := range m {
		if _, ok := aliases[field]; !ok {
			return nil, fmt.Errorf("%w: unknown field %q (want %s)", ErrColumnMap, field, strings.Join(fields, ", "))
		}
		n := normalizeHeader(header)
		if n == "" {
			// The user says the file has no description column. Code and
			// title are required, so "no column" for them means nothing
			// was matched by hand.
			if field == FieldDescription {
				out[field] = ""
			}
			continue
		}
		if other, dup := used[n]; dup {
			return nil, fmt.Errorf("%w: column %q is matched to both %s and %s", ErrColumnMap, header, other, field)
		}
		used[n] = field
		out[field] = n
	}
	return out, nil
}

// matchColumns returns field -> column index for one candidate header row.
// Explicit matches claim their columns first.
func matchColumns(cells []string, wanted map[string]string) map[string]int {
	index := map[string]int{}
	for i, c := range cells {
		n := normalizeHeader(c)
		if _, seen := index[n]; n != "" && !seen {
			index[n] = i
		}
	}
	cols := map[string]int{}
	taken := map[int]bool{}
	for field, header := range wanted {
		if i, ok := index[header]; ok {
			cols[field], taken[i] = i, true
		}
	}
	for _, field := range fields {
		if _, explicit := wanted[field]; explicit {
			continue
		}
		for _, a := range aliases[field] {
			if i, ok := index[a]; ok && !taken[i] {
				cols[field], taken[i] = i, true
				break
			}
		}
	}
	return cols
}

// findHeader picks the header row: the first near the top with a code and a
// title column (and every hand-matched column), else the first row, so the
// user can match its columns by hand.
func findHeader(content []line, wanted map[string]string) (int, map[string]int, error) {
	complete := func(cols map[string]int) bool {
		for field, header := range wanted {
			if _, ok := cols[field]; !ok && header != "" {
				return false
			}
		}
		_, code := cols[FieldCode]
		_, title := cols[FieldTitle]
		return code && title
	}
	for i := 0; i < len(content) && i < headerScanRows; i++ {
		if cols := matchColumns(content[i].cells, wanted); complete(cols) {
			return i, cols, nil
		}
	}
	cols := matchColumns(content[0].cells, wanted)
	for field, header := range wanted {
		if _, ok := cols[field]; !ok && header != "" {
			return 0, nil, fmt.Errorf("%w: the file has no column %q for %s", ErrColumnMap, wanted[field], field)
		}
	}
	return 0, cols, nil
}

func readCSV(raw []byte) ([]line, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\ufeff"))))
	r.FieldsPerRecord = -1
	var out []line
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		if len(out) >= MaxRows {
			return nil, ErrTooManyRows
		}
		if len(rec) > MaxColumns {
			return nil, ErrTooManyColumns
		}
		n, _ := r.FieldPos(0)
		out = append(out, line{n: n, cells: rec})
	}
}

func readXLSX(raw []byte) ([]line, []string, error) {
	lim := xlsxbound.Limits{
		MaxDecompressedBytes: maxUnzipBytes,
		MaxXMLPartBytes:      maxUnzipXMLBytes,
		MaxRows:              MaxRows,
		MaxColumns:           MaxColumns,
	}
	fail := func(err error) error {
		switch {
		case errors.Is(err, xlsxbound.ErrDecompressedTooLarge):
			return ErrWorkbookTooLarge
		case errors.Is(err, xlsxbound.ErrTooManyRows):
			return ErrTooManyRows
		case errors.Is(err, xlsxbound.ErrTooManyColumns):
			return ErrTooManyColumns
		default:
			return fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
	}
	f, err := xlsxbound.Open(raw, lim)
	if err != nil {
		return nil, nil, fail(err)
	}
	defer func() { _ = f.Close() }()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, nil, ErrEmptyFile
	}
	rows, err := xlsxbound.ReadRows(f, sheets[0], lim)
	if err != nil {
		return nil, nil, fail(err)
	}
	out := make([]line, len(rows))
	for i, cells := range rows {
		out[i] = line{n: i + 1, cells: cells}
	}
	return out, append([]string{}, sheets[1:]...), nil
}
