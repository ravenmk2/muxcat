package etcd

import (
	"context"
	"errors"
	"fmt"
	"sort"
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
		Short: "Manage etcd connections",
		Long: `Manage etcd connections. conn add creates a same-named instance
(endpoints, TLS material) and connection (credentials, policies) in
one step; one instance can back multiple connections (e.g. admin +
readonly user). Passwords are stored encrypted and never echoed by
ls/show. The default connection is used when -c/--conn is not
passed.`,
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
		Example: `  muxcat etcd conn add local --endpoints 127.0.0.1:2379 --set-default
  muxcat etcd conn add prod --endpoints h1.example.com:2379,h2.example.com:2379 --tls --cacert ./ca.pem
  muxcat etcd conn add ro --endpoints 127.0.0.1:2379 --username alice --password s3cret --readonly --skip-test`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			if err := store.CheckAdd(name); err != nil {
				return err
			}

			endpointsFlag := strings.TrimSpace(cli.FlagString(cmd, "endpoints"))
			username := cli.FlagString(cmd, "username")
			password := cli.FlagString(cmd, "password")
			tlsOn := cli.FlagBool(cmd, "tls")
			readonly := cli.FlagBool(cmd, "readonly")
			if endpointsFlag == "" {
				if !cli.RuntimeFrom(cmd.Context()).Interactive {
					return output.NewError(output.CodeMissingArgument,
						"missing required flag --endpoints (usage: muxcat etcd conn add <name> --endpoints <host:port>[,<host:port>...])",
						"--endpoints is required in non-interactive environments")
				}
				form, err := promptAddForm(cmd)
				if err != nil {
					return err
				}
				endpointsFlag = form.endpoints
				if !cmd.Flags().Changed("username") {
					username = form.username
				}
				if !cmd.Flags().Changed("password") {
					password = form.password
				}
				if !cmd.Flags().Changed("tls") {
					tlsOn = form.tls
				}
				if !cmd.Flags().Changed("readonly") {
					readonly = form.readonly
				}
			}
			endpoints, err := parseEndpoints(endpointsFlag)
			if err != nil {
				return err
			}
			timeout := cli.FlagString(cmd, "timeout")
			if timeout != "" {
				if d, err := time.ParseDuration(timeout); err != nil || d <= 0 {
					return output.NewError(output.CodeConfigInvalid,
						"invalid --timeout value: "+timeout, "examples: 5s, 1m (must be > 0)")
				}
			}
			cacert := cli.FlagString(cmd, "cacert")
			cert := cli.FlagString(cmd, "cert")
			key := cli.FlagString(cmd, "key")
			if !tlsOn && (cacert != "" || cert != "" || key != "") {
				return output.NewError(output.CodeConfigInvalid,
					"--cacert/--cert/--key require --tls", "")
			}
			if (cert == "") != (key == "") {
				return output.NewError(output.CodeConfigInvalid,
					"client TLS requires both --cert and --key", "")
			}

			encPassword := ""
			if password != "" {
				// Only the flag carries a plaintext credential (form input
				// does not); it is encrypted before being written to disk.
				if cmd.Flags().Changed("password") {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(),
						"Warning: --password passes the credential in plaintext; prefer an interactive prompt or edit "+FileName)
				}
				mk, _, err := masterKey()
				if err != nil {
					return err
				}
				enc, err := secret.Encrypt(mk, []byte(password))
				if err != nil {
					return err
				}
				encPassword = enc
			}

			inst := Instance{
				Endpoints: endpoints,
				TLS:       tlsOn,
				CACert:    cacert,
				Cert:      cert,
				Key:       key,
			}
			conn := Connection{
				Instance:       name,
				Username:       username,
				Password:       encPassword,
				Readonly:       readonly,
				AllowDangerous: cli.FlagBool(cmd, "allow-dangerous"),
				Timeout:        timeout,
			}
			cfg, err := cli.AddConnection(cmd, store, name, inst, conn, func() (*output.Result, error) {
				candidate := &Config{Instances: map[string]Instance{name: inst}}
				return probeConnection(cmd.Context(), cli.ProbeOptions(cmd), candidate, name, conn, start)
			})
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: fmt.Sprintf("added connection %s (%s)", name, endpointsText(cfg.Instances[name])),
			}, meta((*Config)(cfg), conn, name, start, false))
		},
	}
	c.Flags().String("endpoints", "", "comma-separated endpoint list (host:port[,host:port...])")
	c.Flags().String("username", "", "auth username (empty = no auth)")
	c.Flags().String("password", "", "password (plaintext flag; stored encrypted)")
	c.Flags().Bool("tls", false, "enable TLS")
	c.Flags().String("cacert", "", "CA certificate file (requires --tls)")
	c.Flags().String("cert", "", "client certificate file (requires --tls and --key)")
	c.Flags().String("key", "", "client key file (requires --tls and --cert)")
	c.Flags().Bool("readonly", false, "allow read commands only")
	c.Flags().Bool("allow-dangerous", false, "allow dangerous operations (del --prefix)")
	c.Flags().String("timeout", "", "command timeout for this connection, overrides the global --timeout (e.g. 5s)")
	cli.AddConnFlags(c)
	return c
}

