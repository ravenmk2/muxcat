package cli

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ravenmk2/muxcat/internal/output"
)

func TestBatchConcurrency(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		checks := make([]connectionCheck, 7)
		var calls, active, peak atomic.Int32
		for i := range checks {
			checks[i].probe.Run = func(ctx context.Context, timeout time.Duration) error {
				if timeout != 3*time.Second {
					t.Error("timeout was not forwarded")
				}
				calls.Add(1)
				n := active.Add(1)
				for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				defer active.Add(-1)
				if i == 0 {
					time.Sleep(2 * time.Second)
					return output.NewError(output.CodeAuthFailed, "s3cret", "topsecret")
				}
				time.Sleep(time.Second)
				if i == 1 {
					return output.NewError(output.CodeTimeout, "topsecret", "")
				}
				return nil
			}
		}
		runChecks(t.Context(), checks, 2, 3*time.Second)
		if calls.Load() != 7 || peak.Load() != 2 || active.Load() != 0 {
			t.Fatal("wrong worker count or missing probes")
		}
		if checks[0].status != output.CodeAuthFailed || checks[0].latencyMS != 2000 || checks[1].status != output.CodeTimeout || checks[6].status != "OK" {
			t.Fatal("results did not retain probe order and individual timings")
		}
		cmd, buf := partialCmd(true)
		err := renderChecks(cmd, checks, true, 4*time.Second)
		if err == nil || output.ExitCode(err) != output.ExitAuth || buf.Len() != 0 {
			t.Fatal("wrong first error or premature output")
		}
		e := output.ToError(err)
		raw, err := json.Marshal(output.Failure(e, e.Meta))
		if err != nil || strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), "topsecret") {
			t.Fatal("raw diagnostics in report")
		}
	})
}

func TestBatchCancellation(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	checks := make([]connectionCheck, 4)
	for i := range checks {
		checks[i].probe.Run = func(ctx context.Context, _ time.Duration) error {
			calls.Add(1)
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}
	}
	runChecks(ctx, checks, 1, time.Second)
	if calls.Load() != 1 {
		t.Fatal("started more probes after cancellation")
	}
	cmd, buf := partialCmd(false)
	err := renderChecks(cmd, checks, false, time.Second)
	if err == nil || output.ExitCode(err) != output.ExitGeneral || strings.Count(buf.String(), "CANCELED") != 4 {
		t.Fatal("canceled checks must not look successful")
	}
}

func TestBatchUsage(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	for _, args := range [][]string{{"--concurrency", "0"}, {"--concurrency", "-1"}, {"--connector", "unknown"}, {"--connector="}, {"-c", "guest"}, {"guest"}} {
		code, out, stderr := invoke(t, append([]string{"conn", "test", "--json"}, args...)...)
		if code != output.ExitUsage || !json.Valid([]byte(out)) || stderr != "" {
			t.Fatalf("expected a single usage error for %v", args)
		}
	}
}
