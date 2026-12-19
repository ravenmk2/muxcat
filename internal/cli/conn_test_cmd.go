package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newConnTestCmd() *cobra.Command {
	var kind string
	var concurrency int
	var failedOnly bool
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Test configured connections across connectors",
		Long: `Test all configured connections, including non-default connections.
Each test uses the saved connection timeout or falls back to --timeout
and the configured default. --failed-only and --limit only filter the
report. Any failure makes the command exit with a nonzero status.
For one connection, use muxcat <connector> conn test <name> instead of -c.

SQLite files are opened read-only and never created. MQTT uses a random
client ID to avoid disconnecting an existing session. Use muxcat mqtt
conn test <name> to check credentials tied to a fixed client ID.`,
		Args: cobra.NoArgs,
		Example: `  muxcat conn test
  muxcat conn test --connector redis --timeout 5s
  muxcat conn test --concurrency 8 --failed-only
  muxcat conn test --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if concurrency < 1 {
				return output.NewError(output.CodeConfigInvalid, "--concurrency must be positive", "use 1 to run tests sequentially")
			}
			if cmd.Flags().Changed("conn") {
				return output.NewError(output.CodeConfigInvalid, "--conn cannot select a single connection across connectors", "use muxcat <connector> conn test <name>")
			}
			kinds := connector.Names()
			if cmd.Flags().Changed("connector") {
				if !slices.Contains(kinds, kind) {
					return output.NewError(output.CodeConnectorUnknown, "unknown connector", "run muxcat connector ls")
				}
				kinds = []string{kind}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			// Restore the default interrupt handler while slow drivers clean up.
			defer context.AfterFunc(ctx, stop)()
			start := time.Now()
			var checks []connectionCheck
			for _, kind := range kinds {
				probes, err := connector.LoadProbes(kind)
				if err != nil {
					// Count a broken file once. Its connection list cannot be trusted.
					checks = append(checks, connectionCheck{kind: kind, status: output.CodeConfigInvalid})
					continue
				}
				for _, probe := range probes {
					checks = append(checks, connectionCheck{kind: kind, probe: probe})
				}
			}
			runChecks(ctx, checks, concurrency, FlagTimeout(cmd))
			return renderChecks(cmd, checks, failedOnly, time.Since(start))
		},
	}
	cmd.Flags().StringVar(&kind, "connector", "", "test only this connector type")
	cmd.Flags().IntVar(&concurrency, "concurrency", 4, "maximum simultaneous connection tests")
	cmd.Flags().BoolVar(&failedOnly, "failed-only", false, "show only failed checks")
	return cmd
}

type connectionCheck struct {
	kind      string
	probe     connector.Probe
	status    string
	latencyMS int64
}

// Each slot has one writer. Preserve discovery order even when a later
// probe finishes first, including for selection of the exit code.
func runChecks(ctx context.Context, checks []connectionCheck, concurrency int, timeout time.Duration) {
	jobs := make(chan *connectionCheck)
	var workers sync.WaitGroup
	for range min(concurrency, len(checks)) {
		workers.Go(func() {
			for check := range jobs {
				if ctx.Err() != nil {
					return
				}
				start := time.Now()
				err := check.probe.Run(ctx, timeout)
				check.latencyMS = time.Since(start).Milliseconds()
				if ctx.Err() != nil {
					return
				}
				check.status = "OK"
				if err != nil {
					check.status = output.ToError(err).Code
				}
			}
		})
	}
dispatch:
	for i := range checks {
		if checks[i].status != "" {
			continue
		}
		select {
		case jobs <- &checks[i]:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	workers.Wait()
}

func checkStyle(column string, value any, _ bool) (string, bool) {
	if column != "status" {
		return "", false
	}
	color := "#E06C75"
	switch value {
	case "OK":
		color = "#2D9C77"
	case output.CodeTimeout:
		color = "#E5B354"
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render(fmt.Sprint(value)), true
}

func renderChecks(cmd *cobra.Command, checks []connectionCheck, failedOnly bool, elapsed time.Duration) error {
	res := &output.Result{
		Columns:   []string{"connector", "name", "instance", "status", "latency_ms", "detail"},
		Rows:      make([][]any, 0, len(checks)),
		CellStyle: &output.CellStyle{ColumnStyle: checkStyle},
	}
	first, failed := "", 0
	for _, check := range checks {
		status, detail := check.status, ""
		var latency any = check.latencyMS
		if status == "OK" {
			if failedOnly {
				continue
			}
		} else {
			failed++
			if status == "" {
				status, detail, latency = "CANCELED", "test canceled", nil
			} else {
				detail = probeFailureMessage(status)
				if check.probe.Run == nil {
					latency = nil
				}
			}
			if first == "" {
				first = status
			}
		}
		res.Rows = append(res.Rows, []any{check.kind, check.probe.Name, check.probe.Instance, status, latency, detail})
	}
	meta := output.Meta{ElapsedMS: elapsed.Milliseconds()}
	res.Rows, meta.Truncated = output.ApplyLimit(res.Rows, FlagLimit(cmd))
	total := len(checks)
	res.JSONData = map[string]any{
		"columns": res.Columns, "rows": res.Rows,
		"summary": map[string]int{"total": total, "passed": total - failed, "failed": failed},
	}
	res.TableFooter = fmt.Sprintf("%d checks · %d passed · %d failed · %s", total, total-failed, failed, elapsed.Round(time.Millisecond))
	if failed > 0 {
		if first == "CANCELED" {
			first = output.CodeGeneral
		}
		err := output.NewError(first, fmt.Sprintf("%d of %d connection checks failed", failed, total),
			"use muxcat <connector> conn test <name> for details or muxcat doctor for local checks")
		return RenderPartial(cmd, res, meta, err)
	}
	return RenderResult(cmd, res, meta)
}
