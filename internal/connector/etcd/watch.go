package etcd

import (
	"context"
	"encoding/json"
	"time"

	"github.com/spf13/cobra"
	mvccpb "go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newWatchCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "watch <key>",
		Short: "Watch a key or prefix and collect a bounded batch of events",
		Long: `Watch a key (or a prefix with --prefix) and collect events until
--max-events have been seen or --timeout elapses, then print the
collected batch at once. --rev starts watching at a historical
revision. This is a bounded collector, not a follower: the command
always terminates on its own. Non-UTF-8 keys and values use
{"base64":"..."} objects. If a batch exceeds the event limit,
meta.truncated is true. Watch errors include events already collected.`,
		Args: cli.ExactArgs(1, "<key>", "key"),
		Example: `  muxcat etcd watch mykey
  muxcat etcd watch /services/ --prefix --max-events 20 --timeout 30s
  muxcat etcd watch mykey --rev 100 --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			maxEvents, _ := cmd.Flags().GetInt("max-events")
			if maxEvents <= 0 {
				return output.NewError(output.CodeMissingArgument,
					"--max-events must be > 0", "")
			}
			rev, _ := cmd.Flags().GetInt64("rev")
			if rev < 0 {
				return output.NewError(output.CodeMissingArgument,
					"--rev must be >= 0", "")
			}
			cfg, name, conn, err := resolveTarget(cmd)
			if err != nil {
				return err
			}
			window, timeout, err := watchTimeouts(cmd, conn)
			if err != nil {
				return err
			}
			setup, cancelSetup := context.WithTimeout(cmd.Context(), timeout)
			client, err := openClient(setup, cfg, conn, timeout)
			cancelSetup()
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			var opts []clientv3.OpOption
			if cli.FlagBool(cmd, "prefix") {
				opts = append(opts, clientv3.WithPrefix())
			}
			if rev > 0 {
				opts = append(opts, clientv3.WithRev(rev))
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), window)
			defer cancel()
			ch := client.Watch(ctx, args[0], opts...)
			events := make([]map[string]any, 0)
			var watchErr error
			truncated := false
		collect:
			for len(events) < maxEvents {
				select {
				case resp, ok := <-ch:
					if !ok {
						break collect
					}
					if err := resp.Err(); err != nil {
						watchErr = classifyErr(err, "watch failed")
						break collect
					}
					for i, ev := range resp.Events {
						events = append(events, watchEvent(ev))
						if len(events) >= maxEvents {
							truncated = i+1 < len(resp.Events)
							break collect
						}
					}
				case <-ctx.Done():
					break collect
				}
			}
			if watchErr != nil && len(events) == 0 {
				return watchErr
			}
			res := &output.Result{JSONData: events}
			if !cli.JSONMode(cmd) {
				b, err := json.MarshalIndent(events, "", "  ")
				if err != nil {
					return output.NewError(output.CodeGeneral, "cannot encode watch events", "")
				}
				res.Value = string(b)
				res.Syntax = "json"
			}
			m := meta(cfg, conn, name, start, truncated)
			if watchErr != nil {
				return cli.RenderPartial(cmd, res, m, watchErr)
			}
			return cli.RenderResult(cmd, res, m)
		},
	}
	c.Flags().Bool("prefix", false, "watch every key under the prefix")
	c.Flags().Int64("rev", 0, "start watching at this revision (0 = current)")
	c.Flags().Int("max-events", 10, "stop collecting after this many events")
	c.Flags().Duration("timeout", 10*time.Second, "collection window after connection setup (independent of connection timeout)")
	return c
}

// The connection timeout bounds setup only. Watch collection starts afterwards.
func watchTimeouts(cmd *cobra.Command, conn Connection) (window, setup time.Duration, err error) {
	window, _ = cmd.Flags().GetDuration("timeout")
	setup, err = queryTimeout(conn, window)
	return
}

// watchEvent converts a clientv3 event to the envelope shape; DELETE
// events carry no value.
func watchEvent(ev *clientv3.Event) map[string]any {
	e := map[string]any{
		"type":         ev.Type.String(),
		"key":          kvBytes(ev.Kv.Key),
		"mod_revision": ev.Kv.ModRevision,
	}
	if ev.Type != mvccpb.DELETE {
		e["value"] = kvBytes(ev.Kv.Value)
	}
	return e
}
