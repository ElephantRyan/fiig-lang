package sql

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fiig-lang/compiler/checker"
	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/runtime"
	"fiig-lang/compiler/syntax"
	"fiig-lang/tooling/schemacheck"
)

// ADR 0131: queries are prepared against the schema the migrations make, in a
// real SQLite database.

func schemaRoot(t *testing.T, migrations map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range migrations {
		p := filepath.Join(root, "migrations", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func queriesOf(t *testing.T, sqls ...string) []schemacheck.Query {
	t.Helper()
	var files []*syntax.File
	var paths []string
	for i, q := range sqls {
		f, errs := parser.Parse("gateway g" + string(rune('a'+i)) + "() -> int\n    requires Database\n{\n    return Database.execute(\"" + q + "\");\n}")
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		files = append(files, f)
		paths = append(paths, "src/G"+string(rune('a'+i))+".fiig")
	}
	return schemacheck.Queries(files, paths)
}

func TestACheckFindsWhatTheSchemaLacks(t *testing.T) {
	root := schemaRoot(t, map[string]string{
		"0001_accounts.sql": "CREATE TABLE account (id TEXT PRIMARY KEY, name TEXT NOT NULL)",
		"0002_seen.sql":     "ALTER TABLE account ADD COLUMN seen_at INTEGER",
	})
	res, err := schemacheck.Check(context.Background(), root, nil, queriesOf(t,
		"SELECT id, name, seen_at FROM account WHERE id = ?",
		"INSERT INTO account (id, name) VALUES (?, ?)",
		"SELECT id, nmae FROM account",
		"DELETE FROM accounts WHERE id = ?",
		"UPDATE account SET seen_at = ? WHERE id = ?",
	), runtime.FactoryRegistry{"sql": Factory})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %v, want the misspelt column and table", res.Diagnostics)
	}
	var all []string
	for _, d := range res.Diagnostics {
		all = append(all, d.String())
	}
	got := strings.Join(all, "\n")
	for _, want := range []string{"[Q4]", "no such column: nmae", "no such table: accounts", "src/Gc.fiig", "src/Gd.fiig"} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics = %s\nwant one containing %q", got, want)
		}
	}
	if res.Note != "" {
		t.Errorf("note = %q", res.Note)
	}
}

// SQL SQLite can't prepare is counted, not reported: it may be Postgres's.
func TestAQuerySQLiteCannotPrepareIsNotAnError(t *testing.T) {
	root := schemaRoot(t, map[string]string{"0001_init.sql": "CREATE TABLE t (id INTEGER PRIMARY KEY)"})
	res, err := schemacheck.Check(context.Background(), root, nil, queriesOf(t,
		"SELECT id FROM t",
		"SELECT id FROM t WHERE id = ANY(?)::int[] FOR UPDATE SKIP LOCKED",
	), runtime.FactoryRegistry{"sql": Factory})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 0 || !strings.Contains(res.Note, "1 of 2 queries use SQL that SQLite can't prepare") {
		t.Errorf("diagnostics = %v, note = %q", res.Diagnostics, res.Note)
	}
}

// With no migrations there is no schema in files, and nothing is flagged.
func TestAProgramWithoutMigrationsIsNotChecked(t *testing.T) {
	res, err := schemacheck.Check(context.Background(), t.TempDir(), nil, queriesOf(t, "SELECT id FROM anything"), runtime.FactoryRegistry{"sql": Factory})
	if err != nil || len(res.Diagnostics) != 0 || !strings.Contains(res.Note, "has no migrations") {
		t.Errorf("res = %+v, err = %v", res, err)
	}
}

// Migrations SQLite can't run (Postgres-only) leave the queries unchecked.
func TestMigrationsSQLiteCannotRunLeaveTheQueriesUnchecked(t *testing.T) {
	root := schemaRoot(t, map[string]string{"0001_init.sql": "CREATE TABLE t (id UUID PRIMARY KEY DEFAULT gen_random_uuid()); CREATE EXTENSION pgcrypto"})
	res, err := schemacheck.Check(context.Background(), root, nil, queriesOf(t, "SELECT id FROM t"), runtime.FactoryRegistry{"sql": Factory})
	if err != nil || len(res.Diagnostics) != 0 || !strings.Contains(res.Note, "the migrations don't apply to SQLite") {
		t.Errorf("res = %+v, err = %v", res, err)
	}
}

// ADR 0158: a query that splices an enum's header field is prepared once
// for each text it can be, so a misspelt column in one variant is found.
func TestEachTextAnEnumSpliceMakesIsPrepared(t *testing.T) {
	root := schemaRoot(t, map[string]string{
		"0001_accounts.sql": "CREATE TABLE account (id TEXT PRIMARY KEY, name TEXT NOT NULL)",
	})
	src := map[string]string{
		"src/AccountSort.fiig": "enum AccountSort(sql: string) {\n    ByName(sql: \"lower(name)\"),\n    ByAge(sql: \"created_at\")\n}\n",
		"src/Ids.fiig":         "gateway ids(sort: AccountSort) -> int\n    requires Database\n{\n    return Database.execute(\"DELETE FROM account WHERE id IN (SELECT id FROM account ORDER BY ${sort.sql} LIMIT 1)\");\n}\n",
	}
	diags, checked := checker.CheckSources(src, nil, "", nil)
	if len(diags) != 0 {
		t.Fatalf("check: %v", diags)
	}
	var files []*syntax.File
	var paths []string
	for _, p := range []string{"src/AccountSort.fiig", "src/Ids.fiig"} {
		files = append(files, checked[p].File)
		paths = append(paths, p)
	}
	queries := schemacheck.Queries(files, paths)
	if len(queries) != 2 {
		t.Fatalf("queries = %v, want one per variant", queries)
	}
	res, err := schemacheck.Check(context.Background(), root, nil, queries, runtime.FactoryRegistry{"sql": Factory})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 1 || !strings.Contains(res.Diagnostics[0].String(), "no such column: created_at") {
		t.Fatalf("diagnostics = %v, want the ByAge variant's created_at", res.Diagnostics)
	}
}
