package mysql

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector/sqlutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// queryVerbs are the leading keywords that route a statement to the Query
// path (returning a result set); everything else goes to the Exec path and
// reports rows_affected.
var queryVerbs = map[string]bool{
	"SELECT": true, "SHOW": true, "DESC": true, "DESCRIBE": true,
	"EXPLAIN": true, "VALUES": true, "TABLE": true,
}

func isQuery(sqlText string) bool {
	kw := firstKeyword(sqlText)
	if kw == "WITH" {
		_, rows := sqlutil.RouteCTE(sqlText, sqlutil.MySQL)
		return rows
	}
	return queryVerbs[kw]
}

// stdinIsTTY reports whether stdin is a terminal; a variable so tests can
// stub it.
var stdinIsTTY = func() bool {
	return isatty.IsTerminal(os.Stdin.Fd())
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

func resolveSQLInput(cmd *cobra.Command, args []string) (string, error) {
	return sqlutil.ResolveInput(cmd, args, "mysql", stdinIsTTY)
}

func newQueryCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   `query ["SQL"]`,
		Short: "Execute SQL (SELECT-like statements return a result set, others report rows_affected)",
		Long: `Execute one SQL statement. The statement comes from the positional
argument, --file <path>, --file - (stdin), or a piped stdin. A
statement leading with SELECT/SHOW/DESC/DESCRIBE/EXPLAIN/VALUES/TABLE
returns a result set. For WITH, the outer statement determines the
result. Writes report rows_affected.

For vertical results use --output markdown (or md). Remove the mysql
client's \G terminator from the SQL before running this command.

Use --stream jsonl or --stream tsv for incremental rows in text mode.
Streams respect --limit, have no envelope, and may be partial on error.
Result sets are capped by --limit (meta.truncated reports an early
stop); NULL renders as NULL, binary columns as 0x hex. Zero and
incomplete dates retain the server's original text. On a readonly
connection only read statements pass the client-side guard.
Multi-statement scripts are not supported.`,
		Args: cobra.MaximumNArgs(1),
		Example: `  muxcat mysql query "SELECT * FROM users LIMIT 1" --output md
  muxcat mysql query "UPDATE users SET active = 1 WHERE id = 42"
  muxcat mysql query --file report.sql --json
  echo "SHOW TABLES" | muxcat mysql query --db analytics`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			sqlText, err := resolveSQLInput(cmd, args)
			if err != nil {
				return err
			}
			if sqlutil.MySQLVerticalTerminator(sqlText) {
				return output.NewError(output.CodeUnsupportedOperation,
					`\G is a mysql client command`,
					`remove the trailing \G and use --output markdown (or --output md) for vertical results`)
			}
			// The readonly guard intercepts writes before any dialing.
			if err := guardQuery(conn, sqlText); err != nil {
				return err
			}
			returnsRows := isQuery(sqlText)
			if err := sqlutil.CheckStream(cmd, returnsRows); err != nil {
				return err
			}
			timeout, err := queryTimeout(conn, cli.FlagTimeout(cmd))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			db, err := openDB(ctx, cfg, conn, cli.FlagString(cmd, "db"))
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
	c.Flags().String("db", "", "override the connection's database for this invocation")
	c.Flags().String("file", "", "read SQL from a file (- reads from stdin)")
	sqlutil.StreamFlag(c)
	return c
}

// newExecuteCmd builds the explicit execution entry: every statement goes
// through Exec unconditionally (result sets are discarded), complementing
// query's first-keyword auto-routing. It is stricter than query on
// readonly connections: everything is rejected, even SELECT.
func newExecuteCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   `execute ["SQL"]`,
		Short: "Execute a statement unconditionally via Exec (result sets are discarded)",
		Long: `Execute one statement unconditionally via Exec: even SELECT goes
through Exec, the result set is discarded, and only rows_affected is
reported. The input channels are the same as query (positional
argument, --file <path>, --file -, piped stdin), and --db overrides
the connection's database for this invocation.

On a readonly connection execute is refused outright — SELECT
included; use query for read-only statements.`,
		Args: cobra.MaximumNArgs(1),
		Example: `  muxcat mysql execute "INSERT INTO logs (msg) VALUES ('hello')"
  muxcat mysql execute --file add_index.sql --db app
  echo "TRUNCATE TABLE staging" | muxcat mysql execute`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			sqlText, err := resolveSQLInput(cmd, args)
			if err != nil {
				return err
			}
			if conn.Readonly {
				return output.NewError(output.CodeReadonlyViolation,
					"execute is not allowed on a readonly connection",
					"use query for read-only statements, or use a writable connection (-c)")
			}
			timeout, err := queryTimeout(conn, cli.FlagTimeout(cmd))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			db, err := openDB(ctx, cfg, conn, cli.FlagString(cmd, "db"))
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			return runExec(cmd, ctx, db, name, sqlText, start)
		},
	}
	c.Flags().String("db", "", "override the connection's database for this invocation")
	c.Flags().String("file", "", "read SQL from a file (- reads from stdin)")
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

	result, truncated, err := sqlutil.ReadRowsWithDecoder(cmd, rs, cellStyle, decodeText)
	if err != nil {
		return classifyErr(err, "failed to read results")
	}
	if result == nil {
		return nil
	}
	return cli.RenderResult(cmd, result, meta(connName, start, truncated))
}

