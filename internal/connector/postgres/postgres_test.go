package postgres

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/secret"
	"github.com/ravenmk2/muxcat/schema"
)

// runMuxcat executes through the full root command (including persistent flags and the registry mounts) and returns stdout and the error.
func runMuxcat(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runMuxcatIn(t, nil, args...)
}

// runMuxcatIn is runMuxcat with a stubbed stdin.
func runMuxcatIn(t *testing.T, stdin *strings.Reader, args ...string) (string, error) {
	t.Helper()
	root := cli.NewRoot("test")
	buf := &bytes.Buffer{}
	root.SetOut(buf)
	root.SetErr(buf)
	if stdin != nil {
		root.SetIn(stdin)
	}
	root.SetArgs(args)
	err := root.Execute()
	return buf.String(), err
}

// testMasterKey is the fixed master key used by tests.
var testMasterKey = bytes.Repeat([]byte{42}, secret.KeySize)

// setupEnv isolates the config directory and stubs the master key
// resolution so encryption never touches the OS keychain.
func setupEnv(t *testing.T) {
	t.Helper()
	t.Setenv("MUXCAT_HOME", t.TempDir())
	t.Setenv("NO_COLOR", "1")
	orig := masterKey
	masterKey = func() ([]byte, secret.Source, error) {
		return testMasterKey, secret.SourceEnv, nil
	}
	t.Cleanup(func() { masterKey = orig })
}

// stubStdinTTY replaces the stdin TTY detection for a test.
func stubStdinTTY(t *testing.T, tty bool) {
	t.Helper()
	orig := stdinIsTTY
	stdinIsTTY = func() bool { return tty }
	t.Cleanup(func() { stdinIsTTY = orig })
}

func addConn(t *testing.T, name string, extra ...string) string {
	t.Helper()
	args := append([]string{"postgres", "conn", "add", name, "--skip-test", "--host", "127.0.0.1"}, extra...)
	out, err := runMuxcat(t, args...)
	if err != nil {
		t.Fatalf("conn add %s failed: %v\n%s", name, err, out)
	}
	return out
}

