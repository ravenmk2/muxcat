package cli

import (
	"errors"
	"fmt"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newTUICmd() *cobra.Command {
	return &cobra.Command{
		Use: "tui", Short: "Browse local connections and command help interactively",
		Long: `Pick a connector to see its local connections and browse commands.
Choose a command to view its flags. No commands are executed and no
connections are opened. Requires a terminal and text output.`,
		Args: cobra.NoArgs, Example: `  muxcat tui
  muxcat tui --output table`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !RuntimeFrom(cmd.Context()).Interactive || JSONMode(cmd) {
				return output.NewError(output.CodeUnsupportedOperation, "tui requires an interactive terminal and text output", "use muxcat conn ls or muxcat connector describe instead")
			}
			if err := browse(cmd); err != nil && !errors.Is(err, huh.ErrUserAborted) {
				return err
			}
			return nil
		},
	}
}

func browse(cmd *cobra.Command) error {
	items, err := listConnections()
	if err != nil {
		return err
	}
	choose := func(title, description string, choices []string) (int, error) {
		options := make([]huh.Option[int], len(choices))
		for i, label := range choices {
			options[i] = huh.NewOption(label, i)
		}
		var index int
		field := huh.NewSelect[int]().Title(title).Description(description).Options(options...).Height(12).Value(&index)
		err := huh.NewForm(huh.NewGroup(field)).WithInput(cmd.InOrStdin()).WithOutput(cmd.OutOrStdout()).Run()
		return index, err
	}
	names := connector.Names()
	for {
		idx, err := choose("muxcat", "Browse offline. Use / to filter.", append(names, "Quit"))
		if err != nil || idx == len(names) {
			return err
		}
		kind := names[idx]
		var conns []string
		for _, item := range items {
			if item.connector != kind {
				continue
			}
			label := fmt.Sprintf("%q → %q", item.name, item.instance)
			if item.isDefault {
				label += " (default)"
			}
			if item.readonly {
				label += " (readonly)"
			}
			conns = append(conns, label)
		}
		if len(conns) == 0 {
			conns = append(conns, "No local connections")
		}
		infos := describe(cmd.Root(), kind)
		choices := []string{"Back", "Local connections"}
		for _, info := range infos {
			choices = append(choices, info.Path)
		}
		for {
			n, err := choose(kind, "Browse local connections or command flags.", choices)
			if err != nil {
				return err
			}
			if n == 0 {
				break
			}
			if n == 1 {
				if _, err := choose(kind+" connections", "Names and instance references", append([]string{"Back"}, conns...)); err != nil {
					return err
				}
				continue
			}
			info := infos[n-2]
			flags := []string{"Back"}
			for _, flag := range info.Flags {
				flags = append(flags, fmt.Sprintf("--%s (%s)  %s", flag.Name, flag.Type, flag.Usage))
			}
			if _, err := choose(info.Usage, info.Summary, flags); err != nil {
				return err
			}
		}
	}
}
