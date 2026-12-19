package cli

import (
	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
)

// ProbeOptions preserves diagnostics for single-connection commands.
func ProbeOptions(cmd *cobra.Command) connector.ProbeOptions {
	return connector.ProbeOptions{Timeout: FlagTimeout(cmd), Stderr: cmd.ErrOrStderr()}
}

// AddConnFlags registers the save options shared by all conn add commands.
func AddConnFlags(cmd *cobra.Command) {
	cmd.Flags().Bool("set-default", false, "set as the default connection")
	cmd.Flags().Bool("skip-test", false, "save without running conn test (local validation still applies)")
}

// RunConnAddForm respects an explicit flag, including --skip-test=false.
func RunConnAddForm(cmd *cobra.Command, groups ...*huh.Group) error {
	test := true
	if !cmd.Flags().Changed("skip-test") {
		groups = append(groups, huh.NewGroup(huh.NewConfirm().
			Title("Test connection before saving?").
			Affirmative("Yes").Negative("Skip test").Value(&test)))
	}
	form := huh.NewForm(groups...)
	if err := RunPrompt(cmd, form); err != nil {
		return err
	}
	if !test {
		return cmd.Flags().Set("skip-test", "true")
	}
	return nil
}

// AddConnection probes the in-memory candidate before taking the write lock.
// Store.Add rechecks name conflicts under the lock. Only the add command
// renders a result, even when the probe succeeds.
func AddConnection[I, C any](
	cmd *cobra.Command, store config.Store[I, C], name string, inst I, conn C,
	probe func() (*output.Result, error),
) (*config.Connector[I, C], error) {
	if !FlagBool(cmd, "skip-test") {
		if _, err := probe(); err != nil {
			// Driver errors and server responses may echo supplied credentials.
			failure := output.ToError(err)
			code := failure.Code
			message := probeFailureMessage(code)
			safe := output.NewError(code, message+". Connection was not saved.",
				"check the connection settings or use --skip-test to save without testing")
			safe.Meta = failure.Meta
			return nil, safe
		}
	}
	return store.Add(name, inst, conn, FlagBool(cmd, "set-default"))
}

// Never reuse driver errors, response bodies or hints as probe diagnostics.
func probeFailureMessage(code string) string {
	switch code {
	case output.CodeAuthFailed:
		return "authentication failed"
	case output.CodeTimeout:
		return "connection test timed out"
	case output.CodeConnectFailed:
		return "could not connect"
	case output.CodeConfigInvalid:
		return "invalid configuration"
	case output.CodeKeyUnavailable:
		return "master key unavailable"
	case output.CodeQueryError:
		return "connection probe failed"
	default:
		return "connection test failed"
	}
}
