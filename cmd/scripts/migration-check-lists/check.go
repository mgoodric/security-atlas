package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// migration is one up file and its down file, if it has one.
type migration struct {
	base     string // filename without .sql
	up, down string
	hasDown  bool
}

type remembered struct {
	def  checkDef
	file string
}

// allow is one permitted removal: a marker comment or an exceptions line.
type allow struct{ file, constraint, value string }

var (
	reMarker = regexp.MustCompile(`^\s*removes-check-values\s+([^\s:]+)\s*:(.*)$`)
	reValue  = regexp.MustCompile(`'((?:[^']|'')*)'|(-?[0-9]+(?:\.[0-9]+)?)`)
)

const markerPrefix = "removes-check-values"

func parseValues(s string) []string {
	var out []string
	for _, m := range reValue.FindAllStringSubmatch(s, -1) {
		if m[2] != "" {
			out = append(out, m[2])
		} else {
			out = append(out, strings.ReplaceAll(m[1], "''", "'"))
		}
	}
	return out
}

func markers(file string, comments []string) (map[allow]bool, error) {
	out := map[allow]bool{}
	for _, c := range comments {
		if !strings.HasPrefix(strings.TrimSpace(c), markerPrefix) {
			continue
		}
		m := reMarker.FindStringSubmatch(c)
		if m == nil || len(parseValues(m[2])) == 0 {
			return nil, fmt.Errorf("%s: malformed marker %q; want `-- %s <constraint>: 'a', 'b'`", file, "--"+c, markerPrefix)
		}
		for _, v := range parseValues(m[2]) {
			out[allow{file, m[1], v}] = false
		}
	}
	return out, nil
}

// parseExceptions reads `<file> <constraint>: 'a', 'b'` lines.
func parseExceptions(text string) (map[allow]bool, error) {
	out := map[allow]bool{}
	for i, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		head, list, ok := strings.Cut(line, ":")
		f := strings.Fields(head)
		if !ok || len(f) != 2 || len(parseValues(list)) == 0 {
			return nil, fmt.Errorf("exceptions line %d: want `<file> <constraint>: 'a', 'b'`", i+1)
		}
		for _, v := range parseValues(list) {
			out[allow{f[0], f[1], v}] = false
		}
	}
	return out, nil
}

// checker holds the newest definition of every CHECK seen so far. A bare
// DROP does not erase one, so dropping in one migration and re-adding a
// shorter list in a later one is still caught.
type checker struct {
	exceptions map[allow]bool // value: used
	problems   []string
}

// run replays the migrations in order and returns what is wrong with them.
func run(migrations []migration, exceptions map[allow]bool) ([]string, error) {
	c := &checker{exceptions: exceptions}
	live := schema{}
	newest := map[key]remembered{}
	for _, m := range migrations {
		before := maps.Clone(newest)

		file := m.base + ".sql"
		up, comments, err := live.apply(m.up)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if err := carry(newest, up.renames); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		last := lastDefs(up.defs)
		if err := c.compare(file, comments, last, newest); err != nil {
			return nil, err
		}
		for k, d := range last {
			newest[k] = remembered{d, file}
		}

		if !m.hasDown {
			continue
		}
		// A down file returns to the state before its up.
		file = m.base + ".down.sql"
		down, comments, err := live.clone().apply(m.down)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		// Not carried: before already uses the names from before the up.
		if err := c.compare(file, comments, lastDefs(down.defs), before); err != nil {
			return nil, err
		}
	}
	for a, used := range c.exceptions {
		if !used && slices.ContainsFunc(migrations, func(m migration) bool { return strings.HasPrefix(a.file, m.base+".") }) {
			c.problems = append(c.problems, fmt.Sprintf("exceptions list: %s no longer removes '%s' from %s; delete that entry", a.file, a.value, a.constraint))
		}
	}
	slices.Sort(c.problems)
	return c.problems, nil
}

// carry copies a renamed table's history to its new name. The old name keeps
// its own, so a new table under it is still compared. A new name that already
// has history is refused: the two cannot be merged safely.
func carry(newest map[key]remembered, renames []rename) error {
	for _, r := range renames {
		for k := range newest {
			if k.table == r.to {
				return fmt.Errorf("table %s: RENAME TO %s is not supported by this check; an earlier migration has a CHECK under that name. Use a name no migration has used", r.from, r.to)
			}
		}
		for k, v := range maps.Clone(newest) {
			if k.table == r.from {
				newest[key{r.to, k.name}] = v
			}
		}
	}
	return nil
}

func lastDefs(defs []defined) map[key]checkDef {
	out := map[key]checkDef{}
	for _, d := range defs {
		out[d.key] = d.def
	}
	return out
}

func (c *checker) compare(file string, comments []string, now map[key]checkDef, earlier map[key]remembered) error {
	marked, err := markers(file, comments)
	if err != nil {
		return err
	}
	for k, def := range now {
		prev, ok := earlier[k]
		if !ok {
			continue
		}
		var missing []string
		for v := range prev.def.List {
			if def.All[v] {
				continue
			}
			a := allow{file, k.name, v}
			if _, ok := marked[a]; ok {
				marked[a] = true
			} else if _, ok := c.exceptions[a]; ok {
				c.exceptions[a] = true
			} else {
				missing = append(missing, "'"+strings.ReplaceAll(v, "'", "''")+"'")
			}
		}
		if len(missing) == 0 {
			continue
		}
		slices.Sort(missing)
		c.problems = append(c.problems, fmt.Sprintf(
			"%s: constraint %s is re-created without %s (newest earlier definition: %s).\n"+
				"    Start from that list. If the removal is intended, add this line to %s:\n"+
				"    -- %s %s: %s\n"+
				"    If %s is already on main, do not edit it: see \"Changing a CHECK list\" in migrations/README.md.",
			file, k, strings.Join(missing, ", "), prev.file, file, markerPrefix, k.name, strings.Join(missing, ", "), file))
	}
	for a, used := range marked {
		if !used {
			c.problems = append(c.problems, fmt.Sprintf("%s: marker says '%s' is removed from %s, but this file does not remove it; correct or delete the marker", file, a.value, a.constraint))
		}
	}
	return nil
}