// addForm holds the answers of the interactive conn add form.
type addForm struct {
	endpoints string
	username  string
	password  string
	tls       bool
	readonly  bool
}

// promptAddForm fills in missing arguments with a huh form, only on a TTY.
func promptAddForm(cmd *cobra.Command) (addForm, error) {
	var form addForm
	if err := cli.RunConnAddForm(cmd, huh.NewGroup(
		huh.NewInput().
			Title("Endpoints (comma-separated host:port)").
			Validate(func(s string) error {
				if _, err := parseEndpoints(s); err != nil {
					return errors.New(output.ToError(err).Message)
				}
				return nil
			}).
			Value(&form.endpoints),
		huh.NewInput().Title("Username (optional)").Value(&form.username),
		huh.NewInput().
			Title("Password (optional)").
			EchoMode(huh.EchoModePassword).
			Value(&form.password),
		huh.NewConfirm().Title("TLS?").Value(&form.tls),
		huh.NewConfirm().Title("Read-only?").Value(&form.readonly),
	)); err != nil {
		return form, err
	}
	return form, nil
}

func newConnLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List all connections",
		Args:  cobra.NoArgs,
		Example: `  muxcat etcd conn ls
  muxcat etcd conn ls --json`,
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
				endpoints, user, tlsOn := "?", conn.Username, false
				if inst, ok := cfg.Instances[conn.Instance]; ok {
					endpoints = endpointsText(inst)
					tlsOn = inst.TLS
				}
				rows = append(rows, []any{n, endpoints, user, tlsOn, conn.Readonly, def})
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"name", "endpoints", "user", "tls", "readonly", "default"},
				Rows:    rows,
			}, meta(cfg, Connection{}, "", start, false))
		},
	}
}

func newConnShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show connection details (the password is never echoed)",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat etcd conn show local
  muxcat etcd conn show local --json`,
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
				"name":           name,
				"instance":       conn.Instance,
				"endpoints":      inst.Endpoints,
				"tls":            inst.TLS,
				"username":       conn.Username,
				"readonly":       conn.Readonly,
				"allowDangerous": conn.AllowDangerous,
				"timeout":        conn.Timeout,
				"default":        name == cfg.DefaultConnection,
			}}, meta(cfg, conn, name, start, false))
		},
	}
}

func newConnRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <name>",
		Short:   "Remove a connection (its instance is removed too when unreferenced)",
		Args:    cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat etcd conn rm ro --yes`,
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
			}, meta(cfg, conn, name, start, false))
		},
	}
}

func newConnDefaultCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "default <name>",
		Short:   "Set the default connection",
		Args:    cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat etcd conn default prod`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			cfg, err := store.SetDefault(name)
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: "default connection set to " + name,
			}, meta((*Config)(cfg), cfg.Connections[name], name, start, false))
		},
	}
}

func newConnTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "test <name>",
		Short: "Test a connection (maintenance Status) and report latency and version",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat etcd conn test local
  muxcat etcd conn test prod --json`,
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
			return cli.RenderResult(cmd, result, meta(cfg, conn, name, start, false))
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
	client, err := openClient(ctx, cfg, conn, timeout)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	inst, err := cfg.instanceOf(conn)
	if err != nil {
		return nil, err
	}
	status, err := client.Status(ctx, inst.Endpoints[0])
	if err != nil {
		return nil, classifyErr(err, "connection test failed")
	}
	latency := time.Since(start).Milliseconds()
	return &output.Result{
		Value:   map[string]any{"ok": true, "latency_ms": latency, "version": status.Version},
		Message: fmt.Sprintf("connection ok (%d ms, etcd %s)", latency, status.Version),
	}, nil
}

func connNotFound(name string) *output.Error {
	return output.NewError(output.CodeConnNotFound,
		"connection not found: "+name, "list connections with muxcat etcd conn ls")
}
