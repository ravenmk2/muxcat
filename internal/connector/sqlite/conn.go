package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newConnCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "conn",
		Short: "Manage sqlite connections",
		Long: `Manage sqlite connections. conn add creates a same-named instance
(database file path) and connection (readonly policy) in one
step. The default connection is used when -c/--conn is not
passed.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(
		newConnAddCmd(),
		newConnLsCmd(),
		newConnShowCmd(),
		newConnRmCmd(),
		newConnDefaultCmd(),
		newConnTestCmd(),
	)
	return c
}

func newConnAddCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "add <name>",
		Short: "Test and save a connection and its same-named instance",
		Long: `Test the database before saving the connection and same-named instance.
With --ensure-db the test can create a missing file. Use --skip-test to
defer opening it. Choose a different name if the instance is still in use.`,
		Args: cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat sqlite conn add local --path ./app.db --ensure-db --set-default
  muxcat sqlite conn add shared --path ~/data/team.db --timeout 10s --ensure-db --skip-test
  muxcat sqlite conn add ro --path ./app.db --readonly`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			if err := store.CheckAdd(name); err != nil {
				return err
			}

			path := cli.FlagString(cmd, "path")
			readonly := cli.FlagBool(cmd, "readonly")
			if path == "" {
				if !cli.RuntimeFrom(cmd.Context()).Interactive {
					return output.NewError(output.CodeMissingArgument,
						"missing required flag --path (usage: muxcat sqlite conn add <name> --path <file>)",
						"--path is required in non-interactive environments")
				}
				p, ro, err := promptAddForm(cmd)
				if err != nil {
					return err
				}
				path = p
				if !cmd.Flags().Changed("readonly") {
					readonly = ro
				}
			}
			path = ExpandHome(strings.TrimSpace(path))

			timeout := cli.FlagString(cmd, "timeout")
			if timeout != "" {
				if d, err := time.ParseDuration(timeout); err != nil || d <= 0 {
					return output.NewError(output.CodeConfigInvalid,
						"invalid --timeout value: "+timeout, "examples: 5s, 1m (must be > 0)")
				}
			}
			ensureDb := cli.FlagBool(cmd, "ensure-db")
			if path != ":memory:" && !ensureDb {
				if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
					return output.NewError(output.CodeConfigInvalid,
						"database file does not exist: "+path,
						"pass --ensure-db to create it on first use")
				}
			}

			inst := Instance{Path: path, EnsureDb: ensureDb}
			conn := Connection{Instance: name, Readonly: readonly, Timeout: timeout}
			if _, err := cli.AddConnection(cmd, store, name, inst, conn, func() (*output.Result, error) {
				candidate := &Config{Instances: map[string]Instance{name: inst}}
				return probeConnection(cmd.Context(), cli.ProbeOptions(cmd), candidate, name, conn, start)
			}); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: fmt.Sprintf("added connection %s (%s)", name, path),
			}, meta(name, start, false))
		},
	}
	c.Flags().String("path", "", "database file path (supports ~ expansion)")
	c.Flags().Bool("readonly", false, "open read-only (mode=ro)")
	c.Flags().String("timeout", "", "command timeout for this connection, overrides the global --timeout (e.g. 5s)")
	c.Flags().Bool("ensure-db", false, "allow the connection test or first use to create a missing database file")
	cli.AddConnFlags(c)
	return c
}

// promptAddForm fills in missing arguments with a huh form, only on a TTY.
func promptAddForm(cmd *cobra.Command) (path string, readonly bool, err error) {
	err = cli.RunConnAddForm(cmd, huh.NewGroup(
		huh.NewInput().
			Title("Database file path").
			Validate(func(s string) error {
				if strings.TrimSpace(s) == "" {
					return errors.New("path must not be empty")
				}
				return nil
			}).
			Value(&path),
		huh.NewConfirm().
			Title("Read-only mode?").
			Value(&readonly),
	))
	return path, readonly, err
}

func newConnLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List all connections",
		Args:  cobra.NoArgs,
		Example: `  muxcat sqlite conn ls
  muxcat sqlite conn ls --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			names := make([]string, 0, len(cfg.Connections))
			for n := range cfg.Connections {
				names = append(names, n)
			}
			sort.Strings(names)
			rows := make([][]any, 0, len(names))
			for _, n := range names {
				conn := cfg.Connections[n]
				def := ""
				if n == cfg.DefaultConnection {
					def = "*"
				}
				path, err := cfg.instancePath(conn)
				if err != nil {
					path = "<broken instance: " + conn.Instance + ">"
				}
				rows = append(rows, []any{n, path, conn.Readonly, def})
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"name", "path", "readonly", "default"},
				Rows:    rows,
			}, meta("", start, false))
		},
	}
}

func newConnShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show connection details",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat sqlite conn show local
  muxcat sqlite conn show local --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			name := args[0]
			conn, ok := cfg.Connections[name]
			if !ok {
				return connNotFound(name)
			}
			path, err := cfg.instancePath(conn)
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{Value: map[string]any{
				"name":     name,
				"instance": conn.Instance,
				"path":     path,
				"readonly": conn.Readonly,
				"timeout":  conn.Timeout,
				"ensureDb": cfg.Instances[conn.Instance].EnsureDb,
				"default":  name == cfg.DefaultConnection,
			}}, meta(name, start, false))
		},
	}
}

func newConnRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <name>",
		Short:   "Remove a connection (its instance is removed too when unreferenced)",
		Args:    cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat sqlite conn rm ro --yes`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			name := args[0]
			_, ok := cfg.Connections[name]
			if !ok {
				return connNotFound(name)
			}
			if !cli.FlagBool(cmd, "yes") {
				if !cli.RuntimeFrom(cmd.Context()).Interactive {
					return output.NewError(output.CodeMissingArgument,
						"removing a connection requires confirmation", "pass --yes in non-interactive environments")
				}
				confirm := false
				form := huh.NewForm(huh.NewGroup(
					huh.NewConfirm().Title("Remove connection " + name + "?").Value(&confirm),
				))
				if err := cli.RunPrompt(cmd, form); err != nil {
					return err
				}
				if !confirm {
					return output.NewError(output.CodeGeneral, "cancelled", "")
				}
			}

			if err := cfg.remove(name); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: "removed connection " + name,
			}, meta(name, start, false))
		},
	}
}

func newConnDefaultCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "default <name>",
		Short:   "Set the default connection",
		Args:    cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat sqlite conn default local`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			if _, err := store.SetDefault(name); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: "default connection set to " + name,
			}, meta(name, start, false))
		},
	}
}

func newConnTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "test <name>",
		Short: "Test a connection by reading the database schema version",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat sqlite conn test local
  muxcat sqlite conn test ro --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			name, conn, err := resolve(cfg, args[0])
			if err != nil {
				return err
			}
			result, err := probeConnection(cmd.Context(), cli.ProbeOptions(cmd), cfg, name, conn, start)
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, result, meta(name, start, false))
		},
	}
}

func probeConnection(ctx context.Context, opts connector.ProbeOptions, cfg *Config, name string, conn Connection, start time.Time) (*output.Result, error) {
	timeout, err := queryTimeout(conn, opts.Timeout)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if opts.Batch {
		// Use mode=ro at open time, even when ensureDb permits creation.
		path, err := cfg.instancePath(conn)
		if err != nil {
			return nil, err
		}
		if path != ":memory:" {
			if _, err := os.Stat(path); err != nil {
				return nil, output.NewError(output.CodeConnectFailed, "database file unavailable", "")
			}
			conn.Readonly = true
		}
	}
	db, _, err := openDB(ctx, cfg, conn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	// A constant SELECT can succeed without reading an invalid database file.
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version); err != nil {
		return nil, classifyErr(err, "connection test failed")
	}
	latency := time.Since(start).Milliseconds()
	return &output.Result{
		Value:   map[string]any{"ok": true, "latency_ms": latency},
		Message: fmt.Sprintf("connection ok (%d ms)", latency),
	}, nil
}

func connNotFound(name string) *output.Error {
	return output.NewError(output.CodeConnNotFound,
		"connection not found: "+name, "list connections with muxcat sqlite conn ls")
}
