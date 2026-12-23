package main

import (
	"fmt"
	"strings"
)

type kind int

const (
	word   kind = iota // unquoted identifier or keyword, lower-cased
	quoted             // "identifier"
	str                // '...' or E'...', unescaped
	dollar             // $tag$...$tag$ body
	number
	punct // ( ) [ ] , ; . :: and operators
)

type token struct {
	kind kind
	text string
}

func (t token) is(s string) bool { return (t.kind == word || t.kind == punct) && t.text == s }

func (t token) ident() bool { return t.kind == word || t.kind == quoted }

// lex splits SQL into tokens. Comments are not tokens; the text of each
// line comment is returned separately, for the removal marker.
func lex(sql string) (toks []token, comments []string, err error) {
	i, n := 0, len(sql)
	for i < n {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case strings.HasPrefix(sql[i:], "--"):
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				end = n - i
			}
			comments = append(comments, sql[i+2:i+end])
			i += end
		case strings.HasPrefix(sql[i:], "/*"):
			depth, j := 1, i+2
			for j < n && depth > 0 {
				switch {
				case strings.HasPrefix(sql[j:], "/*"):
					depth, j = depth+1, j+2
				case strings.HasPrefix(sql[j:], "*/"):
					depth, j = depth-1, j+2
				default:
					j++
				}
			}
			if depth > 0 {
				return nil, nil, fmt.Errorf("unterminated block comment")
			}
			i = j
		case c == '\'':
			s, next, err := quotedRun(sql, i, '\'', false)
			if err != nil {
				return nil, nil, err
			}
			toks, i = append(toks, token{str, s}), next
		case (c == 'e' || c == 'E') && i+1 < n && sql[i+1] == '\'':
			s, next, err := quotedRun(sql, i+1, '\'', true)
			if err != nil {
				return nil, nil, err
			}
			toks, i = append(toks, token{str, s}), next
		case c == '"':
			s, next, err := quotedRun(sql, i, '"', false)
			if err != nil {
				return nil, nil, err
			}
			toks, i = append(toks, token{quoted, s}), next
		case c == '$' && dollarTag(sql[i:]) != "":
			tag := dollarTag(sql[i:])
			end := strings.Index(sql[i+len(tag):], tag)
			if end < 0 {
				return nil, nil, fmt.Errorf("unterminated %s string", tag)
			}
			toks = append(toks, token{dollar, sql[i+len(tag) : i+len(tag)+end]})
			i += 2*len(tag) + end
		case isDigit(c):
			j := i
			for j < n && (isDigit(sql[j]) || sql[j] == '.') {
				j++
			}
			toks, i = append(toks, token{number, sql[i:j]}), j
		case isWordByte(c):
			j := i
			for j < n && (isWordByte(sql[j]) || isDigit(sql[j]) || sql[j] == '$') {
				j++
			}
			toks, i = append(toks, token{word, strings.ToLower(sql[i:j])}), j
		default:
			op := sql[i : i+1]
			if i+1 < n {
				switch two := sql[i : i+2]; two {
				case "::", "<=", ">=", "<>", "!=", "~~", "!~", "||", "->", ":=":
					op = two
				}
			}
			toks, i = append(toks, token{punct, op}), i+len(op)
		}
	}
	return toks, comments, nil
}

// quotedRun reads a quoted run starting at sql[i] (the quote). A doubled
// quote is one quote; with escapes, so is a backslashed one.
func quotedRun(sql string, i int, q byte, escapes bool) (string, int, error) {
	var b strings.Builder
	for j := i + 1; j < len(sql); j++ {
		switch {
		case escapes && sql[j] == '\\' && j+1 < len(sql):
			j++
			b.WriteByte(sql[j])
		case sql[j] != q:
			b.WriteByte(sql[j])
		case j+1 < len(sql) && sql[j+1] == q:
			j++
			b.WriteByte(q)
		default:
			return b.String(), j + 1, nil
		}
	}
	return "", 0, fmt.Errorf("unterminated %c quote", q)
}

// dollarTag returns the $tag$ opening s, or "" ($1 is a parameter).
func dollarTag(s string) string {
	for j := 1; j < len(s); j++ {
		switch {
		case s[j] == '$':
			return s[:j+1]
		case !isWordByte(s[j]) && (j == 1 || !isDigit(s[j])):
			return ""
		}
	}
	return ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || (c|0x20 >= 'a' && c|0x20 <= 'z')
}
