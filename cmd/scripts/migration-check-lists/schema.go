package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// checkDef is one CHECK constraint. List holds the values it enumerates
// (IN lists, ARRAY elements, `= 'x'`); All holds those plus every other
// string literal in the expression.
type checkDef struct {
	List, All map[string]bool
	cols      []string
}

type key struct{ table, name string }

func (k key) String() string { return k.name + " on " + k.table }

type table struct {
	cols   map[string]bool
	checks map[string]checkDef
}

// schema is the part of the database that naming and tracking CHECK
// constraints needs: tables, their columns and their CHECKs.
type schema map[string]*table

// defined is a CHECK a migration created.
type defined struct {
	key
	def checkDef
}

// changes is what one migration file did that needs comparing.
type changes struct {
	defs    []defined
	renames []rename
}

type rename struct{ from, to string }

func (s schema) clone() schema {
	out := schema{}
	for n, t := range s {
		out[n] = &table{maps.Clone(t.cols), maps.Clone(t.checks)}
	}
	return out
}

func (s schema) table(name string) *table {
	t := s[name]
	if t == nil {
		t = &table{map[string]bool{}, map[string]checkDef{}}
		s[name] = t
	}
	return t
}

// apply runs one migration's statements against s and returns the CHECKs
// it created, in order, and its table renames, with the file's line comments.
func (s schema) apply(sql string) (changes, []string, error) {
	var out changes
	toks, comments, err := lex(sql)
	if err != nil {
		return out, nil, err
	}
	err = s.statements(toks, &out)
	return out, comments, err
}

func (s schema) statements(toks []token, out *changes) error {
	for _, st := range split(toks, ";") {
		if err := s.statement(st, out); err != nil {
			return err
		}
	}
	return nil
}

func (s schema) statement(st []token, out *changes) error {
	if len(st) > 0 && st[0].is("do") {
		for _, t := range st[1:] {
			if t.kind != dollar && t.kind != str {
				continue
			}
			body, _, err := lex(t.text)
			if err != nil {
				return err
			}
			if err := s.statements(body, out); err != nil {
				return err
			}
		}
		return nil
	}
	// SQL assembled at run time: nothing here can say which constraint it
	// writes, so refuse rather than skip it.
	executes := slices.ContainsFunc(st, func(t token) bool { return t.is("execute") })
	for _, t := range st {
		if (t.kind == str || t.kind == dollar) && dynamicCheck(t.text) {
			return fmt.Errorf("cannot attribute a CHECK built from a string: %.120q; write the ALTER TABLE as plain SQL", t.text)
		}
		if executes && (t.kind == str || t.kind == dollar) && reRenameTable.MatchString(t.text) {
			return fmt.Errorf("cannot follow a table rename built from a string: %.120q; write the ALTER TABLE as plain SQL", t.text)
		}
	}
	// Inside a DO block a statement can follow BEGIN or IF ... THEN, so
	// look for the DDL anywhere in it.
	for i := 0; i+1 < len(st); i++ {
		a, rest := st[i], st[i+1:]
		switch {
		case a.is("alter") && rest[0].is("table"):
			return s.alterTable(rest[1:], out)
		case a.is("drop") && rest[0].is("table"):
			s.dropTable(rest[1:])
			return nil
		case a.is("create"):
			for len(rest) > 1 && (rest[0].is("temp") || rest[0].is("temporary") || rest[0].is("unlogged") || rest[0].is("global") || rest[0].is("local")) {
				rest = rest[1:]
			}
			if rest[0].is("table") {
				return s.createTable(rest[1:], out)
			}
			if rest[0].is("domain") && slices.ContainsFunc(rest, func(t token) bool { return t.is("check") }) {
				return fmt.Errorf("domain CHECK constraints are not supported by this check")
			}
		}
	}
	return nil
}

var (
	reAddCheck    = regexp.MustCompile(`(?i)\badd\s+(constraint|check)\b`)
	reTableDDL    = regexp.MustCompile(`(?i)\b(create|alter)\s+table\b`)
	reCheck       = regexp.MustCompile(`(?i)\bcheck\s*\(`)
	reRenameTable = regexp.MustCompile(`(?i)\balter\s+table\b[^;]*\brename\s+to\b`)
	// WITH is reserved, so this is a row-security policy, never a CHECK
	// constraint.
	rePolicyCheck = regexp.MustCompile(`(?i)\bwith\s+check\s*\(`)
)