// The driver's parseTime option normalizes zero months and days to other
// calendar dates. Parse strictly so non-calendar values survive as text.
func decodeText(dbType, text string) any {
	var layout string
	switch dbType {
	case "DATE":
		layout = time.DateOnly
	case "DATETIME", "TIMESTAMP":
		layout = time.DateTime
	default:
		return text
	}
	if value, err := time.Parse(layout, text); err == nil {
		return value
	}
	return text
}

// runExec executes a non-query statement and reports rows_affected. Writes
// on readonly connections are rejected by the client-side guard before
// dialing, and by the server-side read-only session as a fallback.
func runExec(cmd *cobra.Command, ctx context.Context, db *sql.DB, connName, sqlText string, start time.Time) error {
	res, err := db.ExecContext(ctx, sqlText)
	if err != nil {
		return classifyErr(err, "execution failed")
	}
	affected, _ := res.RowsAffected()
	return cli.RenderResult(cmd, sqlutil.ExecResult(affected), meta(connName, start, false))
}

func newTablesCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "tables",
		Short: "List tables and views in the database",
		Args:  cobra.NoArgs,
		Example: `  muxcat mysql tables
  muxcat mysql tables --db analytics --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			timeout, err := queryTimeout(conn, cli.FlagTimeout(cmd))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			db, err := openDB(ctx, cfg, conn, cli.FlagString(cmd, "db"))
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			rs, err := db.QueryContext(ctx,
				`SELECT TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES
				 WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_TYPE, TABLE_NAME`)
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
	c.Flags().String("db", "", "override the connection's database for this invocation")
	return c
}

func newSchemaCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "schema [table]",
		Short: "Print DDL for all base tables or one named table or view",
		Args:  cobra.MaximumNArgs(1),
		Example: `  muxcat mysql schema              # DDL of every table in the database
  muxcat mysql schema users
  muxcat mysql schema users --db analytics --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			timeout, err := queryTimeout(conn, cli.FlagTimeout(cmd))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			db, err := openDB(ctx, cfg, conn, cli.FlagString(cmd, "db"))
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			if len(args) == 1 {
				ddl, err := showCreateTable(ctx, db, args[0])
				if err != nil {
					var myErr *gomysql.MySQLError
					if errors.As(err, &myErr) && myErr.Number == 1146 {
						return output.NewError(output.CodeQueryError,
							"table not found: "+args[0], "list tables with muxcat mysql tables")
					}
					return classifyErr(err, "query failed")
				}
				return renderDDL(cmd, name, ddl, start)
			}

			rs, err := db.QueryContext(ctx,
				`SELECT TABLE_NAME FROM information_schema.TABLES
				 WHERE TABLE_SCHEMA = DATABASE() AND TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME`)
			if err != nil {
				return classifyErr(err, "query failed")
			}
			tables := make([]string, 0)
			for rs.Next() {
				var tbl string
				if err := rs.Scan(&tbl); err != nil {
					_ = rs.Close()
					return classifyErr(err, "failed to read results")
				}
				tables = append(tables, tbl)
			}
			_ = rs.Close()
			if err := rs.Err(); err != nil {
				return classifyErr(err, "failed to read results")
			}

			ddls := make([]string, 0, len(tables))
			for _, tbl := range tables {
				ddl, err := showCreateTable(ctx, db, tbl)
				if err != nil {
					return classifyErr(err, "query failed")
				}
				ddls = append(ddls, ddl)
			}
			return renderDDL(cmd, name, strings.Join(ddls, ";\n\n"), start)
		},
	}
	c.Flags().String("db", "", "override the connection's database for this invocation")
	return c
}

// SHOW CREATE TABLE also returns views, with two extra metadata columns.
func showCreateTable(ctx context.Context, db *sql.DB, table string) (string, error) {
	rows, err := queryMaps(ctx, db, "SHOW CREATE TABLE "+quoteIdent(table))
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", sql.ErrNoRows
	}
	return createDDL(rows[0])
}

func createDDL(row map[string]any) (string, error) {
	for _, key := range []string{"Create Table", "Create View"} {
		if ddl, ok := row[key].(string); ok {
			return ddl, nil
		}
	}
	return "", errors.New("SHOW CREATE TABLE returned no DDL column")
}

// quoteIdent quotes a MySQL identifier with backticks.
func quoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func renderDDL(cmd *cobra.Command, connName, ddl string, start time.Time) error {
	if ddl != "" {
		ddl += ";"
	}
	return cli.RenderResult(cmd, &output.Result{
		Value:    ddl,
		JSONData: map[string]any{"ddl": ddl},
		Syntax:   "sql",
	}, meta(connName, start, false))
}