func TestPGConfig(t *testing.T) {
	setupEnv(t)
	// A password full of characters that would need escaping in a
	// hand-assembled DSN; the programmatic config carries it verbatim.
	const plain = `p@ ss'w"rd\:%/`
	enc, err := secret.Encrypt(testMasterKey, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	inst := Instance{Host: "db.local", Port: 5433}
	conn := Connection{Instance: "x", Username: "alice", Password: enc, Database: "app"}

	cfg, err := pgConfig(inst, conn, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "db.local" || cfg.Port != 5433 || cfg.User != "alice" || cfg.Database != "app" {
		t.Fatal("incorrect connection target, user or database")
	}
	if cfg.Password != plain {
		t.Fatal("password did not survive verbatim")
	}
	if cfg.TLSConfig != nil {
		t.Fatal("tls=false instance must not get a TLS config")
	}

	// TLS instance gets sslmode=require semantics (encrypted, unverified).
	cfg, err = pgConfig(Instance{Host: "db.local", Port: 5432, TLS: true}, conn, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLSConfig == nil {
		t.Fatal("tls=true instance must get a TLS config")
	}

	// --db overrides the connection database for the invocation only.
	cfg, err = pgConfig(inst, conn, "other")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database != "other" {
		t.Fatalf("dbOverride database = %q", cfg.Database)
	}
	if conn.Database != "app" {
		t.Fatalf("dbOverride must not mutate the connection, database = %q", conn.Database)
	}

	// Empty database falls back to postgres.
	cfg, err = pgConfig(inst, Connection{Instance: "x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database != "postgres" {
		t.Fatalf("empty database should fall back to postgres, got %q", cfg.Database)
	}

	// Readonly attaches the server-side runtime parameter.
	cfg, err = pgConfig(inst, Connection{Instance: "x", Readonly: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeParams["default_transaction_read_only"] != "on" {
		t.Fatalf("readonly runtime param = %v", cfg.RuntimeParams)
	}
}

func TestPGConfigUsesOnlySavedTargetAndPassword(t *testing.T) {
	setupEnv(t)
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGHOST", "127.0.0.1,example.com")
	t.Setenv("PGUSER", "guest")
	t.Setenv("PGDATABASE", "other")
	passfile := filepath.Join(t.TempDir(), "pgpass")
	if err := os.WriteFile(passfile, []byte("*:*:*:*:topsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGPASSFILE", passfile)
	inst := Instance{Host: "example.com", Port: 5434, TLS: true}
	for _, tc := range []struct{ name, envPassword, port string }{
		{"environment", "topsecret", "5432,5433"},
		{"passfile", "", "5432,5433"},
		{"invalid inherited port", "", "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PGPASSWORD", tc.envPassword)
			t.Setenv("PGPORT", tc.port)
			cfg, err := pgConfig(inst, Connection{}, "")
			if err != nil {
				t.Fatal("unrelated environment settings prevented config creation")
			}
			if cfg.Host != inst.Host || int(cfg.Port) != inst.Port || cfg.TLSConfig == nil || len(cfg.Fallbacks) != 0 {
				t.Error("unexpected endpoint, TLS policy or fallback")
			}
			if cfg.User != "" || cfg.Password != "" || cfg.Database != "postgres" {
				t.Error("inherited credentials or database")
			}
		})
	}
	t.Setenv("PGPASSWORD", "topsecret")
	t.Setenv("PGPORT", "5432,5433")
	encrypted, err := secret.Encrypt(testMasterKey, []byte("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgConfig(inst, Connection{Username: "guest", Password: encrypted}, "shop")
	if err != nil || cfg.User != "guest" || cfg.Password != "s3cret" || cfg.Database != "shop" || len(cfg.Fallbacks) != 0 {
		t.Fatal("explicit credentials, endpoint or database override lost")
	}
}

func TestGuardQuery(t *testing.T) {
	cases := []struct {
		name     string
		readonly bool
		sql      string
		wantCode string // "" = allowed
	}{
		{"select", true, "SELECT 1", ""},
		{"lowercase select", true, "select * from t", ""},
		{"show", true, "SHOW ALL", ""},
		{"explain", true, "EXPLAIN SELECT 1", ""},
		{"with", true, "WITH x AS (SELECT 1) SELECT * FROM x", ""},
		{"values", true, "VALUES (1, 2)", ""},
		{"table", true, "TABLE t", ""},
		{"leading whitespace", true, "  \n\t SELECT 1", ""},
		{"leading parens", true, "(SELECT 1)", ""},
		{"leading dash comment", true, "-- hello\nSELECT 1", ""},
		{"leading block comment", true, "/* hello */ SELECT 1", ""},
		{"leading comment then write", true, "-- hello\nDROP TABLE t", output.CodeReadonlyViolation},
		{"insert", true, "INSERT INTO t VALUES (1)", output.CodeReadonlyViolation},
		{"update", true, "UPDATE t SET a = 1", output.CodeReadonlyViolation},
		{"drop", true, "DROP TABLE t", output.CodeReadonlyViolation},
		{"copy rejected", true, "COPY t TO STDOUT", output.CodeReadonlyViolation},
		{"set rejected", true, "SET default_transaction_read_only = off", output.CodeReadonlyViolation},
		{"empty rejected", true, "  ", output.CodeReadonlyViolation},
		{"unterminated comment rejected", true, "/* never ends", output.CodeReadonlyViolation},
		{"writable allows insert", false, "INSERT INTO t VALUES (1)", ""},
		{"writable allows drop", false, "DROP TABLE t", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := guardQuery(Connection{Readonly: tc.readonly}, tc.sql)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("guardQuery = %v, want allowed", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("guardQuery = nil, want %s", tc.wantCode)
			}
			if e := output.ToError(err); e.Code != tc.wantCode {
				t.Fatalf("code = %s, want %s", e.Code, tc.wantCode)
			}
			if got := output.ExitCode(err); got != output.ExitExec {
				t.Fatalf("exit = %d, want %d", got, output.ExitExec)
			}
		})
	}
}

func TestClassifyErr(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
		wantExit int
	}{
		{"invalid password", &pgconn.PgError{Code: "28P01", Message: "password authentication failed for user"}, output.CodeAuthFailed, output.ExitAuth},
		{"invalid authorization", &pgconn.PgError{Code: "28000", Message: "no pg_hba.conf entry"}, output.CodeAuthFailed, output.ExitAuth},
		{"read-only transaction", &pgconn.PgError{Code: "25006", Message: "cannot execute INSERT in a read-only transaction"}, output.CodeReadonlyViolation, output.ExitExec},
		{"undefined table", &pgconn.PgError{Code: "42P01", Message: "relation does not exist"}, output.CodeQueryError, output.ExitExec},
		{"syntax error", &pgconn.PgError{Code: "42601", Message: "syntax error"}, output.CodeQueryError, output.ExitExec},
		{"dial refused", errors.New("dial tcp 127.0.0.1:5432: connectex: No connection could be made because the target machine actively refused it."), output.CodeConnectFailed, output.ExitConnect},
		{"no such host", errors.New("dial tcp: lookup nope: no such host"), output.CodeConnectFailed, output.ExitConnect},
		{"deadline", context.DeadlineExceeded, output.CodeTimeout, output.ExitConnect},
		{"wrapped pg error", errors.Join(errors.New("io"), &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}), output.CodeQueryError, output.ExitExec},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := classifyErr(tc.err, "op failed")
			if e.Code != tc.wantCode {
				t.Fatalf("code = %s, want %s (msg: %s)", e.Code, tc.wantCode, e.Message)
			}
			if got := output.ExitCode(e); got != tc.wantExit {
				t.Fatalf("exit = %d, want %d", got, tc.wantExit)
			}
			if !strings.HasPrefix(e.Message, "op failed: ") {
				t.Fatalf("message lacks prefix: %q", e.Message)
			}
		})
	}
}

func TestQueryTimeout(t *testing.T) {
	if d, err := queryTimeout(Connection{}, 30*time.Second); err != nil || d != 30*time.Second {
		t.Fatalf("no connection timeout: d=%v err=%v", d, err)
	}
	if d, err := queryTimeout(Connection{Timeout: "5s"}, 30*time.Second); err != nil || d != 5*time.Second {
		t.Fatalf("connection timeout overrides: d=%v err=%v", d, err)
	}
	for _, bad := range []string{"banana", "0s", "-5s"} {
		if _, err := queryTimeout(Connection{Timeout: bad}, 30*time.Second); err == nil ||
			output.ToError(err).Code != output.CodeConfigInvalid {
			t.Fatalf("timeout %q: err=%v, want CONFIG_INVALID", bad, err)
		}
	}
}

func TestCTEWrite(t *testing.T) {
	const sql = "WITH moved AS (DELETE FROM tasks RETURNING id) INSERT INTO archive SELECT id FROM moved"
	if isQuery(sql) || !isQuery(sql+" RETURNING id") {
		t.Fatal("only the outer RETURNING produces rows")
	}
	setupEnv(t)
	addConn(t, "demo")
	_, err := runMuxcat(t, "postgres", "query", sql, "--stream", "jsonl")
	if err == nil || output.ToError(err).Code != output.CodeUnsupportedOperation {
		t.Fatalf("expected stream rejection before dialing, got %v", err)
	}
}

func TestIsQuery(t *testing.T) {
	for _, q := range []string{"SELECT 1", "show all", "  /* c */ WITH x AS (SELECT 1) SELECT * FROM x", "TABLE t", "VALUES (1)"} {
		if !isQuery(q) {
			t.Fatalf("isQuery(%q) = false, want true", q)
		}
	}
	for _, q := range []string{"INSERT INTO t VALUES (1)", "update t set a=1", "", "SET work_mem = '4MB'"} {
		if isQuery(q) {
			t.Fatalf("isQuery(%q) = true, want false", q)
		}
	}
}

func TestReturningRoute(t *testing.T) {
	for _, q := range []string{
		"/* one /* nested */ two */ INSERT INTO t VALUES (1) RETURNING id",
		"UPDATE t SET s = $$;$$ RETURNING *",
		"DELETE FROM t WHERE id IN (SELECT id FROM old) RETURNING id",
		"MERGE INTO t USING u ON t.id = u.id WHEN MATCHED THEN DELETE RETURNING *",
	} {
		if !isQuery(q) {
			t.Errorf("lost RETURNING rows: %s", q)
		}
		if err := guardQuery(Connection{Readonly: true}, q); err == nil {
			t.Errorf("readonly accepted write: %s", q)
		}
	}
	for _, q := range []string{
		"INSERT INTO t VALUES ('returning')",
		"UPDATE t SET x = $tag$;RETURNING$tag$ /* RETURNING */",
		`UPDATE t SET "returning" = E'a\' RETURNING'`,
		"DELETE FROM t WHERE id = 1 -- RETURNING id",
	} {
		if isQuery(q) {
			t.Errorf("lost affected count: %s", q)
		}
	}
}

func TestColumnGenerationDisplay(t *testing.T) {
	setupEnv(t)
	desc := &tableDescription{
		Schema: "public", Table: "example",
		Columns: []describeColumn{
			{Name: "id", Type: "bigint", IdentityGeneration: "BY DEFAULT"},
			{Name: "next_id", Type: "bigint", GenerationExpression: "id + 1"},
			{Name: "names", Type: "character varying(8)[]", Default: "'{}'::varchar[]"},
		},
	}
	cmd := cli.NewRoot("test")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := renderTableDescription(cmd, "demo", desc, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GENERATED BY DEFAULT AS IDENTITY", "GENERATED ALWAYS AS (id + 1)", "character varying(8)[]", "'{}'::varchar[]"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in %q", want, buf.String())
		}
	}
}

