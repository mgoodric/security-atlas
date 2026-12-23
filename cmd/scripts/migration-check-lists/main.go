// Command migration-check-lists fails when a migration re-creates a CHECK
// constraint without a value the newest earlier definition had (#3265).
//
// A migration that changes a CHECK list restates the whole list, so two
// branches that start from the same old list undo each other. The check
// reads every file under migrations/sql/ in filename order:
//
//   - an up file is compared with the newest earlier definition of each
//     constraint it creates;
//   - a down file is compared with the definition before its up file.
//
// It parses the SQL and needs no database. Every CHECK in the migrations is
// plain SQL, so parsing is reliable enough; SQL built from a string that
// would write a CHECK is an error here, not a silent pass. See
// docs/audit-log/3265-migration-check-lists-decisions.md for the one-off
// comparison with Postgres.
//
// A value is "in a list" when it is in IN (...) or ARRAY[...], or is a string
// compared with `=`; it is "kept" when it appears anywhere in the new definition, so
// a value moved between branches of a compound CHECK is not seen.
//
// A removal that is meant says so in the migration that makes it:
//
//	-- removes-check-values <constraint>: 'a', 'b'
//
// Removals already on main are listed in exceptions.txt beside this file.
//
// With MIGRATIONS_BASE_REF set (CI passes main's tip, fetched when the job
// runs), main's migrations are read first, including any the tree lacks,
// and the tree's new files after them: a PR whose list was copied before
// another PR landed fails when the job is re-run. Like
// check-migration-timestamps.sh, it cannot fail a run that already passed.
//
// Exit codes: 0 no value dropped; 1 one was; 2 the check could not run.
//
// Run from the repo root:
//
//	go run ./cmd/scripts/migration-check-lists
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	dir := flag.String("dir", "migrations/sql", "migrations directory")
	exceptions := flag.String("exceptions", "cmd/scripts/migration-check-lists/exceptions.txt", "permitted removals")
	baseRef := flag.String("base", os.Getenv("MIGRATIONS_BASE_REF"), "git revision to read as main")
	flag.Parse()

	problems, count, err := check(*dir, *exceptions, *baseRef)
	if err != nil {
		fmt.Fprintln(os.Stderr, "migration-check-lists:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "migration-check-lists:", p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
	fmt.Printf("migration-check-lists: OK (%d migrations)\n", count)
}

func check(dir, exceptionsPath, baseRef string) ([]string, int, error) {
	text, err := os.ReadFile(exceptionsPath)
	if err != nil {
		return nil, 0, err
	}
	exceptions, err := parseExceptions(string(text))
	if err != nil {
		return nil, 0, err
	}
	migrations, err := load(dir, baseRef)
	if err != nil {
		return nil, 0, err
	}
	problems, err := run(migrations, exceptions)
	return problems, len(migrations), err
}

func git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

// load reads the migrations in apply order: the base revision's first, then
// the ones only the tree has.
func load(dir, baseRef string) ([]migration, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		files[filepath.Base(p)] = string(b)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no migrations in %s", dir)
	}

	inBase := map[string]bool{}
	if baseRef != "" {
		list, err := git(dir, "ls-tree", "--name-only", baseRef, "--", ".")
		if err != nil {
			return nil, fmt.Errorf("base ref not readable: %w", err)
		}
		for _, f := range strings.Fields(list) {
			if !strings.HasSuffix(f, ".sql") {
				continue
			}
			inBase[f] = true
			if _, ok := files[f]; !ok {
				if files[f], err = git(dir, "show", baseRef+":./"+f); err != nil {
					return nil, err
				}
			}
		}
	}

	var ups []string
	for f := range files {
		if !strings.HasSuffix(f, ".down.sql") {
			ups = append(ups, f)
		}
	}
	slices.SortFunc(ups, func(a, b string) int {
		if inBase[a] != inBase[b] && baseRef != "" {
			if inBase[a] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})

	var out []migration
	for _, f := range ups {
		base := strings.TrimSuffix(f, ".sql")
		down, ok := files[base+".down.sql"]
		out = append(out, migration{base: base, up: files[f], down: down, hasDown: ok})
	}
	return out, nil
}
