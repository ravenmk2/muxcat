package nacos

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
		Short: "Manage nacos connections",
		Long: `Manage nacos connections. conn add creates a same-named
instance (endpoint url, version pin) and connection (credentials,
namespace, policies) in one step; one instance can back multiple
connections (different users or namespaces). Passwords are stored
encrypted and never echoed by ls/show. The default connection is
used when -c/--conn is not passed.`,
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
		Example: `  muxcat nacos conn add local --url http://127.0.0.1:8848 --username nacos --set-default
  muxcat nacos conn add prod --url https://nacos.example.com --username ops --namespace staging --version 3 --timeout 30s
  muxcat nacos conn add ro --url http://127.0.0.1:8848 --readonly --skip-test`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			if err := store.CheckAdd(name); err != nil {
				return err
			}

			rawURL := strings.TrimSpace(cli.FlagString(cmd, "url"))
			username := cli.FlagString(cmd, "username")
			password := cli.FlagString(cmd, "password")
			namespace := cli.FlagString(cmd, "namespace")
			if namespace == "" {
				namespace = cli.FlagString(cmd, "ns")
			}
			readonly := cli.FlagBool(cmd, "readonly")
			if rawURL == "" {
				if !cli.RuntimeFrom(cmd.Context()).Interactive {
					return output.NewError(output.CodeMissingArgument,
						"missing required flag --url (usage: muxcat nacos conn add <name> --url <url>)",
						"--url is required in non-interactive environments")
				}
				form, err := promptAddForm(cmd)
				if err != nil {
					return err
				}
				rawURL = form.url
				if !cmd.Flags().Changed("username") {
					username = form.username
				}
				if !cmd.Flags().Changed("password") {
					password = form.password
				}
				if !cmd.Flags().Changed("namespace") && !cmd.Flags().Changed("ns") {
					namespace = form.namespace
				}
				if !cmd.Flags().Changed("readonly") {
					readonly = form.readonly
				}
			}
			base, err := normalizeURL(rawURL)
			if err != nil {
				return err
			}
			version := cli.FlagString(cmd, "version")
			switch version {
			case "", "auto":
				version = ""
			case "2", "3":
			default:
				return output.NewError(output.CodeConfigInvalid,
					"invalid --version value: "+version, "valid values: auto|2|3")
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

			inst := Instance{URL: base, Version: version}
			conn := Connection{
				Instance:  name,
				Username:  username,
				Password:  encPassword,
				Namespace: namespace,
				Readonly:  readonly,
				Timeout:   timeout,
			}
			if _, err := cli.AddConnection(cmd, store, name, inst, conn, func() (*output.Result, error) {
				candidate := &Config{Instances: map[string]Instance{name: inst}}
				return probeConnection(cmd.Context(), cli.ProbeOptions(cmd), candidate, name, conn, start)
			}); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Message: fmt.Sprintf("added connection %s (%s)", name, base),
			}, meta(name, start, false))
		},
	}
	c.Flags().String("url", "", "base URL of the Nacos server root, without the /nacos context path (e.g. http://127.0.0.1:8848)")
	c.Flags().String("username", "", "Nacos username (optional; both 2.x without auth and 3.x client-side reads work anonymously)")
	c.Flags().String("password", "", "Nacos password (plaintext flag; stored encrypted)")
	c.Flags().String("namespace", "", "working namespace (default public)")
	c.Flags().String("ns", "", "alias for --namespace")
	c.Flags().String("version", "", "server major version pin: auto|2|3 (default auto, detected on first use)")
	c.Flags().Bool("readonly", false, "allow read operations only")
	c.Flags().String("timeout", "", "command timeout for this connection, overrides the global --timeout (e.g. 5s)")
	cli.AddConnFlags(c)
	return c
}

// addForm holds the answers of the interactive conn add form.
type addForm struct {
	url       string
	username  string
	password  string
	namespace string
	readonly  bool
}

// promptAddForm fills in missing arguments with a huh form, only on a TTY.
func promptAddForm(cmd *cobra.Command) (addForm, error) {
	var form addForm
	if err := cli.RunConnAddForm(cmd, huh.NewGroup(
		huh.NewInput().
			Title("URL").
			Validate(func(s string) error {
				if strings.TrimSpace(s) == "" {
					return errors.New("url must not be empty")
				}
				return nil
			}).
			Value(&form.url),
		huh.NewInput().Title("Username (optional)").Value(&form.username),
		huh.NewInput().
			Title("Password (optional)").
			EchoMode(huh.EchoModePassword).
			Value(&form.password),
		huh.NewInput().Title("Namespace (optional, default public)").Value(&form.namespace),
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
		Example: `  muxcat nacos conn ls
  muxcat nacos conn ls --json`,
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
				urlStr := "?"
				if inst, ok := cfg.Instances[conn.Instance]; ok {
					urlStr = inst.URL
				}
				rows = append(rows, []any{n, urlStr, conn.Username, conn.namespace(), conn.Readonly, def})
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"name", "url", "username", "namespace", "readonly", "default"},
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
		Example: `  muxcat nacos conn show local
  muxcat nacos conn show local --json`,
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
				"name":      name,
				"instance":  conn.Instance,
				"url":       inst.URL,
				"version":   inst.versionPin(),
				"username":  conn.Username,
				"namespace": conn.namespace(),
				"readonly":  conn.Readonly,
				"timeout":   conn.Timeout,
				"default":   name == cfg.DefaultConnection,
			}, Syntax: "yaml"}, meta(name, start, false))
		},
	}
}

func newConnRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <name>",
		Short:   "Remove a connection (its instance is removed too when unreferenced)",
		Args:    cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat nacos conn rm ro --yes`,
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
		Example: `  muxcat nacos conn default prod`,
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
		Short: "Check server reachability, test configured credentials and report latency",
		Long: `Test the connection and report its API version and latency. With a pinned
version and anonymous access, the state endpoint must respond. Restricted
access to the server version does not prevent anonymous connection tests.`,
		Args: cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat nacos conn test local
  muxcat nacos conn test prod --json`,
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
	cl, err := newClient(cfg, conn, timeout)
	if err != nil {
		return nil, err
	}
	cl.read.Connection, cl.read.Stderr = name, opts.Stderr
	if err := cl.ensureReady(ctx); err != nil {
		return nil, err
	}
	// Auto-detection and login each confirm reachability. Without
	// either, the state request is the only network operation.
	serverVersion, err := cl.probeState(ctx)
	if err != nil && cl.versionPin != "auto" && !cl.hasCreds() {
		return nil, err
	}
	auth := "anonymous"
	if cl.hasCreds() {
		auth = "authenticated as " + cl.username
	}
	latency := time.Since(start).Milliseconds()
	value := map[string]any{
		"ok":          true,
		"api_version": fmt.Sprintf("v%d", cl.version),
		"auth":        auth,
		"latency_ms":  latency,
	}
	message := fmt.Sprintf("connection ok (%d ms, nacos %s, %s)", latency, value["api_version"], auth)
	if serverVersion != "" {
		value["server_version"] = serverVersion
		message = fmt.Sprintf("connection ok (%d ms, nacos %s, server %s, %s)", latency, value["api_version"], serverVersion, auth)
	}
	return &output.Result{
		Value:   value,
		Message: message,
	}, nil
}

func connNotFound(name string) *output.Error {
	return output.NewError(output.CodeConnNotFound,
		"connection not found: "+name, "list connections with muxcat nacos conn ls")
}