func TestResolveSQLInput(t *testing.T) {
	// Positional argument wins.
	cmd := newQueryCmd()
	got, err := resolveSQLInput(cmd, []string{"SELECT 1"})
	if err != nil || got != "SELECT 1" {
		t.Fatalf("positional: got=%q err=%v", got, err)
	}

	// --file reads a file.
	f := filepath.Join(t.TempDir(), "q.sql")
	if err := os.WriteFile(f, []byte("SELECT 2;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd = newQueryCmd()
	if err := cmd.Flags().Set("file", f); err != nil {
		t.Fatal(err)
	}
	got, err = resolveSQLInput(cmd, nil)
	if err != nil || got != "SELECT 2;\n" {
		t.Fatalf("--file: got=%q err=%v", got, err)
	}

	// Unreadable --file is MISSING_ARGUMENT.
	cmd = newQueryCmd()
	if err := cmd.Flags().Set("file", filepath.Join(t.TempDir(), "nope")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSQLInput(cmd, nil); err == nil ||
		output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("unreadable --file: err=%v", err)
	}

	// Positional argument and --file together are rejected.
	cmd = newQueryCmd()
	if err := cmd.Flags().Set("file", f); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSQLInput(cmd, []string{"SELECT 1"}); err == nil ||
		output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("arg + --file: err=%v", err)
	}

	// --file - reads stdin.
	stubStdinTTY(t, true) // must not matter; - forces stdin
	cmd = newQueryCmd()
	if err := cmd.Flags().Set("file", "-"); err != nil {
		t.Fatal(err)
	}
	cmd.SetIn(strings.NewReader("SELECT 3"))
	got, err = resolveSQLInput(cmd, nil)
	if err != nil || got != "SELECT 3" {
		t.Fatalf("--file -: got=%q err=%v", got, err)
	}

	// No argument on a TTY is MISSING_ARGUMENT with a usage hint.
	stubStdinTTY(t, true)
	cmd = newQueryCmd()
	if _, err := resolveSQLInput(cmd, nil); err == nil ||
		output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("TTY without input: err=%v", err)
	} else if output.ToError(err).Hint == "" {
		t.Fatal("MISSING_ARGUMENT should carry a hint")
	}

	// No argument with piped stdin reads it.
	stubStdinTTY(t, false)
	cmd = newQueryCmd()
	cmd.SetIn(strings.NewReader("SELECT 4"))
	got, err = resolveSQLInput(cmd, nil)
	if err != nil || got != "SELECT 4" {
		t.Fatalf("piped stdin: got=%q err=%v", got, err)
	}
}

