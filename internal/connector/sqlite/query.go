package sqlite

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector/sqlutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// queryVerbs are the leading keywords that route a statement to the Query
// path (returning a result set); everything else goes to the Exec path and
// reports rows_affected.
var queryVerbs = map[string]bool{
	"SELECT": true, "PRAGMA": true,
	"EXPLAIN": true, "VALUES": true, "TABLE": true,
}

// returningRe detects INSERT/UPDATE/DELETE ... RETURNING, which produces a
// result set despite being a write statement. Known limitation: a string
// literal containing the word "returning" trips the heuristic (the only
// effect is the query path reporting rows_affected as 0).
var returningRe = regexp.MustCompile(`(?i)\bRETURNING\b`)

func routeSQL(sqlText string) (string, bool) {
	kw := firstKeyword(sqlText)
	if kw == "WITH" {
		return sqlutil.RouteCTE(sqlText, sqlutil.SQLite)
	}
	if queryVerbs[kw] {
		return sqlText, true
	}
	switch kw {
	case "INSERT", "UPDATE", "DELETE":
		return sqlText, returningRe.MatchString(sqlText)
	}
	return sqlText, false
}

// resolveTarget loads the config and resolves a connection from
// -c/--conn (falling back to defaultConnection).
func resolveTarget(cmd *cobra.Command) (*Config, string, Connection, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, "", Connection{}, err
	}
	name, conn, err := resolve(cfg, cli.FlagString(cmd, "conn"))
	if err != nil {
		return nil, "", Connection{}, err
	}
	return cfg, name, conn, nil
}

func newQueryCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   `query "SQL"`,
		Short: "Execute SQL (SELECT-like statements return a result set, others report rows_affected)",
		Long: `Execute SQL from a single argument. For a single statement,
SELECT/PRAGMA/EXPLAIN/VALUES/TABLE returns a result set, as
does INSERT/UPDATE/DELETE ... RETURNING; anything else runs via
Exec and reports rows_affected. For WITH, the outer statement and
its RETURNING clause determine the result. Without WITH, the word
"returning" in a string literal can trigger result set handling.

Multiple statements separated by semicolons go to the driver together.
Only one result is shown. For consecutive SELECTs you get the last
result set. Write counts are not summed. Run statements separately
if you need each result, especially when mixing reads and writes.
Earlier writes can persist after a later error. For atomic writes,
include BEGIN and COMMIT in the same argument.

Use --stream jsonl or --stream tsv for incremental rows in text mode.
Streams respect --limit, have no envelope, and may be partial on error.
Result sets are capped by --limit (meta.truncated reports an
early stop; --limit 0 disables the cap). NULL renders as NULL,
BLOB values (including expressions) as 0x hex. On a readonly connection (mode=ro)
write statements are intercepted client-side and any remaining
writes are rejected by SQLite as READONLY_VIOLATION.`,
		Args: cli.ExactArgs(1, `"SQL"`, "sql"),
		Example: `  muxcat sqlite query "SELECT id, email FROM users LIMIT 5"
  muxcat sqlite query "PRAGMA table_info(users)"
  muxcat sqlite query "BEGIN; INSERT INTO tasks(id) VALUES (1); INSERT INTO tasks(id) VALUES (2); COMMIT;"
  muxcat sqlite query "SELECT * FROM logs" -c ro --limit 100 --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			if err := guardQuery(conn, args[0]); err != nil {
				return err
			}
			sqlText, returnsRows := routeSQL(args[0])
			if err := sqlutil.CheckStream(cmd, returnsRows); err != nil {
				return err
			}
			timeout, err := queryTimeout(conn, cli.FlagTimeout(cmd))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			db, _, err := openDB(ctx, cfg, conn)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			if returnsRows {
				return runRows(cmd, ctx, db, name, sqlText, start)
			}
			return runExec(cmd, ctx, db, name, sqlText, start)
		},
	}
	sqlutil.StreamFlag(c)
	return c
}

// runRows executes a query statement, truncating at --limit and setting
// meta.truncated.
func runRows(cmd *cobra.Command, ctx context.Context, db *sql.DB, connName, sqlText string, start time.Time) error {
	rs, err := db.QueryContext(ctx, sqlText)
	if err != nil {
		return classifyErr(err, "query failed")
	}
	defer func() { _ = rs.Close() }()

	result, truncated, err := sqlutil.ReadRows(cmd, rs, cellStyle)
	if err != nil {
		return classifyErr(err, "failed to read results")
	}
	if result == nil {
		return nil
	}
	return cli.RenderResult(cmd, result, meta(connName, start, truncated))
}

// runExec executes a non-query statement and reports rows_affected. Writes
// on readonly connections are rejected by SQLite via mode=ro, and the
// error is classified as READONLY_VIOLATION.
func runExec(cmd *cobra.Command, ctx context.Context, db *sql.DB, connName, sqlText string, start time.Time) error {
	res, err := db.ExecContext(ctx, sqlText)
	if err != nil {
		return classifyErr(err, "execution failed")
	}
	affected, _ := res.RowsAffected()
	return cli.RenderResult(cmd, sqlutil.ExecResult(affected), meta(connName, start, false))
}

func newTablesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tables",
		Short: "List tables and views in the database",
		Args:  cobra.NoArgs,
		Example: `  muxcat sqlite tables
  muxcat sqlite tables -c ro --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cli.FlagTimeout(cmd))
			defer cancel()
			db, _, err := openDB(ctx, cfg, conn)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			rs, err := db.QueryContext(ctx,
				`SELECT name, type FROM sqlite_master
				 WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%'
				 ORDER BY type, name`)
			if err != nil {
				return classifyErr(err, "query failed")
			}
			defer func() { _ = rs.Close() }()
			rows := make([][]any, 0)
			for rs.Next() {
				var tbl, typ string
				if err := rs.Scan(&tbl, &typ); err != nil {
					return classifyErr(err, "failed to read results")
				}
				rows = append(rows, []any{tbl, typ})
			}
			if err := rs.Err(); err != nil {
				return classifyErr(err, "failed to read results")
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"name", "type"},
				Rows:    rows,
			}, meta(name, start, false))
		},
	}
}

func newSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema [table]",
		Short: "Print DDL: the whole database without arguments, a single table otherwise",
		Args:  cobra.MaximumNArgs(1),
		Example: `  muxcat sqlite schema
  muxcat sqlite schema users
  muxcat sqlite schema users --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), cli.FlagTimeout(cmd))
			defer cancel()
			db, _, err := openDB(ctx, cfg, conn)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			query := `SELECT sql FROM sqlite_master WHERE sql IS NOT NULL`
			params := []any{}
			if len(args) == 1 {
				query += ` AND name = ?`
				params = append(params, args[0])
			}
			query += ` ORDER BY rowid`
			rs, err := db.QueryContext(ctx, query, params...)
			if err != nil {
				return classifyErr(err, "query failed")
			}
			defer func() { _ = rs.Close() }()
			var ddls []string
			for rs.Next() {
				var ddl string
				if err := rs.Scan(&ddl); err != nil {
					return classifyErr(err, "failed to read results")
				}
				ddls = append(ddls, ddl)
			}
			if err := rs.Err(); err != nil {
				return classifyErr(err, "failed to read results")
			}
			if len(args) == 1 && len(ddls) == 0 {
				return output.NewError(output.CodeQueryError,
					"table or view not found: "+args[0], "list objects with muxcat sqlite tables")
			}
			ddl := strings.Join(ddls, ";\n\n")
			if ddl != "" {
				ddl += ";"
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:    ddl,
				JSONData: map[string]any{"ddl": ddl},
			}, meta(name, start, false))
		},
	}
}
