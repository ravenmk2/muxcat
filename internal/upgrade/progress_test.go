package upgrade

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestBarColorAndFinish(t *testing.T) {
	var out strings.Builder
	bar := NewBar(&out, true, true)
	bar.Update(1, 2)
	bar.Finish()
	colored := out.String()
	if !strings.Contains(colored, "\x1b[") {
		t.Fatalf("colored progress missing ANSI: %q", colored)
	}

	out.Reset()
	bar = NewBar(&out, true, false)
	bar.Update(1, 2)
	bar.Finish()
	bar.Finish()
	bar.Update(2, 2)
	plain := out.String()
	if plain != ansi.Strip(colored) || !strings.HasPrefix(plain, "\r█") || !strings.HasSuffix(plain, "░  50%\n") {
		t.Fatalf("unexpected plain progress: %q", plain)
	}
}

func TestBarDisabledAndUnknownLength(t *testing.T) {
	var out strings.Builder
	bar := NewBar(&out, false, true)
	bar.Update(1, 2)
	bar.Finish()
	if out.Len() != 0 {
		t.Fatalf("disabled progress wrote %q", out.String())
	}
	bar = NewBar(&out, true, false)
	bar.Update(1024, 0)
	bar.Finish()
	if got := out.String(); got != "\rdownloaded 1.0 KB\n" {
		t.Fatalf("unknown length progress: %q", got)
	}
}
