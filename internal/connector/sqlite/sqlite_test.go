package sqlite

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

// runMuxcat executes through the full root command (including persistent flags and the registry mounts) and returns stdout and the error.
func runMuxcat(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := cli.NewRoot("test")
	buf := &bytes.Buffer{}
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs(args)
	err := root.Execute()
	return buf.String(), err
}

// setupEnv isolates the config directory and returns a database file path.
func setupEnv(t *testing.T) string {
	t.Helper()
	t.Setenv("MUXCAT_HOME", t.TempDir())
	t.Setenv("NO_COLOR", "1")
	return filepath.Join(t.TempDir(), "test.db")
}

// addConn registers a connection whose database file does not exist yet;
// --ensure-db keeps the implicit-creation guard out of the way of tests.
func addConn(t *testing.T, name, dbPath string, extra ...string) {
	t.Helper()
	args := append([]string{"sqlite", "conn", "add", name, "--path", dbPath, "--ensure-db"}, extra...)
	if out, err := runMuxcat(t, args...); err != nil {
		t.Fatalf("conn add %s failed: %v\n%s", name, err, out)
	}
}

func queryOK(t *testing.T, sql string, extra ...string) string {
	t.Helper()
	args := append([]string{"sqlite", "query", sql}, extra...)
	out, err := runMuxcat(t, args...)
	if err != nil {
		t.Fatalf("query %q failed: %v\n%s", sql, err, out)
	}
	return out
}

func TestDSN(t *testing.T) {
	d := dsn("app.db", false)
	if !strings.HasPrefix(d, "file:app.db?") ||
		!strings.Contains(d, driverOptions) {
		t.Fatalf("unexpected dsn: %s", d)
	}
	if strings.Contains(d, "mode=ro") {
		t.Fatalf("non-readonly dsn should not carry mode=ro: %s", d)
	}
	if ro := dsn("app.db", true); !strings.Contains(ro, "mode=ro") {
		t.Fatalf("readonly dsn should carry mode=ro: %s", ro)
	}
	if m := dsn(":memory:", false); m != ":memory:" {
		t.Fatalf("memory dsn = %q, want :memory:", m)
	}
}

func TestExpandHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := ExpandHome("~/x.db"); got != filepath.Join(home, "x.db") {
		t.Fatalf("ExpandHome(~/x.db) = %q", got)
	}
	if got := ExpandHome("plain.db"); got != "plain.db" {
		t.Fatalf("ExpandHome(plain.db) = %q", got)
	}
}

func TestConnLifecycle(t *testing.T) {
	dbPath := setupEnv(t)

	addConn(t, "local", dbPath, "--set-default")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultConnection != "local" {
		t.Fatalf("defaultConnection = %q, want local", cfg.DefaultConnection)
	}
	conn := cfg.Connections["local"]
	if conn.Instance != "local" || conn.Readonly {
		t.Fatalf("connection = %+v", conn)
	}
	if cfg.Instances["local"].Path != dbPath {
		t.Fatalf("instance path = %q, want %q", cfg.Instances["local"].Path, dbPath)
	}

	out, err := runMuxcat(t, "sqlite", "conn", "ls")
	if err != nil || !strings.Contains(out, "local") {
		t.Fatalf("conn ls: err=%v out=%q", err, out)
	}

	// switching the default to a nonexistent connection should report CONN_NOT_FOUND
	if _, err := runMuxcat(t, "sqlite", "conn", "default", "nope"); err == nil ||
		output.ToError(err).Code != output.CodeConnNotFound {
		t.Fatalf("conn default nope: err=%v", err)
	}

	if out, err := runMuxcat(t, "sqlite", "conn", "rm", "local", "--yes"); err != nil {
		t.Fatalf("conn rm: %v\n%s", err, out)
	}
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Connections["local"]; ok {
		t.Fatal("connection should be removed")
	}
	if _, ok := cfg.Instances["local"]; ok {
		t.Fatal("unreferenced instance should be removed")
	}
	if cfg.DefaultConnection != "" {
		t.Fatalf("defaultConnection should be cleared, got %q", cfg.DefaultConnection)
	}
}

