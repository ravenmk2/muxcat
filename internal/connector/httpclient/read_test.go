package httpclient

import (
	"context"
	"io"
	"strings"
	"testing"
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
