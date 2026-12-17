package rabbitmq

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/gofrs/flock"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newUserCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "user",
		Short: "Manage broker users",
		Long: `Manage broker users: list them, show one, add one (with a
password and tags), change a password, or delete one. Passwords are
never echoed in any output; grant access to vhosts with the
permission group.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(
		newUserLsCmd(),
		newUserShowCmd(),
		newUserAddCmd(),
		newUserPasswdCmd(),
		newUserDeleteCmd(),
	)
	return c
}

// userTags renders the tags field across versions: a comma-separated
// string on older servers, a list on newer ones.
func userTags(v any) string {
	if s := str(v); s != "" {
		return s
	}
	if ts, ok := v.([]any); ok {
		out := make([]string, 0, len(ts))
		for _, t := range ts {
			out = append(out, str(t))
		}
		return strings.Join(out, ",")
	}
	return ""
}

func newUserLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List users (GET /api/users)",
		Args:  cobra.NoArgs,
		Example: `  muxcat rabbitmq user ls
  muxcat rabbitmq user ls --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET", "/api/users", nil)
			if err != nil {
				return err
			}
			arr, err := decodeArray(resp.body)
			if err != nil {
				return err
			}
			rows := make([][]any, 0, len(arr))
			for _, item := range arr {
				u := obj(item)
				rows = append(rows, []any{
					str(u["name"]), userTags(u["tags"]), u["is_internal"],
				})
			}
			rows, truncated := output.ApplyLimit(rows, cli.FlagLimit(cmd))
			return cli.RenderResult(cmd, &output.Result{
				Columns:  []string{"name", "tags", "is_internal"},
				Rows:     rows,
				JSONData: arr,
			}, meta(name, start, truncated))
		},
	}
}

func newUserShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show a user's detail (GET /api/users/<name>)",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat rabbitmq user show admin
  muxcat rabbitmq user show admin --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET", "/api/users/"+esc(args[0]), nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:    raw,
				JSONData: raw,
				Syntax:   "yaml",
			}, meta(name, start, false))
		},
	}
}

// resolveUserPassword resolves the password for user add/passwd: the
// --password flag (plaintext, warned on stderr) wins; otherwise an
// interactive session prompts for it. required=true (user passwd)
// additionally rejects an empty password in both modes: a PUT without a
// password would silently clear it server-side.
// The returned password lives in memory only and is never echoed.
func resolveUserPassword(cmd *cobra.Command, required bool) (string, error) {
	var password string
	switch {
	case cmd.Flags().Changed("password"):
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(),
			"Warning: --password passes the credential in plaintext; prefer an interactive prompt")
		password = cli.FlagString(cmd, "password")
	case cli.RuntimeFrom(cmd.Context()).Interactive:
		form := huh.NewForm(huh.NewGroup(
			huh.NewInput().
				Title("Password (empty for no password)").
				EchoMode(huh.EchoModePassword).
				Value(&password),
		))
		if err := cli.RunPrompt(cmd, form); err != nil {
			return "", err
		}
	case required:
		return "", output.NewError(output.CodeMissingArgument,
			"missing required flag --password in non-interactive environments",
			"pass --password, or run on a TTY for the password prompt")
	}
	if required && password == "" {
		return "", output.NewError(output.CodeConfigInvalid,
			"empty password is not allowed for user passwd",
			"a password change requires a non-empty password; to make a login-less user, delete it and re-add it with user add (no --password)")
	}
	return password, nil
}