func TestConnAddPreservesSharedInstance(t *testing.T) {
	path := setupEnv(t)
	file := filepath.Join(os.Getenv("MUXCAT_HOME"), FileName)
	doc := Config{
		Version: 1, DefaultConnection: "local",
		Instances: map[string]Instance{"local": {Path: path}},
		Connections: map[string]Connection{
			"local": {Instance: "local"},
			"other": {Instance: "local", Readonly: true},
		},
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runMuxcat(t, "sqlite", "conn", "rm", "local", "--yes"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runMuxcat(t, "sqlite", "conn", "add", "local", "--path", ":memory:", "--set-default"); err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatal("expected a shared instance conflict")
	}
	// Exercise the locked check separately from the CLI preflight.
	if _, err := store.Add("local", Instance{Path: ":memory:"}, Connection{Instance: "local"}, true); err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatal("locked update replaced the shared instance")
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected add modified the configuration")
	}
	if _, err := runMuxcat(t, "sqlite", "conn", "rm", "other", "--yes"); err != nil {
		t.Fatal(err)
	}
	addConn(t, "local", ":memory:")
}

func TestConnRmRequiresYesNonTTY(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath)
	_, err := runMuxcat(t, "sqlite", "conn", "rm", "local")
	if err == nil || output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("rm without --yes in non-TTY: err=%v", err)
	}
}

func TestConnAddMissingPathNonTTY(t *testing.T) {
	setupEnv(t)
	_, err := runMuxcat(t, "sqlite", "conn", "add", "local")
	if err == nil || output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("add without --path in non-TTY: err=%v", err)
	}
	if hint := output.ToError(err).Hint; hint == "" {
		t.Fatal("MISSING_ARGUMENT should carry a hint")
	}
}

func TestQueryRoundTrip(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")

	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY, name TEXT)")
	out := queryOK(t, "INSERT INTO t(name) VALUES('a'),('b')")
	if !strings.Contains(out, "2") {
		t.Fatalf("insert output = %q, want rows affected 2", out)
	}

	out = queryOK(t, "SELECT id, name FROM t ORDER BY id")
	if !strings.Contains(out, "alice") && !strings.Contains(out, "name") {
		t.Fatalf("select output = %q", out)
	}
	if !strings.Contains(out, "a") || !strings.Contains(out, "b") {
		t.Fatalf("select output missing rows: %q", out)
	}

	// --json: verify the envelope + columns/rows shape
	out = queryOK(t, "SELECT id, name FROM t ORDER BY id", "--json")
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Columns []struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"columns"`
			Rows         [][]any `json:"rows"`
			RowCount     int     `json:"row_count"`
			RowsAffected int     `json:"rows_affected"`
		} `json:"data"`
		Meta struct {
			Connector  string `json:"connector"`
			Connection string `json:"connection"`
			Truncated  bool   `json:"truncated"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid envelope JSON: %v\n%s", err, out)
	}
	if !env.OK || env.Meta.Connector != "sqlite" || env.Meta.Connection != "local" {
		t.Fatalf("envelope = %+v", env)
	}
	if env.Data.RowCount != 2 || len(env.Data.Rows) != 2 || len(env.Data.Columns) != 2 {
		t.Fatalf("data = %+v", env.Data)
	}
	if env.Data.Columns[0].Name != "id" || env.Data.Columns[0].Type == "" {
		t.Fatalf("columns = %+v", env.Data.Columns)
	}
}