func TestConnLifecycle(t *testing.T) {
	setupEnv(t)

	out := addConn(t, "local", "--port", "5433", "--database", "app", "--username", "alice",
		"--password", "s3cret", "--readonly", "--timeout", "5s", "--set-default")
	if !strings.Contains(out, "Warning: --password") {
		t.Fatalf("plaintext password flag should warn on stderr: %q", out)
	}
	if !strings.Contains(out, "added connection local (127.0.0.1:5433, db app)") {
		t.Fatalf("add message = %q", out)
	}

	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultConnection != "local" {
		t.Fatalf("defaultConnection = %q, want local", cfg.DefaultConnection)
	}
	inst := cfg.Instances["local"]
	if inst.Host != "127.0.0.1" || inst.Port != 5433 {
		t.Fatalf("instance = %+v", inst)
	}
	conn := cfg.Connections["local"]
	if conn.Instance != "local" || conn.Username != "alice" || conn.Database != "app" ||
		!conn.Readonly || conn.Timeout != "5s" {
		t.Fatalf("connection = %+v", conn)
	}
	if !strings.HasPrefix(conn.Password, secret.Prefix) {
		t.Fatalf("password should be an enc:v1: blob, got %q", conn.Password)
	}
	if strings.Contains(conn.Password, "s3cret") {
		t.Fatal("password blob contains plaintext")
	}
	plain, err := secret.Decrypt(testMasterKey, conn.Password)
	if err != nil || string(plain) != "s3cret" {
		t.Fatalf("decrypt roundtrip = %q, %v", plain, err)
	}

	// conn ls shows the connection without the password.
	out, err = runMuxcat(t, "postgres", "conn", "ls")
	if err != nil || !strings.Contains(out, "local") || !strings.Contains(out, "5433") ||
		!strings.Contains(out, "alice") || !strings.Contains(out, "app") {
		t.Fatalf("conn ls: err=%v out=%q", err, out)
	}
	if strings.Contains(out, "enc:v1:") {
		t.Fatalf("conn ls leaked the password blob: %q", out)
	}

	// conn show never echoes the password.
	out, err = runMuxcat(t, "postgres", "conn", "show", "local")
	if err != nil || !strings.Contains(out, "readonly") || !strings.Contains(out, "database") {
		t.Fatalf("conn show: err=%v out=%q", err, out)
	}
	if strings.Contains(out, "s3cret") || strings.Contains(out, "enc:v1:") {
		t.Fatalf("conn show leaked the password: %q", out)
	}

	// duplicate add is rejected
	if _, err := runMuxcat(t, "postgres", "conn", "add", "local", "--host", "other"); err == nil ||
		output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("duplicate add: err=%v", err)
	}

	// switching the default to a nonexistent connection should report CONN_NOT_FOUND
	if _, err := runMuxcat(t, "postgres", "conn", "default", "nope"); err == nil ||
		output.ToError(err).Code != output.CodeConnNotFound {
		t.Fatalf("conn default nope: err=%v", err)
	}

	if out, err := runMuxcat(t, "postgres", "conn", "rm", "local", "--yes"); err != nil {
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

func TestConnAddValidation(t *testing.T) {
	setupEnv(t)
	_, err := runMuxcat(t, "postgres", "conn", "add", "local")
	if err == nil || output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("add without --host in non-TTY: err=%v", err)
	}
	_, err = runMuxcat(t, "postgres", "conn", "add", "blank", "--host", "   ")
	if err == nil || output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("add with blank --host in non-TTY: err=%v", err)
	}
	_, err = runMuxcat(t, "postgres", "conn", "add", "bad", "--host", "h", "--port", "70000")
	if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("add with invalid --port: err=%v", err)
	}
	_, err = runMuxcat(t, "postgres", "conn", "add", "bad2", "--host", "h", "--timeout", "banana")
	if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("add with invalid --timeout: err=%v", err)
	}
	_, err = runMuxcat(t, "postgres", "conn", "add", "bad3", "--host", "h", "--timeout", "0s")
	if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("add with --timeout 0s: err=%v", err)
	}
}