func dynamicCheck(s string) bool {
	return reAddCheck.MatchString(s) ||
		(reTableDDL.MatchString(s) && reCheck.MatchString(rePolicyCheck.ReplaceAllString(s, "")))
}

// name reads an optionally schema-qualified name; public is implied.
func name(toks []token) (string, []token) {
	if len(toks) == 0 || !toks[0].ident() {
		return "", toks
	}
	n, rest := toks[0].text, toks[1:]
	if len(rest) > 1 && rest[0].is(".") && rest[1].ident() {
		if n != "public" {
			n += "." + rest[1].text
		} else {
			n = rest[1].text
		}
		rest = rest[2:]
	}
	return n, rest
}

func skip(toks []token, words ...string) []token {
	for len(toks) > 0 && slices.ContainsFunc(words, toks[0].is) {
		toks = toks[1:]
	}
	return toks
}

func (s schema) dropTable(toks []token) {
	for _, part := range split(skip(toks, "if", "exists"), ",") {
		n, _ := name(part)
		delete(s, n)
	}
}

func (s schema) createTable(toks []token, out *changes) error {
	ifNot := len(toks) > 0 && toks[0].is("if")
	n, rest := name(skip(toks, "if", "not", "exists"))
	if n == "" || (ifNot && s[n] != nil) {
		return nil
	}
	s[n] = nil
	t := s.table(n)
	if len(rest) == 0 || !rest[0].is("(") {
		if slices.ContainsFunc(rest, func(x token) bool { return x.is("check") }) {
			return fmt.Errorf("table %s: CHECK in a CREATE TABLE form this check does not read", n)
		}
		return nil
	}
	elements := split(rest[1:closing(rest, 0)], ",")
	for _, el := range elements {
		if len(el) > 0 && el[0].is("like") {
			if err := s.like(n, el[1:], out); err != nil {
				return err
			}
			continue
		}
		if isColumn(el) {
			t.cols[el[0].text] = true
		}
	}
	for _, el := range elements {
		if err := s.checksIn(n, el, out); err != nil {
			return err
		}
	}
	return nil
}

// like is a LIKE element of CREATE TABLE: it copies the source's columns
// and, with INCLUDING CONSTRAINTS or ALL, its CHECKs under the same names.
func (s schema) like(tbl string, toks []token, out *changes) error {
	from, options := name(toks)
	src := s[from]
	if src == nil {
		return fmt.Errorf("table %s: LIKE %s: no earlier migration creates that table", tbl, from)
	}
	with := false
	for i := 0; i+1 < len(options); i++ {
		if o := options[i+1]; o.is("all") || o.is("constraints") {
			if options[i].is("including") {
				with = true
			} else if options[i].is("excluding") {
				with = false
			}
		}
	}
	t := s.table(tbl)
	maps.Copy(t.cols, src.cols)
	if with {
		for _, n := range slices.Sorted(maps.Keys(src.checks)) {
			t.checks[n] = src.checks[n]
			out.defs = append(out.defs, defined{key{tbl, n}, src.checks[n]})
		}
	}
	return nil
}

// renameTable moves a table to its new name. Its CHECKs count as created
// under that name.
func (s schema) renameTable(from string, toks []token, out *changes) {
	t := s[from]
	if t == nil {
		return // IF EXISTS on a missing table does nothing
	}
	to, _ := name(toks)
	if i := strings.LastIndexByte(from, '.'); i >= 0 {
		to = from[:i+1] + to // RENAME TO keeps the schema
	}
	delete(s, from)
	s[to] = t
	for i := range out.defs {
		if out.defs[i].table == from {
			out.defs[i].table = to
		}
	}
	for _, n := range slices.Sorted(maps.Keys(t.checks)) {
		out.defs = append(out.defs, defined{key{to, n}, t.checks[n]})
	}
	out.renames = append(out.renames, rename{from, to})
}