// putUser never forwards a server error body: it may echo a submitted
// password, including transformed values that literal redaction would miss.
func putUser(cmd *cobra.Command, cl *client, user, password, tags string, createOnly bool) error {
	m := map[string]any{"tags": tags}
	if password != "" {
		m["password"] = password
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	resp, err := cl.roundTrip(cmd.Context(), http.MethodPut, "/api/users/"+esc(user), body, "", createOnly)
	if err != nil {
		return cl.read.RedactError(err)
	}
	if resp.status >= 200 && resp.status < 300 {
		return nil
	}
	if createOnly && (resp.status == http.StatusPreconditionFailed || resp.status == http.StatusConflict) {
		return output.NewError(output.CodeConfigInvalid, "user already exists or creation conflicted", "check the user before retrying")
	}
	code := output.CodeQueryError
	if resp.status == http.StatusUnauthorized || resp.status == http.StatusForbidden {
		code = output.CodeAuthFailed
	}
	return output.NewError(code, fmt.Sprintf("user write failed (HTTP %d)", resp.status), "check account permissions, user tags and password policy")
}

// userExists probes GET /api/users/<name>: 404 means the name is free.
func userExists(cmd *cobra.Command, cl *client, user string) (bool, error) {
	path := "/api/users/" + esc(user)
	resp, err := cl.exchange(cmd.Context(), http.MethodGet, path, nil, "")
	if err != nil {
		return false, cl.read.RedactError(err)
	}
	if resp.status == http.StatusNotFound {
		return false, nil
	}
	if resp.status < 200 || resp.status >= 300 {
		return false, cl.read.RedactError(classifyStatus(resp.status, cl.read.DiagnosticBody(resp.body), path))
	}
	return true, nil
}

// currentUserTags reads a user's existing tags (as a comma string), so a
// password change does not wipe them.
func currentUserTags(cmd *cobra.Command, cl *client, user string) (string, error) {
	resp, err := cl.do(cmd.Context(), "GET", "/api/users/"+esc(user), nil)
	if err != nil {
		return "", err
	}
	raw, err := decodeBody(resp.body)
	if err != nil {
		return "", err
	}
	return userTags(obj(raw)["tags"]), nil
}

// Serialize the check and conditional PUT across local muxcat processes.
// Other clients still depend on the server enforcing If-None-Match.
func createUser(cmd *cobra.Command, cl *client, user, password, tags string) error {
	path, err := config.Path(".rabbitmq-user-add.lock")
	if err != nil {
		return err
	}
	lock := flock.New(path)
	ok, err := lock.TryLock()
	if err != nil {
		return output.NewError(output.CodeConfigInvalid, "cannot lock RabbitMQ user creation", "check write permissions on the muxcat configuration directory")
	}
	if !ok {
		return output.NewError(output.CodeQueryError, "another RabbitMQ user creation is in progress", "retry after it finishes")
	}
	defer func() { _ = lock.Unlock() }()
	exists, err := userExists(cmd, cl, user)
	if err != nil {
		return err
	}
	if exists {
		return output.NewError(output.CodeConfigInvalid, "user already exists: "+user, "change its password with user passwd, or remove it first with user delete")
	}
	return putUser(cmd, cl, user, password, tags, true)
}

func newUserAddCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "add <name>",
		Short: "Create a user (PUT /api/users/<name>)",
		Long: `Create a user. After prompting, check that the name is free and send
a conditional PUT. Concurrent adds sharing one config directory are
serialized. Avoid concurrent changes on servers that ignore
If-None-Match: a PUT without a password can clear an existing one.
Use user passwd to change an existing password.`,
		Args: cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat rabbitmq user add alice --tags administrator
  muxcat rabbitmq user add bob --password s3cr3t --tags management
  muxcat rabbitmq user add carol`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if err := requireWritable(conn, "user add"); err != nil {
				return err
			}
			password, err := resolveUserPassword(cmd, false)
			if err != nil {
				return err
			}
			tags := strings.Join(splitTags(cli.FlagString(cmd, "tags")), ",")
			if err := createUser(cmd, cl, args[0], password, tags); err != nil {
				return err
			}
			message := "added user " + args[0]
			if password == "" {
				message += " (no password set; the user cannot log in yet)"
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:   map[string]any{"user": args[0], "tags": tags, "created": true},
				Message: message,
			}, meta(name, start, false))
		},
	}
	c.Flags().String("password", "", "user password (plaintext flag; prefer the interactive prompt)")
	c.Flags().String("tags", "", "comma-separated user tags (e.g. administrator,management)")
	return c
}

func newUserPasswdCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "passwd <name>",
		Short: "Change a user's password (PUT /api/users/<name>)",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat rabbitmq user passwd alice
  muxcat rabbitmq user passwd alice --password n3w-s3cr3t`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if err := requireWritable(conn, "user passwd"); err != nil {
				return err
			}
			password, err := resolveUserPassword(cmd, true)
			if err != nil {
				return err
			}
			// The PUT requires the tags field; keep the user's existing
			// tags so the password change does not strip roles.
			tags, err := currentUserTags(cmd, cl, args[0])
			if err != nil {
				return err
			}
			if err := putUser(cmd, cl, args[0], password, tags, false); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:   map[string]any{"user": args[0], "password_changed": true},
				Message: "changed password of user " + args[0],
			}, meta(name, start, false))
		},
	}
	c.Flags().String("password", "", "new password (plaintext flag; prefer the interactive prompt)")
	return c
}

func newUserDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "delete <name>",
		Aliases: []string{"del", "rm"},
		Short:   "Delete a user (DELETE /api/users/<name>)",
		Args:    cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat rabbitmq user delete bob
  muxcat rabbitmq user rm bob`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if err := requireWritable(conn, "user delete"); err != nil {
				return err
			}
			if _, err := cl.do(cmd.Context(), "DELETE", "/api/users/"+esc(args[0]), nil); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:   map[string]any{"user": args[0], "deleted": true},
				Message: "deleted user " + args[0],
			}, meta(name, start, false))
		},
	}
}

// splitTags parses a comma-separated tag list.
func splitTags(raw string) []string {
	var out []string
	for _, t := range strings.Split(raw, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}