func TestConnRmRequiresYesNonTTY(t *testing.T) {
	setupEnv(t)
	addConn(t, "local")
	_, err := runMuxcat(t, "postgres", "conn", "rm", "local")
	if err == nil || output.ToError(err).Code != output.CodeMissingArgument {
		t.Fatalf("rm without --yes in non-TTY: err=%v", err)
	}
}

func TestConnNotFound(t *testing.T) {
	setupEnv(t)
	_, err := runMuxcat(t, "postgres", "query", "SELECT 1")
	if err == nil || output.ToError(err).Code != output.CodeConnNotFound {
		t.Fatalf("query without any connection: err=%v", err)
	}
}

func TestConnectFailedUnreachable(t *testing.T) {
	setupEnv(t)
	// Port 1 is closed; the failure should classify as CONNECT_FAILED (3).
	addConn(t, "down", "--port", "1", "--timeout", "2s", "--set-default")
	_, err := runMuxcat(t, "postgres", "conn", "test", "down")
	if err == nil {
		t.Fatal("conn test against a closed port should fail")
	}
	e := output.ToError(err)
	if e.Code != output.CodeConnectFailed {
		t.Fatalf("code = %s, want %s (msg: %s)", e.Code, output.CodeConnectFailed, e.Message)
	}
	if output.ExitCode(e) != output.ExitConnect {
		t.Fatalf("exit = %d, want %d", output.ExitCode(e), output.ExitConnect)
	}
	// The classified message must not leak the password.
	if strings.Contains(e.Message, "s3cret") {
		t.Fatalf("error message leaked the password: %q", e.Message)
	}

	// query/tables/schema reach the dial stage too.
	for _, args := range [][]string{
		{"postgres", "query", "SELECT 1"},
		{"postgres", "query", "INSERT INTO t VALUES (1)"},
		{"postgres", "tables"},
		{"postgres", "tables", "--schema", "public"},
		{"postgres", "schema"},
		{"postgres", "schema", "t"},
	} {
		if _, err := runMuxcat(t, args...); err == nil ||
			output.ToError(err).Code != output.CodeConnectFailed {
			t.Fatalf("%v: err=%v, want CONNECT_FAILED", args, err)
		}
	}
}

