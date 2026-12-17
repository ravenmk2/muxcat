package httpclient

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/ravenmk2/muxcat/internal/output"
)

func TestRawResultPreservesBody(t *testing.T) {
	headers := map[string]string{
		"Content-Type": "application/json", "Set-Cookie": "s3cret",
		"X-Access-Token": "s3cret", "Api-Key": "s3cret", "X-Auth-Token": "",
	}
	data := RawResult(200, headers, []byte(`{"a":9007199254740993,"a":4.2300}`), true).Payload()
	raw, err := json.Marshal(data)
	if err != nil || !strings.Contains(string(raw), `"body":{"a":9007199254740993,"a":4.2300}`) || strings.Contains(string(raw), "s3cret") {
		t.Fatal("raw JSON or header redaction mismatch")
	}
	if !strings.Contains(string(raw), `"X-Access-Token":"***"`) || !strings.Contains(string(raw), `"X-Auth-Token":""`) {
		t.Fatal("credential header presence was lost")
	}
	raw, err = json.Marshal(RawResult(200, headers, []byte{0, 255}, true).Payload())
	if err != nil || !strings.Contains(string(raw), `"body":"AP8="`) || !strings.Contains(string(raw), `"body_encoding":"base64"`) {
		t.Fatal("binary response did not round-trip")
	}
	if got := RawResult(200, headers, []byte{0, 255}, false).Value; got != "HTTP 200\n\x00\xff" {
		t.Fatal("text passthrough changed response bytes")
	}
}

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
