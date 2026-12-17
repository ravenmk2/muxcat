package cli

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestConnAddFormTestChoice(t *testing.T) {
	for _, tc := range []struct {
		name, flag, input string
		skip              bool
	}{
		{"default", "", "\r", false},
		{"skip", "", "n", true},
		{"explicit skip", "true", "", true},
		{"explicit test", "false", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			AddConnFlags(cmd)
			if tc.flag != "" {
				if err := cmd.Flags().Set("skip-test", tc.flag); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			cmd.SetContext(ctx)
			cmd.SetIn(strings.NewReader(tc.input))
			cmd.SetErr(io.Discard)
			if err := RunConnAddForm(cmd); err != nil {
				t.Fatal(err)
			}
			if FlagBool(cmd, "skip-test") != tc.skip {
				t.Fatal("unexpected test choice")
			}
		})
	}
}
