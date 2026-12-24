// Package cli assembles muxcat's cobra command tree: root, the config
// group, connector registration and mounting, and the unified error exit.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"

	"charm.land/lipgloss/v2"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
)

// Runtime is the command runtime environment, stored in the command context.
type Runtime struct {
	// TTY is true if and only if both stdin and stdout are terminals.
	TTY bool
	// Interactive indicates interactive prompts are allowed; globally
	// disabled when not on a TTY.
	Interactive bool
	defaults    *defaults
}

type runtimeKey struct{}

// WithRuntime stores the runtime environment in a context.
func WithRuntime(ctx context.Context, rt *Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, rt)
}

// RuntimeFrom extracts the runtime environment; when absent it returns a
// safe non-TTY default.
func RuntimeFrom(ctx context.Context) *Runtime {
	if ctx == nil {
		return &Runtime{}
	}
	if rt, ok := ctx.Value(runtimeKey{}).(*Runtime); ok {
		return rt
	}
	return &Runtime{}
}

// StdinIsTerminal checks the input stream independently of output redirection.
func StdinIsTerminal(cmd *cobra.Command) bool {
	f, ok := cmd.InOrStdin().(*os.File)
	return ok && isatty.IsTerminal(f.Fd())
}

// NewRoot builds the root command and mounts all subcommands.
func NewRoot(version string) *cobra.Command {
	root := &cobra.Command{
		Use:   "muxcat",
		Short: "Universal CLI client for infrastructure backends",
		// The first line carries the version in plain text, without styling.
		Long: `🐱 muxcat — universal CLI client for infrastructure backends (` + version + `)

One CLI for databases, caches, message queues and observability
platforms, with uniform connection management and a structured output
contract. Credentials are stored encrypted (enc:v1:) and never echoed
in any output mode.

Getting started (three steps):
  1. Add a connection:  muxcat redis conn add local --host 127.0.0.1 --set-default
  2. Run commands:      muxcat redis get mykey
  3. Pick another conn: muxcat redis get mykey -c other

Inspect local connections with muxcat conn ls or muxcat tui.
Test configured connections with muxcat conn test.
Run muxcat doctor for offline configuration and credential checks.

Every level explains itself: muxcat <connector> --help,
muxcat <connector> <command> --help. Global contracts:
  muxcat help output   envelope shape, output modes, meta fields
  muxcat help errors   error format, error codes, exit codes`,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			tty := isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
			defs := loadDefaults()
			cmd.SetContext(WithRuntime(cmd.Context(), &Runtime{TTY: tty, Interactive: tty, defaults: &defs}))
			if _, err := resolveMode(cmd, defs); err != nil {
				return err
			}
			if n, err := cmd.Flags().GetInt("limit"); err == nil && n < 0 {
				return output.NewError(output.CodeConfigInvalid, "--limit must be non-negative", "use 0 for unlimited rows")
			}
			if d, err := cmd.Flags().GetDuration("timeout"); err == nil && d <= 0 {
				return output.NewError(output.CodeConfigInvalid, "--timeout must be positive", "examples: 5s, 1m")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	pf := root.PersistentFlags()
	pf.StringP("conn", "c", "", "connection name (a connection of a connector instance)")
	pf.String("output", "auto", "output mode: "+output.ModeChoices+" (md lists fields vertically, explicit auto overrides configured output)")
	pf.Bool("json", false, "shortcut for --output json; takes precedence over --output")
	pf.Duration("timeout", DefaultTimeout, "positive command timeout")
	pf.Int("limit", DefaultLimit, "maximum number of rows returned by queries (0 disables the cap)")
	pf.Bool("yes", false, "skip confirmation prompts and assume yes")
	pf.Bool("no-color", false, "disable colored output")

	root.AddCommand(newConfigCmd())
	root.AddCommand(newConnectorCmd(), newConnCmd(), newDoctorCmd(), newTUICmd())
	root.AddCommand(newUpgradeCmd(version))
	root.AddCommand(newHelpTopics()...)
	for _, c := range connector.Commands() {
		root.AddCommand(c)
	}
	registerHelpTemplate(root)
	return root
}

// Execute runs the root command and returns the exit code. It is the
// program's single error exit: structured errors returned by commands are
// rendered here uniformly (envelope to stdout with --json, plain text with
// highlighted Error:/Hint: labels to stderr otherwise) and mapped to exit
// codes by error code.
func Execute(version string) int {
	root := NewRoot(version)
	if cmd, err := root.ExecuteC(); err != nil {
		return exitError(cmd, err, os.Args[1:])
	}
	return output.ExitOK
}

// Cobra can fail before parsing any flags, or stop at the first invalid
// value. ParseAll observes flag boundaries without setting any option again.
func usageMode(cmd *cobra.Command, args []string, defs defaults) output.Mode {
	flags := pflag.NewFlagSet("usage", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.ParseErrorsAllowlist.UnknownFlagsHandling = pflag.IgnoreUnknownFlag
	flags.AddFlagSet(cmd.Flags())
	flags.AddFlagSet(cmd.Root().PersistentFlags())
	var format string
	var jsonOut bool
	_ = flags.ParseAll(args, func(flag *pflag.Flag, value string) error {
		switch flag.Name {
		case "json":
			jsonOut, _ = strconv.ParseBool(value)
		case "output":
			format = value
			defs.output = ""
		}
		return nil
	})
	mode, _ := output.ResolveMode(format, jsonOut, defs.output, false)
	return mode
}

func exitError(cmd *cobra.Command, err error, args []string) int {
	e := output.ToError(err)
	defs := commandDefaults(cmd)
	mode, _ := resolveMode(cmd, defs)
	if RuntimeFrom(cmd.Context()).defaults == nil {
		mode = usageMode(cmd, args, defs)
		if e.Code == output.CodeGeneral {
			// Cobra errors can quote argument values, including credentials.
			e = output.NewError(output.CodeMissingArgument, "invalid command or arguments", "see "+cmd.CommandPath()+" --help for usage")
		}
	}
	if mode == output.ModeJSON {
		env := output.Failure(e, e.Meta)
		_ = output.WriteEnvelope(cmd.OutOrStdout(), env)
	} else {
		noColor, _ := cmd.Root().PersistentFlags().GetBool("no-color")
		color := output.ResolveColor(defs.color, noColor, isatty.IsTerminal(os.Stderr.Fd()))
		renderError(cmd.ErrOrStderr(), e, color)
	}
	return output.ExitCode(e)
}

// renderError writes the plain-text error form (the stderr path), with the
// Error:/Hint: labels highlighted when color is on. The message bodies stay
// unstyled so pipes and logs lose nothing but the ANSI labels.
func renderError(w io.Writer, e *output.Error, color bool) {
	errStyle, hintStyle := lipgloss.NewStyle(), lipgloss.NewStyle()
	if color {
		errStyle = errStyle.Bold(true).Foreground(lipgloss.Color("#E06C75"))
		hintStyle = hintStyle.Foreground(lipgloss.Color("#2D9CDB"))
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", errStyle.Render("Error:"), e.Message)
	if e.Hint != "" {
		_, _ = fmt.Fprintf(w, "%s %s\n", hintStyle.Render("Hint:"), e.Hint)
	}
}

// ExactArgs validates the positional argument count; a missing argument
// yields MISSING_ARGUMENT + hint, guaranteeing non-TTY runs fail fast
// instead of waiting for input.
func ExactArgs(n int, usage string, names ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < n {
			return output.NewError(output.CodeMissingArgument,
				fmt.Sprintf("missing required argument <%s> (usage: %s %s)", names[len(args)], cmd.CommandPath(), usage),
				"see "+cmd.CommandPath()+" --help for full usage")
		}
		if len(args) > n {
			return output.NewError(output.CodeMissingArgument,
				fmt.Sprintf("too many arguments (usage: %s %s)", cmd.CommandPath(), usage),
				"see "+cmd.CommandPath()+" --help for full usage")
		}
		return nil
	}
}
