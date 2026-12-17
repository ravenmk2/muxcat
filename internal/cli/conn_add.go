package cli

import (
	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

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
	form := huh.NewForm(groups...).WithInput(cmd.InOrStdin()).WithOutput(cmd.ErrOrStderr())
	if err := form.RunWithContext(cmd.Context()); err != nil {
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
			message := "connection test failed"
			switch code {
			case output.CodeAuthFailed:
				message = "authentication failed"
			case output.CodeTimeout:
				message = "connection test timed out"
			case output.CodeConnectFailed:
				message = "could not connect"
			}
			safe := output.NewError(code, message+". Connection was not saved.",
				"check the connection settings or use --skip-test to save without testing")
			safe.Meta = failure.Meta
			return nil, safe
		}
	}
	return store.Add(name, inst, conn, FlagBool(cmd, "set-default"))
}
