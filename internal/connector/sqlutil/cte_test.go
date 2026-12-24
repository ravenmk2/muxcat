package sqlutil

import "testing"

func TestMySQLVerticalTerminator(t *testing.T) {
	for _, sql := range []string{`SHOW TABLES\G`, "SELECT 1 \\G \r\n", `SELECT 1\G; -- end`, `SELECT '\G'\G /* end */`, `SELECT 1--2\G`} {
		if !MySQLVerticalTerminator(sql) {
			t.Errorf("missed terminator in %q", sql)
		}
	}
	for _, sql := range []string{`SELECT '\G'`, `SELECT "\G"`, "SELECT `\\G`", `SELECT 1 -- \G`, `SELECT 1 # \G`,
		`SELECT 1 /* \G */`, `SELECT 1\g`, `SELECT 1\Gmore`, `SELECT 1\G; SELECT 2`, `SELECT 'unfinished\G`} {
		if MySQLVerticalTerminator(sql) {
			t.Errorf("false terminator in %q", sql)
		}
	}
}

func TestSQLiteStatement(t *testing.T) {
	const trigger = "CREATE TRIGGER log AFTER INSERT ON t BEGIN INSERT INTO u VALUES (';'); DELETE FROM v; END;"
	for _, stmt := range []string{trigger, "SELECT 1; SELECT 2;", "WITH t AS (SELECT ';') SELECT * FROM t;"} {
		if got, returning := SQLiteStatement(stmt + " /* returning */ ; -- tail"); got != stmt || returning {
			t.Errorf("SQLiteStatement(%q) = %q, %v", stmt, got, returning)
		}
	}
}

func TestRouteCTE(t *testing.T) {
	for _, tc := range []struct {
		dialect Dialect
		sql     string
		want    bool
	}{
		{SQLite, "WITH x AS (SELECT 1) SELECT * FROM x", true},
		{SQLite, "with recursive x(n) as (values(1) union all select n+1 from x where n<3) insert into t select n from x", false},
		{SQLite, "WITH [)] AS NOT MATERIALIZED (SELECT 'it''s )'), y(n) AS (SELECT (1)) /* ( */ UPDATE t SET [returning]='; RETURNING'; -- comment", false},
		{SQLite, "WITH x AS (SELECT 1) REPLACE INTO t SELECT * FROM x RETURNING id", true},
		{SQLite, "WITH x AS (SELECT 1) UPDATE t SET v=1; /* batch */ SELECT 2", true},
		{SQLite, "WITH x AS (SELECT 1) DELETE FROM t; ; /* end */", false},
		{MySQL, "# comment\nWITH x AS (SELECT 'a\\'b)') DELETE FROM t WHERE id IN (SELECT id FROM x) # returning", false},
		{MySQL, "WITH x AS (SELECT 1) UPDATE t SET `returning`=1", false},
		{Postgres, "WITH x AS (SELECT $tag$) SELECT ($tag$) /* outer /* ) */ end */ UPDATE t SET v=$$RETURNING$$", false},
		{Postgres, "WITH x AS (SELECT E'a\\')') INSERT INTO t SELECT * FROM x RETURNING id", true},
		{Postgres, "WITH x AS (DELETE FROM t RETURNING id) SELECT * FROM x FOR UPDATE", true},
		{Postgres, "WITH x AS (DELETE FROM t RETURNING id) INSERT INTO u SELECT * FROM x", false},
		{Postgres, "WITH x AS (SELECT 1) UPDATE t SET \"returning\"=1 /* RETURNING */", false},
		{Postgres, "WITH x AS (SELECT 'unterminated", true},
	} {
		if _, got := RouteCTE(tc.sql, tc.dialect); got != tc.want {
			t.Errorf("RouteCTE(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}
}

func TestRouteCTETail(t *testing.T) {
	const stmt = "WITH x AS (SELECT ';') UPDATE t SET v=1;"
	const tail = " /* end */ ; -- comment"
	if got, rows := RouteCTE(stmt+tail, SQLite); got != stmt || rows {
		t.Errorf("lost single write: %q, %v", got, rows)
	}
	const batch = stmt + tail + "\n SELECT 2"
	if got, rows := RouteCTE(batch, SQLite); got != batch || !rows {
		t.Errorf("changed batch: %q, %v", got, rows)
	}
}