func isColumn(el []token) bool {
	if len(el) == 0 || !el[0].ident() {
		return false
	}
	if el[0].kind == quoted {
		return true
	}
	switch el[0].text {
	case "constraint", "check", "primary", "unique", "foreign", "exclude", "like":
		return false
	}
	return true
}

// checksIn records every CHECK in one column definition or table
// constraint.
func (s schema) checksIn(tbl string, el []token, out *changes) error {
	constraint := ""
	for i := 0; i < len(el); i++ {
		switch {
		case el[i].is("constraint") && i+1 < len(el):
			constraint = el[i+1].text
			i++
		case el[i].is("check") && i+1 < len(el) && el[i+1].is("("):
			end := closing(el, i+1)
			if err := s.addCheck(tbl, constraint, el[i+2:end], out); err != nil {
				return err
			}
			constraint, i = "", end
		case el[i].is("references") || el[i].is("primary") || el[i].is("unique") || el[i].is("foreign"):
			constraint = ""
		}
	}
	return nil
}

func (s schema) addCheck(tbl, constraint string, expr []token, out *changes) error {
	// = ANY ('{a,b}'::text[]) or ANY (string_to_array('a,b', ',')) hides
	// its values inside one string.
	if hidden, ok := hiddenList(expr); ok {
		return fmt.Errorf("table %s: CHECK with an array written as a string %q; write ARRAY[...] or IN (...)", tbl, hidden)
	}
	t := s.table(tbl)
	def := checkDef{List: map[string]bool{}, All: map[string]bool{}}
	values(expr, def)
	for i, x := range expr {
		call := i+1 < len(expr) && expr[i+1].is("(")
		cast := i > 0 && expr[i-1].is("::")
		if x.ident() && t.cols[x.text] && !slices.Contains(def.cols, x.text) && !call && !cast {
			def.cols = append(def.cols, x.text)
		}
	}
	if constraint == "" {
		constraint = s.autoName(tbl, def.cols)
	}
	constraint = truncate(constraint, 63)
	t.checks[constraint] = def
	out.defs = append(out.defs, defined{key{tbl, constraint}, def})
	return nil
}

// hiddenList returns a string inside ANY, SOME or ALL (...) that is not an
// element of an ARRAY[...].
func hiddenList(expr []token) (string, bool) {
	for i := 0; i+1 < len(expr); i++ {
		quantifier := expr[i].is("any") || expr[i].is("some") || expr[i].is("all")
		if !quantifier || !expr[i+1].is("(") {
			continue
		}
		end := closing(expr, i+1)
		for j := i + 2; j < end; j++ {
			switch x := expr[j]; {
			case x.is("array") && j+1 < end && expr[j+1].is("["):
				j = closing(expr, j+1)
			case x.kind == str || x.kind == dollar:
				return x.text, true
			}
		}
	}
	return "", false
}

// autoName is Postgres's ChooseConstraintName for a CHECK: <table>_<col>_check
// when the expression references exactly one column, else <table>_check, with
// a number appended on collision.
func (s schema) autoName(tbl string, cols []string) string {
	rel := tbl[strings.LastIndexByte(tbl, '.')+1:]
	col := ""
	if len(cols) == 1 {
		col = cols[0]
	}
	for n := 0; ; n++ {
		label := "check"
		if n > 0 {
			label = fmt.Sprintf("check%d", n)
		}
		candidate := objectName(rel, col, label)
		if _, taken := s.table(tbl).checks[candidate]; !taken {
			return candidate
		}
	}
}

