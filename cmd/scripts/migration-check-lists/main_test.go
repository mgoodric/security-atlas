package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mig(base, up string, down ...string) migration {
	m := migration{base: base, up: up}
	if len(down) > 0 {
		m.down, m.hasDown = down[0], true
	}
	return m
}

func list(values string) string {
	return `ALTER TABLE me_audit_log
    DROP CONSTRAINT IF EXISTS me_audit_log_action_check;
ALTER TABLE me_audit_log
    ADD CONSTRAINT me_audit_log_action_check
    CHECK (action IN (` + values + `));`
}

const (
	oldList = `'profile.update', 'metric_target_set'`
	invites = `'local_invite_create', 'local_invite_reissue', 'local_invite_cancel', 'local_invite_accept', 'tenant_local_invites_update'`
)

var (
	base = mig("1_base", `CREATE TABLE me_audit_log (
    id UUID PRIMARY KEY,
    action TEXT NOT NULL,
    CONSTRAINT me_audit_log_action_check CHECK (action IN (`+oldList+`))
);`)
	inviteMigration = mig("2_local_invites", list(oldList+", "+invites), list(oldList))
)

func mustRun(t *testing.T, exceptions map[allow]bool, ms ...migration) []string {
	t.Helper()
	problems, err := run(ms, exceptions)
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

func wantProblem(t *testing.T, problems []string, parts ...string) {
	t.Helper()
	if len(problems) != 1 {
		t.Fatalf("want 1 problem, got %d: %v", len(problems), problems)
	}
	for _, p := range parts {
		if !strings.Contains(problems[0], p) {
			t.Errorf("problem lacks %q:\n%s", p, problems[0])
		}
	}
}

func wantClean(t *testing.T, problems []string) {
	t.Helper()
	if len(problems) != 0 {
		t.Fatalf("want no problem, got %v", problems)
	}
}

// PR #3252 restated the list it started from, without the five invite
// actions #3240 had added in the meantime.
func TestStaleListDropsAnotherChangesValues(t *testing.T) {
	stale := mig("3_stale", list(oldList+`, 'policy_discard'`), list(oldList+", "+invites))
	wantProblem(t, mustRun(t, nil, base, inviteMigration, stale),
		"3_stale.sql", "me_audit_log_action_check",
		"'local_invite_accept', 'local_invite_cancel', 'local_invite_create', 'local_invite_reissue', 'tenant_local_invites_update'",
		"newest earlier definition: 2_local_invites.sql")

	good := mig("3_good", list(oldList+", "+invites+`, 'policy_discard'`), list(oldList+", "+invites))
	wantClean(t, mustRun(t, nil, base, inviteMigration, good))
}

func TestDownIsComparedWithTheStateBeforeItsUp(t *testing.T) {
	up := list(oldList + ", " + invites + `, 'policy_discard'`)
	// A down that returns to the list without the invite actions.
	wantProblem(t, mustRun(t, nil, base, inviteMigration, mig("3_new", up, list(oldList))),
		"3_new.down.sql", "'local_invite_create'")
}

func TestDropThenReAddInALaterMigration(t *testing.T) {
	drop := mig("3_drop", `ALTER TABLE me_audit_log DROP CONSTRAINT me_audit_log_action_check;`)
	add := mig("4_add", list(oldList))
	wantProblem(t, mustRun(t, nil, base, inviteMigration, drop, add), "4_add.sql")
}

func TestMarker(t *testing.T) {
	removal := func(marker string) migration {
		return mig("2_remove", marker+"\n"+list(`'profile.update'`))
	}
	wantClean(t, mustRun(t, nil, base, removal("-- removes-check-values me_audit_log_action_check: 'metric_target_set'")))

	// Naming another constraint does not permit it, and is itself reported.
	p := mustRun(t, nil, base, removal("-- removes-check-values other_check: 'metric_target_set'"))
	if len(p) != 2 {
		t.Fatalf("want the drop and the unused marker, got %v", p)
	}
	// Naming a value that is not removed is reported.
	wantProblem(t, mustRun(t, nil, base, removal("-- removes-check-values me_audit_log_action_check: 'metric_target_set', 'profile.update'")),
		"'profile.update'", "does not remove it")

	if _, err := run([]migration{removal("-- removes-check-values me_audit_log_action_check")}, nil); err == nil {
		t.Error("a marker without values must be an error")
	}
}

func TestExceptions(t *testing.T) {
	removal := mig("2_remove", list(`'profile.update'`))
	ex, err := parseExceptions("# c\n2_remove.sql me_audit_log_action_check: 'metric_target_set'\n")
	if err != nil {
		t.Fatal(err)
	}
	wantClean(t, mustRun(t, ex, base, removal))

	stale, err := parseExceptions("2_remove.sql me_audit_log_action_check: 'never_there'")
	if err != nil {
		t.Fatal(err)
	}
	p := mustRun(t, stale, base, mig("2_remove", list(oldList)))
	wantProblem(t, p, "delete that entry")

	if _, err := parseExceptions("2_remove.sql 'x'"); err == nil {
		t.Error("a line without a constraint must be an error")
	}
}

// Postgres names an unnamed CHECK; a later migration redefines it by that
// name.
func TestAutoNamedChecks(t *testing.T) {
	s := schema{}
	_, _, err := s.apply(`
CREATE TABLE IF NOT EXISTS public.t (
    kind TEXT NOT NULL CHECK (kind IN ('a', 'b')),
    lo INT, hi INT CHECK (hi > lo),
    CHECK (kind <> ''),
    CHECK (lo >= 0 AND hi >= 0)
);
ALTER TABLE t ADD COLUMN IF NOT EXISTS mode TEXT CHECK (mode IN ('x'));`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for n := range s["t"].checks {
		got = append(got, n)
	}
	slices.Sort(got)
	want := []string{"t_check", "t_check1", "t_kind_check", "t_kind_check1", "t_mode_check"}
	if !slices.Equal(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	long := strings.Repeat("a", 40)
	if n := objectName(long, long, "check"); len(n) != 63 {
		t.Errorf("objectName length = %d", len(n))
	}

	wantProblem(t, mustRun(t, nil,
		mig("1", `CREATE TABLE t (kind TEXT CHECK (kind IN ('a', 'b')));`),
		mig("2", `ALTER TABLE t DROP CONSTRAINT t_kind_check, ADD CONSTRAINT t_kind_check CHECK (kind = ANY (ARRAY['a'::text]));`)),
		"t_kind_check", "without 'b'")
}

func TestRewritesThatKeepEveryValue(t *testing.T) {
	wantClean(t, mustRun(t, nil,
		mig("1", `CREATE TABLE t (s TEXT, n INT, CONSTRAINT c CHECK (s IN ('a', 'b') AND n IN (1, 2) AND s ~ '^x' AND length(s) < 9));`),
		mig("2", `ALTER TABLE t ADD CONSTRAINT c CHECK ((s = 'a' OR s = 'b') AND n = ANY (ARRAY[1, 2]) AND s ~ '^y' AND length(s) < 10);`)))
}

func TestNegativeNumbers(t *testing.T) {
	wantProblem(t, mustRun(t, nil,
		mig("1", `CREATE TABLE t (n INT CONSTRAINT c CHECK (n IN (-1, 1)));`),
		mig("2", `ALTER TABLE t DROP CONSTRAINT c, ADD CONSTRAINT c CHECK (n IN (1));`)),
		"without '-1'")
}

func TestDoBlocksCommentsAndStrings(t *testing.T) {
	up := `-- this doesn't parse as SQL: ALTER TABLE t ADD CONSTRAINT c CHECK (s IN ('z'));
/* nor /* does */ this: CHECK ( */
CREATE POLICY p ON t FOR INSERT WITH CHECK (s = 'q');
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1) THEN
        ALTER TABLE t ADD CONSTRAINT c CHECK (s IN (E'a', 'it''s'));
        EXECUTE format('CREATE POLICY p ON %I WITH CHECK (true)', 't');
        RAISE EXCEPTION 'don''t';
    END IF;
END
$$;`
	s := schema{}
	defs, _, err := s.apply("CREATE TABLE t (s TEXT);\n" + up)
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 1 || !defs[0].def.List["it's"] || !defs[0].def.List["a"] {
		t.Fatalf("defs = %+v", defs)
	}
}

func TestUnreadableFormsAreErrors(t *testing.T) {
	for name, sql := range map[string]string{
		"dynamic":           `DO $$ BEGIN EXECUTE format('ALTER TABLE %I ADD CONSTRAINT c CHECK (s IN (%L))', 't', 'a'); END $$;`,
		"dynamic body":      `DO $$ BEGIN EXECUTE $q$ALTER TABLE t ADD CHECK (s = 'a')$q$; END $$;`,
		"rename table":      `ALTER TABLE t RENAME TO u;`,
		"rename constraint": `ALTER TABLE t RENAME CONSTRAINT a TO b;`,
		"domain":            `CREATE DOMAIN d AS TEXT CHECK (VALUE IN ('a'));`,
		"like":              `CREATE TABLE u (LIKE t INCLUDING ALL);`,
		"unterminated":      `SELECT 'a`,
		"array string":      `CREATE TABLE u (s TEXT CHECK (s = ANY ('{a,b}'::text[])));`,
	} {
		if _, err := run([]migration{mig("1", sql)}, nil); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// A PR whose list was copied before another PR landed, checked against main
// as it is now: the tree does not even hold main's newer migration.
func TestBaseRefMigrationTheTreeLacks(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "sql")
	sh := func(args ...string) {
		t.Helper()
		args = append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sh("init", "-q", "-b", "main")
	write(filepath.Join(dir, "10_base.sql"), base.up)
	sh("add", "sql")
	sh("commit", "-qm", "base")
	sh("checkout", "-qb", "pr")
	// Timestamped before main's migration: order comes from the base ref.
	write(filepath.Join(dir, "15_stale.sql"), list(oldList+`, 'policy_discard'`))
	sh("add", "sql")
	sh("commit", "-qm", "pr")
	sh("checkout", "-q", "main")
	write(filepath.Join(dir, "20_local_invites.sql"), inviteMigration.up)
	sh("add", "sql")
	sh("commit", "-qm", "invites")
	sh("checkout", "-q", "pr")

	exceptions := filepath.Join(repo, "exceptions.txt")
	write(exceptions, "")

	problems, _, err := check(dir, exceptions, "")
	if err != nil {
		t.Fatal(err)
	}
	wantClean(t, problems)

	problems, _, err = check(dir, exceptions, "main")
	if err != nil {
		t.Fatal(err)
	}
	wantProblem(t, problems, "15_stale.sql", "'tenant_local_invites_update'", "20_local_invites.sql")

	if _, _, err := check(dir, exceptions, "no-such-ref"); err == nil {
		t.Error("an unreadable base ref must be an error")
	}
}
