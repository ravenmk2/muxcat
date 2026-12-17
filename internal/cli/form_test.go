package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
)

func TestMonochromeConfirmSelection(t *testing.T) {
	for _, negative := range []string{"No", "Skip test"} {
		yes := true
		field := huh.NewConfirm().Affirmative("Yes").Negative(negative).Value(&yes)
		field.WithTheme(huh.ThemeFunc(monochromeFormTheme))
		field.WithWidth(60)
		for _, focused := range []bool{true, false} {
			if focused {
				field.Focus()
			} else {
				field.Blur()
			}
			yes = true
			on := ansi.Strip(field.View())
			yes = false
			off := ansi.Strip(field.View())
			if !strings.Contains(on, "[Yes]") || strings.Contains(on, "["+negative+"]") ||
				!strings.Contains(off, "["+negative+"]") || strings.Contains(off, "[Yes]") {
				t.Fatalf("ambiguous buttons (focused=%t): %q, %q", focused, on, off)
			}
			if strings.Index(on, "Yes") != strings.Index(off, "Yes") ||
				strings.Index(on, negative) != strings.Index(off, negative) {
				t.Fatalf("shifting buttons (focused=%t): %q, %q", focused, on, off)
			}
		}
	}
}

func TestRunPromptMaskedAbort(t *testing.T) {
	t.Setenv("TERM", "xterm")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(WithRuntime(ctx, &Runtime{Interactive: true, TTY: true, defaults: &defaults{}}))
	cmd.Flags().Bool("no-color", true, "")
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader("\x03"))
	const secret = "topsecret"
	password := secret
	field := huh.NewInput().Title("Password").EchoMode(huh.EchoModePassword).Value(&password)
	form := huh.NewForm(huh.NewGroup(field)).WithWidth(80)
	if view := field.View(); !strings.Contains(view, "Password") || strings.Contains(view, secret) {
		t.Fatal("expected a masked password field")
	}
	if err := RunPrompt(cmd, form); !errors.Is(err, huh.ErrUserAborted) {
		t.Fatal("expected Ctrl+C to abort the prompt")
	}
	if stdout.Len() != 0 || strings.Contains(stderr.String(), secret) {
		t.Fatal("prompt wrote to stdout or exposed the credential")
	}
}

func TestRunPromptDumbTerminal(t *testing.T) {
	t.Setenv("TERM", "dumb")
	cmd := &cobra.Command{}
	cmd.SetContext(WithRuntime(t.Context(), &Runtime{Interactive: true, TTY: true, defaults: &defaults{}}))
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader("guest\n"))
	var name string
	form := huh.NewForm(huh.NewGroup(huh.NewInput().Title("Username").Value(&name)))
	if err := RunPrompt(cmd, form); err != nil {
		t.Fatal(err)
	}
	if name != "guest" || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Username") || strings.Contains(stderr.String(), "\x1b") {
		t.Fatal("expected plain text prompt on stderr and input from the command")
	}
}