// TestGuardBlocksWithoutServer verifies the readonly guard fires before any
// network access: write statements against a connection pointing at a
// closed port surface as READONLY_VIOLATION, reads as CONNECT_FAILED.
func TestGuardBlocksWithoutServer(t *testing.T) {
	setupEnv(t)
	addConn(t, "ro", "--port", "1", "--timeout", "2s", "--readonly", "--set-default")

	_, err := runMuxcat(t, "postgres", "query", "DROP TABLE t")
	if e := output.ToError(err); err == nil || e.Code != output.CodeReadonlyViolation {
		t.Fatalf("DROP on readonly conn: err=%v", err)
	}
	_, err = runMuxcat(t, "postgres", "query", "SET default_transaction_read_only = off")
	if e := output.ToError(err); err == nil || e.Code != output.CodeReadonlyViolation {
		t.Fatalf("SET on readonly conn: err=%v", err)
	}

	// A read passes the guard and fails later, at the dial stage.
	_, err = runMuxcat(t, "postgres", "query", "SELECT 1")
	if e := output.ToError(err); err == nil || e.Code != output.CodeConnectFailed {
		t.Fatalf("SELECT on readonly conn: err=%v, want CONNECT_FAILED", err)
	}
}

func TestSchemaValidation(t *testing.T) {
	valid := []byte(`{
	  "version": 1,
	  "instances": {
	    "local": {"host": "127.0.0.1", "port": 5432, "tls": true}
	  },
	  "connections": {
	    "local": {"instance": "local", "username": "postgres", "password": "enc:v1:abc", "database": "app", "readonly": true, "timeout": "5s"}
	  },
	  "defaultConnection": "local"
	}`)
	if err := schema.Validate("postgres.json", valid); err != nil {
		t.Fatalf("valid doc rejected: %v", err)
	}

	missingHost := []byte(`{"version": 1, "instances": {"local": {"port": 5432}}}`)
	if err := schema.Validate("postgres.json", missingHost); err == nil ||
		output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("doc without host: err=%v", err)
	}

	badPort := []byte(`{"version": 1, "instances": {"local": {"host": "h", "port": 70000}}}`)
	if err := schema.Validate("postgres.json", badPort); err == nil {
		t.Fatal("doc with out-of-range port should be rejected")
	}

	extra := []byte(`{"version": 1, "connections": {"local": {"instance": "local", "db": 0}}}`)
	if err := schema.Validate("postgres.json", extra); err == nil {
		t.Fatal("doc with an unknown connection field should be rejected")
	}
}