func TestQueryLimitTruncation(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(n INTEGER)")
	queryOK(t, "INSERT INTO t(n) VALUES(1),(2),(3),(4),(5)")

	out := queryOK(t, "SELECT n FROM t", "--limit", "2", "--json")
	var env struct {
		Data struct {
			RowCount int `json:"row_count"`
		} `json:"data"`
		Meta struct {
			Truncated bool `json:"truncated"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid envelope: %v\n%s", err, out)
	}
	if env.Data.RowCount != 2 || !env.Meta.Truncated {
		t.Fatalf("limit=2: row_count=%d truncated=%v, want 2/true",
			env.Data.RowCount, env.Meta.Truncated)
	}

	out = queryOK(t, "SELECT n FROM t", "--limit", "100", "--json")
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data.RowCount != 5 || env.Meta.Truncated {
		t.Fatalf("limit=100: row_count=%d truncated=%v, want 5/false",
			env.Data.RowCount, env.Meta.Truncated)
	}
}

func TestReadonlyViolation(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "rw", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY)")
	queryOK(t, "INSERT INTO t(id) VALUES(1)")

	addConn(t, "ro", dbPath, "--readonly")
	_, err := runMuxcat(t, "sqlite", "query", "INSERT INTO t(id) VALUES(2)", "-c", "ro")
	if err == nil {
		t.Fatal("readonly insert should fail")
	}
	e := output.ToError(err)
	if e.Code != output.CodeReadonlyViolation {
		t.Fatalf("code = %s, want %s\nmessage: %s", e.Code, output.CodeReadonlyViolation, e.Message)
	}
	if output.ExitCode(e) != output.ExitExec {
		t.Fatalf("exit = %d, want %d", output.ExitCode(e), output.ExitExec)
	}

	// queries on a readonly connection are unaffected
	out := queryOK(t, "SELECT id FROM t", "-c", "ro")
	if !strings.Contains(out, "1") {
		t.Fatalf("readonly select output = %q", out)
	}
}

func TestConnNotFound(t *testing.T) {
	setupEnv(t)
	_, err := runMuxcat(t, "sqlite", "query", "SELECT 1")
	if err == nil || output.ToError(err).Code != output.CodeConnNotFound {
		t.Fatalf("query without any connection: err=%v", err)
	}
}

func TestTablesAndSchema(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY, name TEXT)")
	queryOK(t, "CREATE VIEW v AS SELECT name FROM t")

	out, err := runMuxcat(t, "sqlite", "tables")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "t") || !strings.Contains(out, "v") || !strings.Contains(out, "view") {
		t.Fatalf("tables output = %q", out)
	}

	out, err = runMuxcat(t, "sqlite", "schema", "t")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "CREATE TABLE t") {
		t.Fatalf("schema t output = %q", out)
	}
	if strings.Contains(out, "CREATE VIEW") {
		t.Fatalf("schema t should not contain view DDL: %q", out)
	}

	if _, err := runMuxcat(t, "sqlite", "schema", "nope"); err == nil ||
		output.ToError(err).Code != output.CodeQueryError {
		t.Fatalf("schema nope: err=%v", err)
	}

	out, err = runMuxcat(t, "sqlite", "conn", "test", "local")
	if err != nil || !strings.Contains(out, "connection ok") {
		t.Fatalf("conn test: err=%v out=%q", err, out)
	}
}

// TestNullAndBlobRendering locks the type-aware cell presentation: NULL
// renders as NULL (distinct from the empty string), BLOB columns render as
// uppercase 0x hex, and --json keeps null/""/hex-string distinctions.
func TestNullAndBlobRendering(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY, name TEXT, data BLOB)")
	queryOK(t, "INSERT INTO t(name, data) VALUES(NULL, X'DEADBEEF')")
	queryOK(t, "INSERT INTO t(name, data) VALUES('', X'00FF')")

	out := queryOK(t, "SELECT id, name, data FROM t ORDER BY id")
	if !strings.Contains(out, "NULL") {
		t.Fatalf("NULL should render as NULL: %q", out)
	}
	if !strings.Contains(out, "0xDEADBEEF") || !strings.Contains(out, "0x00FF") {
		t.Fatalf("BLOB should render as 0x hex: %q", out)
	}

	out = queryOK(t, "SELECT id, name, data FROM t ORDER BY id", "--json")
	var env struct {
		Data struct {
			Rows [][]any `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid envelope: %v\n%s", err, out)
	}
	if len(env.Data.Rows) != 2 {
		t.Fatalf("rows = %v", env.Data.Rows)
	}
	if env.Data.Rows[0][1] != nil {
		t.Fatalf("NULL must stay null in JSON, got %v", env.Data.Rows[0][1])
	}
	if env.Data.Rows[0][2] != "0xDEADBEEF" || env.Data.Rows[1][2] != "0x00FF" {
		t.Fatalf("JSON BLOB cells should be hex strings: %v", env.Data.Rows)
	}
	if env.Data.Rows[1][1] != "" {
		t.Fatalf("empty string must stay \"\" in JSON, got %v", env.Data.Rows[1][1])
	}
}

func TestFirstKeyword(t *testing.T) {
	cases := map[string]string{
		"SELECT 1":              "SELECT",
		"  select 1":            "SELECT",
		"-- comment\nUPDATE t":  "UPDATE",
		"/* c */ DELETE FROM t": "DELETE",
		"(SELECT 1)":            "SELECT",
		"-- eof":                "",
		"/* unterminated":       "",
		"":                      "",
	}
	for in, want := range cases {
		if got := firstKeyword(in); got != want {
			t.Errorf("firstKeyword(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMultipleStatements(t *testing.T) {
	addConn(t, "demo", setupEnv(t))
	if got := queryOK(t, "SELECT 1; SELECT 2", "--stream", "jsonl"); got != "[2]\n" {
		t.Fatalf("expected only the last result set, got %q", got)
	}
	queryOK(t, "CREATE TABLE tasks(id INTEGER PRIMARY KEY)")
	const inserts = "INSERT INTO tasks VALUES (1); INSERT INTO tasks VALUES (2)"
	if got := queryOK(t, inserts, "--json"); !strings.Contains(got, `"rows_affected": 1`) {
		t.Fatalf("expected a single write count, got %s", got)
	}
	checkIDs := func(want string) {
		t.Helper()
		if got := queryOK(t, "SELECT id FROM tasks ORDER BY id", "--stream", "jsonl"); got != want {
			t.Fatalf("persisted rows = %q, want %q", got, want)
		}
	}
	checkIDs("[1]\n[2]\n")

	// The second insert violates the primary key. Only the explicit
	// transaction should discard the first insert when the command ends.
	const conflict = "INSERT INTO tasks VALUES (3); INSERT INTO tasks VALUES (1)"
	if _, err := runMuxcat(t, "sqlite", "query", "BEGIN; "+conflict+"; COMMIT;"); err == nil {
		t.Fatal("expected duplicate key in transaction")
	}
	checkIDs("[1]\n[2]\n")
	if _, err := runMuxcat(t, "sqlite", "query", conflict); err == nil {
		t.Fatal("expected duplicate key after autocommit")
	}
	checkIDs("[1]\n[2]\n[3]\n")
}

func TestCTEWrite(t *testing.T) {
	addConn(t, "demo", setupEnv(t))
	queryOK(t, "CREATE TABLE tasks(id INTEGER PRIMARY KEY, done INTEGER)")
	queryOK(t, "INSERT INTO tasks VALUES (1,0),(2,0)")
	const update = "WITH pending AS (SELECT id FROM tasks WHERE done=0) UPDATE tasks SET done=1 WHERE id IN (SELECT id FROM pending)"
	for _, format := range []string{"jsonl", "tsv"} {
		_, err := runMuxcat(t, "sqlite", "query", update, "--stream", format)
		if err == nil || output.ToError(err).Code != output.CodeUnsupportedOperation {
			t.Fatalf("--stream %s: got %v, want unsupported operation", format, err)
		}
	}
	// Both rows must still be pending after stream validation.
	got := queryOK(t, update+"; -- RETURNING id", "--json")
	if !strings.Contains(got, `"rows_affected": 2`) {
		t.Fatalf("expected two updates: %s", got)
	}
	const del = "WITH finished AS (SELECT id FROM tasks WHERE done=1) DELETE FROM tasks WHERE id=(SELECT min(id) FROM finished) RETURNING id"
	if got := queryOK(t, del+"; /* end */", "--stream", "jsonl"); got != "[1]\n" {
		t.Fatalf("DELETE RETURNING: %q", got)
	}
}

func TestRouteSQL(t *testing.T) {
	cases := map[string]bool{
		"SELECT 1":                                     true,
		"-- c\nSELECT 1":                               true,
		"(VALUES(1))":                                  true,
		"PRAGMA table_info(t)":                         true,
		"INSERT INTO t VALUES(1) RETURNING id":         true,
		"update t set x = 1 returning x":               true,
		"DELETE FROM t RETURNING id":                   true,
		"INSERT INTO t VALUES(1)":                      false,
		"CREATE TABLE t(id INTEGER)":                   false,
		"INSERT INTO t(name) VALUES('returning')":      false,
		"REPLACE INTO t VALUES(1) RETURNING id":        true,
		"UPDATE t SET [returning] = 1 /* returning */": false,
		"": false,
	}
	for in, want := range cases {
		if _, got := routeSQL(in); got != want {
			t.Errorf("routeSQL(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestInsertReturningRoundTrip(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY, name TEXT)")

	out := queryOK(t, "INSERT INTO t(name) VALUES('a') RETURNING id", "--json")
	var env struct {
		Data struct {
			RowCount int     `json:"row_count"`
			Rows     [][]any `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid envelope: %v\n%s", err, out)
	}
	if env.Data.RowCount != 1 {
		t.Fatalf("RETURNING row_count = %d, want 1", env.Data.RowCount)
	}

	if _, err := runMuxcat(t, "sqlite", "query", "INSERT INTO t(name) VALUES('returning')", "--stream", "jsonl"); err == nil ||
		output.ToError(err).Code != output.CodeUnsupportedOperation {
		t.Fatalf("stream accepted a write without RETURNING: %v", err)
	}
	out = queryOK(t, "INSERT INTO t(name) VALUES('returning')", "--json")
	if !strings.Contains(out, `"rows_affected": 1`) {
		t.Fatalf("missing affected rows: %s", out)
	}
	if got := queryOK(t, "REPLACE INTO t VALUES(2,'new') RETURNING id,name; -- done", "--stream", "jsonl"); got != "[2,\"new\"]\n" {
		t.Fatalf("REPLACE RETURNING: %q", got)
	}
	if got := queryOK(t, "SELECT count(*) FROM t"); !strings.Contains(got, "2") {
		t.Fatalf("both inserts should have executed: %q", got)
	}
}

func TestReadonlyGuard(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "rw", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY)")
	addConn(t, "ro", dbPath, "--readonly")

	// The client-side guard intercepts writes before the file is opened,
	// including writes hidden behind comments or parentheses.
	for _, sqlText := range []string{
		"UPDATE t SET id = 2",
		"(UPDATE t SET id = 3)",
	} {
		_, err := runMuxcat(t, "sqlite", "query", sqlText, "-c", "ro")
		if err == nil || output.ToError(err).Code != output.CodeReadonlyViolation {
			t.Fatalf("readonly guard %q: err=%v", sqlText, err)
		}
	}
	// A leading -- comment needs the flag/arg separator to reach RunE.
	_, err := runMuxcat(t, "sqlite", "query", "-c", "ro", "--", "-- sneaky\nDROP TABLE t")
	if err == nil || output.ToError(err).Code != output.CodeReadonlyViolation {
		t.Fatalf("readonly guard behind comment: err=%v", err)
	}
}

func TestDSNEscaping(t *testing.T) {
	d := dsn("we/ird?na#me%.db", false)
	if !strings.Contains(d, "file:we/ird%3Fna%23me%25.db?") {
		t.Fatalf("special characters not escaped: %s", d)
	}
}

func TestConnRmReselectsDefaultDeterministically(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "m", dbPath)
	addConn(t, "a", dbPath)
	addConn(t, "z", dbPath)

	if _, err := runMuxcat(t, "sqlite", "conn", "rm", "m", "--yes"); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultConnection != "a" {
		t.Fatalf("defaultConnection = %q, want a (sorted first of the rest)", cfg.DefaultConnection)
	}
}

func TestConnAddTimeout(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--timeout", "3s")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connections["local"].Timeout != "3s" {
		t.Fatalf("timeout = %q, want 3s", cfg.Connections["local"].Timeout)
	}

	_, err = runMuxcat(t, "sqlite", "conn", "add", "bad", "--path", dbPath,
		"--ensure-db", "--timeout", "abc")
	if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("invalid --timeout: err=%v", err)
	}
}

func TestConnAddEnsureDb(t *testing.T) {
	dbPath := setupEnv(t)

	// Missing file without --ensure-db is rejected at add time.
	_, err := runMuxcat(t, "sqlite", "conn", "add", "local", "--path", dbPath)
	if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("add without --ensure-db on missing file: err=%v", err)
	}

	// The default connection test is the first use of --ensure-db.
	addConn(t, "local", dbPath)
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("connection test should create the file: %v", err)
	}
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY)")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("database file should exist after first use: %v", err)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Instances["local"].EnsureDb {
		t.Fatal("instance should carry ensureDb")
	}

	// An existing file without ensureDb opens fine, but once the file is
	// gone the open-time guard rejects the silent recreation.
	dbPath2 := filepath.Join(t.TempDir(), "gone.db")
	if err := os.WriteFile(dbPath2, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runMuxcat(t, "sqlite", "conn", "add", "strict", "--path", dbPath2); err != nil {
		t.Fatalf("add on existing file without --ensure-db should succeed: %v", err)
	}
	if err := os.Remove(dbPath2); err != nil {
		t.Fatal(err)
	}
	_, err = runMuxcat(t, "sqlite", "query", "SELECT 1", "-c", "strict")
	if err == nil || output.ToError(err).Code != output.CodeConnectFailed {
		t.Fatalf("query on missing file without ensureDb: err=%v", err)
	}
}

func TestConnAddChecksFileBeforeSaving(t *testing.T) {
	path := setupEnv(t)
	if err := os.WriteFile(path, []byte("not a SQLite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runMuxcat(t, "sqlite", "conn", "add", "bad", "--path", path); err == nil {
		t.Fatal("accepted invalid SQLite file")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("MUXCAT_HOME"), FileName)); !os.IsNotExist(err) {
		t.Fatal("failed test should leave no connector config")
	}
	missing := filepath.Join(t.TempDir(), "later.db")
	if _, err := runMuxcat(t, "sqlite", "conn", "add", "later", "--path", missing, "--skip-test"); err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatal("--skip-test bypassed local validation")
	}
	addConn(t, "later", missing, "--skip-test")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("--skip-test opened the database")
	}
	queryOK(t, "SELECT 1")
	if _, err := os.Stat(missing); err != nil {
		t.Fatal(err)
	}
}

func TestStatus(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY)")

	out := queryOK(t, "SELECT 1") // ensure the file exists
	_ = out
	out, err := runMuxcat(t, "sqlite", "status", "--json")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	var env struct {
		Data struct {
			Metrics map[string]any `json:"metrics"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid envelope: %v\n%s", err, out)
	}
	m := env.Data.Metrics
	if m["version"] == "" || m["journal_mode"] == "" {
		t.Fatalf("metrics missing version/journal_mode: %v", m)
	}
	if ps, ok := m["page_size"].(float64); !ok || ps <= 0 {
		t.Fatalf("page_size = %v", m["page_size"])
	}
	if _, ok := m["file_size_bytes"]; !ok {
		t.Fatalf("file-backed db should report file_size_bytes: %v", m)
	}
	if _, ok := m["wal"]; !ok {
		t.Fatalf("file-backed db should report wal: %v", m)
	}
}

func TestDescribe(t *testing.T) {
	dbPath := setupEnv(t)
	addConn(t, "local", dbPath, "--set-default")
	queryOK(t, "CREATE TABLE t(id INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT 'x')")

	out, err := runMuxcat(t, "sqlite", "describe", "t")
	if err != nil {
		t.Fatalf("describe: %v\n%s", err, out)
	}
	for _, want := range []string{"id", "name", "TEXT", "INTEGER"} {
		if !strings.Contains(out, want) {
			t.Fatalf("describe output missing %q: %q", want, out)
		}
	}

	// views are describable too
	queryOK(t, "CREATE VIEW v AS SELECT name FROM t")
	if out, err := runMuxcat(t, "sqlite", "describe", "v"); err != nil || !strings.Contains(out, "name") {
		t.Fatalf("describe view: err=%v out=%q", err, out)
	}

	if _, err := runMuxcat(t, "sqlite", "describe", "nope"); err == nil ||
		output.ToError(err).Code != output.CodeQueryError {
		t.Fatalf("describe nope: err=%v", err)
	}
}

func TestGeneratedColumnMetadata(t *testing.T) {
	addConn(t, "demo", setupEnv(t))
	queryOK(t, `CREATE TABLE sqliteDemo(id INTEGER PRIMARY KEY AUTOINCREMENT,
		v INTEGER AS (id+1), s TEXT AS (id||'!') STORED, extra TEXT)`)
	out, err := runMuxcat(t, "sqlite", "tables", "--output", "tsv")
	if err != nil || out != "name\ttype\nsqliteDemo\ttable\n" {
		t.Fatalf("tables: %v %q", err, out)
	}
	out, err = runMuxcat(t, "sqlite", "describe", "SQLITEDEMO", "--output", "tsv")
	want := "cid\tname\ttype\tnotnull\tdefault\tpk\thidden\n" +
		"0\tid\tINTEGER\t0\t\t1\t0\n1\tv\tINTEGER\t0\t\t0\t2\n" +
		"2\ts\tTEXT\t0\t\t0\t3\n3\textra\tTEXT\t0\t\t0\t0\n"
	if err != nil || out != want {
		t.Fatalf("describe: %v %q", err, out)
	}
	out, err = runMuxcat(t, "sqlite", "schema", "SQLITEDEMO")
	if err != nil || !strings.Contains(out, "CREATE TABLE sqliteDemo") {
		t.Fatalf("schema: %v %q", err, out)
	}
}

func TestPrecisionAndDuplicateColumnNames(t *testing.T) {
	addConn(t, "demo", setupEnv(t))
	queryOK(t, "CREATE TABLE events(id INTEGER, ts TIMESTAMP)")
	queryOK(t, "INSERT INTO events VALUES(9223372036854775807, '2025-01-02 03:04:05.123456789+05:30')")
	const query = "SELECT id AS a, ts AS a FROM events; -- done"
	const want = "a\ta\n9223372036854775807\t2025-01-02 03:04:05.123456789+05:30\n"
	for _, flag := range []string{"--output", "--stream"} {
		if got := queryOK(t, query, flag, "tsv"); got != want {
			t.Fatalf("%s tsv: %q", flag, got)
		}
	}
	if got := queryOK(t, query, "--stream", "jsonl"); got != "[9223372036854775807,\"2025-01-02T03:04:05.123456789+05:30\"]\n" {
		t.Fatalf("jsonl: %q", got)
	}
}

func TestFileForeignKeys(t *testing.T) {
	addConn(t, "local", setupEnv(t))
	queryOK(t, "CREATE TABLE parent(id INTEGER PRIMARY KEY)")
	queryOK(t, "CREATE TABLE child(id INTEGER REFERENCES parent(id))")
	if _, err := runMuxcat(t, "sqlite", "query", "INSERT INTO child VALUES(1)"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("%s: expected a foreign key error, got %v", driverName, err)
	}
}
