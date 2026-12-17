package cli

import (
	"strings"
	"testing"
)

func TestUpgradeThemeColor(t *testing.T) {
	for _, color := range []bool{true, false} {
		theme := newUpgradeTheme(color)
		for _, got := range []string{
			theme.header.Render("text"), theme.version.Render("text"),
			theme.path.Render("text"), theme.success.Render("text"),
		} {
			if color && !strings.Contains(got, "\x1b[") || !color && got != "text" {
				t.Fatalf("color=%v: unexpected style %q", color, got)
			}
		}
	}
}
