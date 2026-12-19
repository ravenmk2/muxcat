package postgres

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/secret"
)

func newConnCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "conn",
		Short: "Manage postgres connections",
		Long: `Manage postgres connections. conn add creates a same-named instance
(endpoint: host, port, tls) and connection (credentials, default
database, policies) in one step. Passwords are stored encrypted and
never echoed by ls/show. The default connection is used when
-c/--conn is not passed. PGHOST, PGPORT, PGPASSWORD and password files
are ignored. Use conn set-passwd to save a password.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(
		newConnAddCmd(),
		cli.NewConnPasswdCmd(store, masterKey, func(c *Connection) (*string, error) { return &c.Password, nil }),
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
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat postgres conn add local --host 127.0.0.1 --username postgres --set-default
  muxcat postgres conn add prod --host db.example.com --username app --password s3cret --database shop --tls --set-default
  muxcat postgres conn add ro --host db.example.com --username app --database shop --readonly --skip-test`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			if err := store.CheckAdd(name); err != nil {
				return err
			}

			host := strings.TrimSpace(cli.FlagString(cmd, "host"))
			port, _ := cmd.Flags().GetInt("port")
			username := cli.FlagString(cmd, "username")
			password := cli.FlagString(cmd, "password")
			database := cli.FlagString(cmd, "database")
			tlsOn := cli.FlagBool(cmd, "tls")
			readonly := cli.FlagBool(cmd, "readonly")
			if host == "" {
				if !cli.RuntimeFrom(cmd.Context()).Interactive {
					return output.NewError(output.CodeMissingArgument,
						"missing required flag --host (usage: muxcat postgres conn add <name> --host <host>)",
						"--host is required in non-interactive environments")
				}
				form, err := promptAddForm(cmd)
				if err != nil {
					return err
				}
				host = form.host
				if !cmd.Flags().Changed("port") {
					port = form.port
				}
				if !cmd.Flags().Changed("username") {
					username = form.username
				}
				if !cmd.Flags().Changed("password") {
					password = form.password
				}
				if !cmd.Flags().Changed("database") {
					database = form.database
				}
				if !cmd.Flags().Changed("tls") {
					tlsOn = form.tls
				}
				if !cmd.Flags().Changed("readonly") {
					readonly = form.readonly
				}
			}
			if port < 1 || port > 65535 {
				return output.NewError(output.CodeConfigInvalid,
					fmt.Sprintf("invalid port: %d", port), "valid range: 1-65535")
			}
			timeout := cli.FlagString(cmd, "timeout")
			if timeout != "" {
				if d, err := time.ParseDuration(timeout); err != nil || d <= 0 {
					return output.NewError(output.CodeConfigInvalid,
						"invalid --timeout value: "+timeout, "examples: 5s, 1m (must be > 0)")
				}
			}

			encPassword := ""
			if password != "" {
				// Only the flag carries a plaintext credential (form input
				// does not); it is encrypted before being written to disk.
				if cmd.Flags().Changed("password") {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(),
						"Warning: --password passes the credential in plaintext; prefer an interactive prompt or edit "+FileName)
				}
				key, _, err := masterKey()
				if err != nil {
					return err
				}
				enc, err := secret.Encrypt(key, []byte(password))
				if err != nil {
					return err
				}
				encPassword = enc
			}

			inst := Instance{
				Host: host,
				Port: port,
				TLS:  tlsOn,
			}
			conn := Connection{
				Instance: name,
				Username: username,
				Password: encPassword,
				Database: database,
				Readonly: readonly,
				Timeout:  timeout,
			}
			if _, err := cli.AddConnection(cmd, store, name, inst, conn, func() (*output.Result, error) {
				candidate := &Config{Instances: map[string]Instance{name: inst}}
				return probeConnection(cmd.Context(), cli.ProbeOptions(cmd), candidate, name, conn, start)
			}); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: fmt.Sprintf("added connection %s (%s:%d, db %s)", name, host, port, database),
			}, meta(name, start, false))
		},
	}
	c.Flags().String("host", "", "server host")
	c.Flags().Int("port", 5432, "server port")
	c.Flags().String("username", "", "user name")
	c.Flags().String("password", "", "password (plaintext flag; stored encrypted)")
	c.Flags().String("database", "", "default database (empty = postgres)")
	c.Flags().Bool("tls", false, "require a TLS encrypted connection")
	c.Flags().Bool("readonly", false, "read-only connection (server-side runtime param + client-side guard)")
	c.Flags().String("timeout", "", "command timeout for this connection, overrides the global --timeout (e.g. 5s)")
	cli.AddConnFlags(c)
	return c
}

