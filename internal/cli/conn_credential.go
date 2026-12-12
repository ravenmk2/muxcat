package cli

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/secret"
)

// NewConnPasswdCmd uses the same --password flag as conn add.
func NewConnPasswdCmd[I, C any](
	store config.Store[I, C],
	masterKey func() ([]byte, secret.Source, error),
	passwordField func(*C) (*string, error),
) *cobra.Command {
	cmd := NewConnCredentialCmd(store, masterKey, "set-passwd", "password", "password", passwordField)
	cmd.Aliases = []string{"passwd"}
	return cmd
}

// NewConnCredentialCmd edits a copy of the connection. The connector
// selects its encrypted field and can reject incompatible auth modes
// before any prompt, stdin read or key lookup.
func NewConnCredentialCmd[I, C any](
	store config.Store[I, C],
	masterKey func() ([]byte, secret.Source, error),
	command, flag, label string,
	credentialField func(*C) (*string, error),
) *cobra.Command {
	connector := strings.TrimSuffix(store.File, ".json")
	invocation := fmt.Sprintf("muxcat %s conn %s local", connector, command)
	env := "NEW_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
	c := &cobra.Command{
		Use:   command + " <name>",
		Short: "Update the " + label + " stored locally for a connection",
		Long: fmt.Sprintf(`Save a new encrypted %s for an existing connection.
The command preserves custom top-level configuration fields. It does
not contact the server or change the server account.

On a terminal, enter the new value at the masked prompt. For scripts,
pipe one non-empty line to --%s-stdin. Spaces are preserved.`, label, flag),
		Example: fmt.Sprintf(`  %s
  printf '%%s' "$%s" | %s --%s-stdin`, invocation, env, invocation, flag),
		Args: ExactArgs(1, "<name>", "name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name := args[0]
			cfg, err := store.Load()
			if err != nil {
				return err
			}
			conn, ok := cfg.Connections[name]
			if !ok {
				return store.NotFound(name)
			}
			field, err := credentialField(&conn)
			if err != nil {
				return err
			}
			plain, err := readConnCredential(cmd, flag, label)
			if err != nil {
				return err
			}
			defer clear(plain)
			if len(plain) == 0 {
				return output.NewError(output.CodeConfigInvalid, label+" must not be empty", "")
			}
			key, _, err := masterKey()
			if err != nil {
				return err
			}
			*field, err = secret.Encrypt(key, plain)
			if err != nil {
				return err
			}
			if err := store.ReplaceConnection(name, cfg, conn); err != nil {
				return err
			}
			return RenderResult(cmd, &output.Result{
				Message: "updated local " + label + " for connection " + name,
			}, output.Meta{Connector: connector, Connection: name, ElapsedMS: time.Since(start).Milliseconds()})
		},
	}
	c.Flags().String(flag, "", "new "+label+" (plaintext flag, stored encrypted)")
	c.Flags().Bool(flag+"-stdin", false, "read the new "+label+" from redirected standard input")
	// Flag parsing errors can include the invalid value verbatim.
	c.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error {
		return output.NewError(output.CodeMissingArgument, "invalid command options", "see "+cmd.CommandPath()+" --help for usage")
	})
	return c
}

func readConnCredential(cmd *cobra.Command, flag, label string) ([]byte, error) {
	stdin := FlagBool(cmd, flag+"-stdin")
	switch {
	case cmd.Flags().Changed(flag):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Warning: --%s passes the credential in plaintext. Prefer the prompt or --%s-stdin.\n", flag, flag)
		if stdin {
			return nil, output.NewError(output.CodeConfigInvalid, "--"+flag+" and --"+flag+"-stdin are mutually exclusive", "")
		}
		return []byte(FlagString(cmd, flag)), nil
	case stdin:
		in := cmd.InOrStdin()
		if f, ok := in.(*os.File); ok && isatty.IsTerminal(f.Fd()) {
			return nil, output.NewError(output.CodeMissingArgument, "--"+flag+"-stdin requires redirected input", "omit the flag for a masked prompt")
		}
		scanner := bufio.NewScanner(in)
		var value []byte
		for scanner.Scan() {
			if value != nil || bytes.ContainsRune(scanner.Bytes(), '\r') {
				clear(value)
				return nil, output.NewError(output.CodeConfigInvalid, "--"+flag+"-stdin expects a single line", "")
			}
			value = bytes.Clone(scanner.Bytes())
		}
		if scanner.Err() != nil {
			clear(value)
			return nil, output.NewError(output.CodeGeneral, "failed to read "+label+" from stdin", "")
		}
		return value, nil
	case RuntimeFrom(cmd.Context()).Interactive:
		var value string
		form := huh.NewForm(huh.NewGroup(
			huh.NewInput().Title("New " + label).EchoMode(huh.EchoModePassword).Value(&value),
		)).WithOutput(cmd.ErrOrStderr())
		if err := form.Run(); err != nil {
			return nil, output.NewError(output.CodeGeneral, label+" prompt cancelled or unavailable", "")
		}
		return []byte(value), nil
	default:
		return nil, output.NewError(output.CodeMissingArgument, "missing new "+label,
			"use --"+flag+"-stdin or --"+flag+", or run on a terminal for a masked prompt")
	}
}
