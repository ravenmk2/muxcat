package httpclient

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/ravenmk2/muxcat/internal/output"
)

func TestReadLimited(t *testing.T) {
	for _, s := range []string{"", "ab", "abc", "abcd"} {
		b, err := readLimited(strings.NewReader(s), 3)
		if len(s) <= 3 {
			if err != nil || string(b) != s {
				t.Fatal("incorrect response at or below the cap")
			}
		} else if b != nil || err == nil || output.ToError(err).Code != output.CodeQueryError {
			t.Fatal("oversized response succeeded")
		}
	}
	if _, err := ReadBody(iotest.ErrReader(errors.New("s3cret"))); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatal("unsafe read error")
	}
}
