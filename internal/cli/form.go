package cli

import (
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/output"
)

// RunPrompt keeps interactive prompts off the command's result stream.
func RunPrompt(cmd *cobra.Command, form *huh.Form) error {
	return runForm(cmd, form, cmd.ErrOrStderr())
}

func runForm(cmd *cobra.Command, form *huh.Form, out io.Writer) error {
	f, ok := out.(*os.File)
	tty := ok && isatty.IsTerminal(f.Fd())
	if !output.ResolveColor(commandDefaults(cmd).color, FlagBool(cmd, "no-color"), tty) {
		// Keep cursor movement and keyboard handling in monochrome mode.
		form.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII))
		form.WithTheme(huh.ThemeFunc(monochromeFormTheme))
	}
	if os.Getenv("TERM") == "dumb" {
		// Huh's accessible prompts bypass the Bubble Tea renderer.
		out = &colorprofile.Writer{Forward: out, Profile: colorprofile.NoTTY}
	}
	// WithProgramOptions replaces the program options, so bind I/O last.
	return form.WithInput(cmd.InOrStdin()).WithOutput(out).RunWithContext(cmd.Context())
}

func monochromeFormTheme(dark bool) *huh.Styles {
	theme := huh.ThemeBase(dark)
	// Replace one space on each side with brackets so toggling never shifts the labels.
	button := lipgloss.NewStyle().MarginRight(1)
	selected := button.Padding(0, 1).Transform(func(label string) string { return "[" + label + "]" })
	other := button.Padding(0, 2)
	theme.Focused.FocusedButton, theme.Blurred.FocusedButton = selected, selected
	theme.Focused.BlurredButton, theme.Blurred.BlurredButton = other, other
	return theme
}