// addForm holds the answers of the interactive conn add form.
type addForm struct {
	host     string
	port     int
	username string
	password string
	database string
	tls      bool
	readonly bool
}

// promptAddForm fills in missing arguments with a huh form, only on a TTY.
func promptAddForm(cmd *cobra.Command) (addForm, error) {
	var form addForm
	portStr := "5432"
	if err := cli.RunConnAddForm(cmd, huh.NewGroup(
		huh.NewInput().
			Title("Host").
			Validate(func(s string) error {
				if strings.TrimSpace(s) == "" {
					return errors.New("host must not be empty")
				}
				return nil
			}).
			Value(&form.host),
		huh.NewInput().
			Title("Port").
			Validate(intRange("port", 1, 65535)).
			Value(&portStr),
		huh.NewInput().Title("Username (optional)").Value(&form.username),
		huh.NewInput().
			Title("Password (optional)").
			EchoMode(huh.EchoModePassword).
			Value(&form.password),
		huh.NewInput().Title("Database (optional, default postgres)").Value(&form.database),
		huh.NewConfirm().Title("TLS?").Value(&form.tls),
		huh.NewConfirm().Title("Read-only?").Value(&form.readonly),
	)); err != nil {
		return form, err
	}
	form.port, _ = strconv.Atoi(portStr)
	return form, nil
}

// intRange validates a numeric huh input.
func intRange(name string, min, max int) func(string) error {
	return func(s string) error {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < min || n > max {
			return fmt.Errorf("%s must be an integer in [%d, %d]", name, min, max)
		}
		return nil
	}
}

func newConnLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List all connections",
		Args:  cobra.NoArgs,
		Example: `  muxcat postgres conn ls
  muxcat postgres conn ls --json`,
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
				addrStr, tlsOn := "?", false
				if inst, ok := cfg.Instances[conn.Instance]; ok {
					addrStr = addr(inst)
					tlsOn = inst.TLS
				}
				rows = append(rows, []any{n, addrStr, conn.Username, conn.Database, tlsOn, conn.Readonly, def})
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"name", "addr", "user", "database", "tls", "readonly", "default"},
				Rows:    rows,
			}, meta("", start, false))
		},
	}
}

func newConnShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show connection details (the password is never echoed)",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat postgres conn show local
  muxcat postgres conn show local --json`,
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
			inst, err := cfg.instanceOf(conn)
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{Value: map[string]any{
				"name":     name,
				"instance": conn.Instance,
				"host":     inst.Host,
				"port":     inst.Port,
				"database": conn.Database,
				"tls":      inst.TLS,
				"username": conn.Username,
				"readonly": conn.Readonly,
				"timeout":  conn.Timeout,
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
		Example: `  muxcat postgres conn rm ro --yes`,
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
		Example: `  muxcat postgres conn default prod`,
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
		Short: "Test a connection (PING + SELECT version()) and report latency",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat postgres conn test local
  muxcat postgres conn test prod --json`,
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
	db, err := openDB(ctx, cfg, conn, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	var version string
	if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
		return nil, classifyErr(err, "connection test failed")
	}
	latency := time.Since(start).Milliseconds()
	return &output.Result{
		Value:   map[string]any{"ok": true, "latency_ms": latency, "version": version},
		Message: fmt.Sprintf("connection ok (%d ms, %s)", latency, version),
	}, nil
}

func connNotFound(name string) *output.Error {
	return output.NewError(output.CodeConnNotFound,
		"connection not found: "+name, "list connections with muxcat postgres conn ls")
}
