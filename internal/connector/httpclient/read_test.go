package httpclient

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/ravenmk2/muxcat/internal/output"
)

func TestReadRetryDeadline(t *testing.T) {
	var deadlines []time.Time
	cfg := ReadConfig{Connector: "example", Connection: "local"}
	_, err := Read(context.Background(), cfg, time.Second, "", func(ctx context.Context) (*int, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("missing deadline")
		}
		deadlines = append(deadlines, deadline)
		return nil, TransportError(output.NewError(output.CodeConnectFailed, "EOF", ""), io.EOF, true)
	}, func(*int) string { return "" })
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || err == nil || !strings.Contains(err.Error(), "retries=1") {
		t.Fatalf("deadlines=%v error=%v", deadlines, err)
	}
}

func TestDiagnosticRedactionAndBodyTimeout(t *testing.T) {
	cfg := ReadConfig{Secrets: func() []string { return []string{"s3cret", "topsecret"} }}
	original := output.NewError(output.CodeQueryError, "echo s3cret", "hint topsecret").WithData("raw data")
	got := output.ToError(cfg.RedactError(original))
	if got.Message != "echo ***" || got.Hint != "hint ***" || got.Data != original.Data || got == original {
		t.Fatal("redaction damaged partial data or leaked a credential")
	}
	if _, err := ReadBody(iotest.ErrReader(context.DeadlineExceeded)); err == nil || output.ToError(err).Code != output.CodeTimeout || output.ExitCode(err) != 3 {
		t.Fatal("response body deadline should be TIMEOUT")
	}
}