// TestConnectorMounted verifies the connector registers on the root
// command via the registry.
func TestConnectorMounted(t *testing.T) {
	setupEnv(t)
	out, err := runMuxcat(t, "connector", "ls")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "postgres") {
		t.Fatalf("connector ls should list postgres: %q", out)
	}
}

// Exercise pgx through its wire protocol. A simple Query could execute the
// whole batch, while Parse must reject it before any execution.
func TestSingleStatementAndPrivateSettings(t *testing.T) {
	setupEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	addConn(t, "local", "--port", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), "--username", "guest", "--timeout", "3s")
	for _, args := range [][]string{
		{"execute", "SELECT 1; SELECT 2"},
		{"query", "UPDATE sample SET value=1; SELECT 2"},
		{"settings", "--json"}, {"settings", "--output", "plain"},
	} {
		done := make(chan bool, 1)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				done <- false
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
			done <- servePGTest(conn, args[0] == "settings")
		}()
		out, err := runMuxcat(t, append([]string{"postgres"}, args...)...)
		if args[0] == "settings" {
			if err != nil || !strings.Contains(out, "***") || strings.Contains(out, "s3cret") {
				t.Fatal("unmasked or missing pg_settings result")
			}
		} else if err == nil || output.ToError(err).Code != output.CodeQueryError {
			t.Fatal("expected multi-statement rejection")
		}
		select {
		case ok := <-done:
			if !ok {
				t.Fatal("unexpected PostgreSQL request")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("client did not complete query")
		}
	}
}

func servePGTest(conn net.Conn, settings bool) bool {
	b := pgproto3.NewBackend(conn, conn)
	if _, err := b.ReceiveStartupMessage(); err != nil {
		return false
	}
	ready := &pgproto3.ReadyForQuery{TxStatus: 'I'}
	b.Send(&pgproto3.AuthenticationOk{})
	b.Send(ready)
	desc := &pgproto3.RowDescription{}
	for _, s := range []string{"name", "setting", "unit", "source"} {
		desc.Fields = append(desc.Fields, pgproto3.FieldDescription{Name: []byte(s), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1})
	}
	finished := false
	for b.Flush() == nil {
		msg, err := b.Receive()
		if err != nil {
			return false
		}
		if finished {
			if _, ok := msg.(*pgproto3.Sync); ok {
				b.Send(ready)
				return b.Flush() == nil
			}
			continue
		}
		switch m := msg.(type) {
		case *pgproto3.Query:
			if m.String != "-- ping" {
				return false
			}
			b.Send(&pgproto3.EmptyQueryResponse{})
			b.Send(ready)
		case *pgproto3.Parse:
			if !settings {
				if !strings.Contains(m.Query, ";") {
					return false
				}
				b.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42601", Message: "multiple commands in prepared statement"})
				finished = true
				continue
			}
			b.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Describe:
			if m.ObjectType == 'S' {
				b.Send(&pgproto3.ParameterDescription{})
			}
			b.Send(desc)
		case *pgproto3.Bind:
			b.Send(&pgproto3.BindComplete{})
		case *pgproto3.Execute:
			b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("primary_conninfo"), []byte("password=s3cret"), nil, []byte("configuration file")}})
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			finished = true
		case *pgproto3.Sync:
			b.Send(ready)
		default:
			return false
		}
	}
	return false
}