// objectName is Postgres's makeObjectName: the longer of the two names is
// shortened until the whole fits in 63 bytes.
func objectName(a, b, label string) string {
	room := 63 - len(label) - 1
	if b != "" {
		room--
	}
	la, lb := len(a), len(b)
	for la+lb > room {
		if la > lb {
			la--
		} else {
			lb--
		}
	}
	if b == "" {
		return a[:la] + "_" + label
	}
	return a[:la] + "_" + b[:lb] + "_" + label
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s schema) alterTable(toks []token, out *changes) error {
	tbl, rest := name(skip(toks, "if", "exists", "only"))
	if tbl == "" {
		return nil
	}
	// Before s.table, which would create the source.
	if r := skip(rest, "*"); len(r) > 2 && r[0].is("rename") && r[1].is("to") {
		s.renameTable(tbl, r[2:], out)
		return nil
	}
	t := s.table(tbl)
	for _, a := range split(skip(rest, "*"), ",") {
		if len(a) < 2 {
			continue
		}
		verb, obj := a[0], a[1:]
		switch {
		case verb.is("rename"):
			switch {
			case obj[0].is("constraint"):
				return fmt.Errorf("table %s: RENAME CONSTRAINT is not supported by this check; drop and re-add it with the full list. A new name is not compared with the old one, so copy the newest list yourself", tbl)
			}
			obj = skip(obj, "column")
			if len(obj) > 2 {
				delete(t.cols, obj[0].text)
				t.cols[obj[2].text] = true
			}
		case verb.is("drop"):
			if obj[0].is("constraint") {
				if o := skip(obj[1:], "if", "exists"); len(o) > 0 {
					delete(t.checks, o[0].text)
				}
				continue
			}
			o := skip(obj, "column", "if", "exists")
			if len(o) == 0 || obj[0].is("default") || obj[0].is("not") {
				continue
			}
			delete(t.cols, o[0].text)
			for n, c := range t.checks {
				if slices.Contains(c.cols, o[0].text) {
					delete(t.checks, n)
				}
			}
		case verb.is("add"):
			switch {
			case obj[0].is("constraint") || obj[0].is("check"):
				if err := s.checksIn(tbl, obj, out); err != nil {
					return err
				}
			case obj[0].is("primary") || obj[0].is("unique") || obj[0].is("foreign") || obj[0].is("exclude"):
			default:
				o := skip(obj, "column")
				ifNot := len(o) > 0 && o[0].is("if")
				o = skip(o, "if", "not", "exists")
				if len(o) == 0 || (ifNot && t.cols[o[0].text]) {
					continue
				}
				t.cols[o[0].text] = true
				if err := s.checksIn(tbl, o, out); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// values collects the literals of a CHECK expression into def.
func values(expr []token, def checkDef) {
	inList := 0     // depth of the enclosing IN (...) or ARRAY[...]
	var open []bool // per open bracket: does it start a list?
	for i, t := range expr {
		switch {
		case t.is("(") || t.is("["):
			list := i > 0 && ((t.is("(") && expr[i-1].is("in")) || (t.is("[") && expr[i-1].is("array")))
			open = append(open, list)
			if list {
				inList++
			}
		case (t.is(")") || t.is("]")) && len(open) > 0:
			if open[len(open)-1] {
				inList--
			}
			open = open[:len(open)-1]
		case t.kind == str:
			def.All[t.text] = true
			if inList > 0 || (i > 0 && expr[i-1].is("=")) || (i+1 < len(expr) && expr[i+1].is("=")) {
				def.List[t.text] = true
			}
		case t.kind == number && inList > 0:
			v := t.text
			if i > 1 && expr[i-1].is("-") && (expr[i-2].is("(") || expr[i-2].is("[") || expr[i-2].is(",")) {
				v = "-" + v
			}
			def.All[v], def.List[v] = true, true
		}
	}
}

// split cuts toks at sep, ignoring separators inside brackets.
func split(toks []token, sep string) [][]token {
	var out [][]token
	depth, start := 0, 0
	for i, t := range toks {
		switch {
		case t.is("(") || t.is("["):
			depth++
		case t.is(")") || t.is("]"):
			depth--
		case t.is(sep) && depth == 0:
			out, start = append(out, toks[start:i]), i+1
		}
	}
	return append(out, toks[start:])
}

// closing returns the index of the bracket closing the one at toks[i].
func closing(toks []token, i int) int {
	depth := 0
	for j := i; j < len(toks); j++ {
		switch {
		case toks[j].is("(") || toks[j].is("["):
			depth++
		case toks[j].is(")") || toks[j].is("]"):
			if depth--; depth == 0 {
				return j
			}
		}
	}
	return len(toks)
}
