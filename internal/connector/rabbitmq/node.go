package rabbitmq

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newNodeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "node",
		Short: "Inspect RabbitMQ cluster nodes",
		Long: `Inspect RabbitMQ cluster nodes: list members with memory,
disk and uptime figures, or show one node's full detail document.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(newNodeLsCmd(), newNodeShowCmd())
	return c
}

func newNodeLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List cluster nodes (GET /api/nodes)",
		Args:  cobra.NoArgs,
		Example: `  muxcat rabbitmq node ls
  muxcat rabbitmq node ls --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET", "/api/nodes", nil)
			if err != nil {
				return err
			}
			arr, err := decodeArray(resp.body)
			if err != nil {
				return err
			}
			rows := make([][]any, 0, len(arr))
			for _, item := range arr {
				n := obj(item)
				rows = append(rows, []any{
					str(n["name"]), n["running"],
					str(n["type"]),
					megaBytes(n["mem_used"]), megaBytes(n["disk_free"]),
					n["fd_used"], n["sockets_used"],
					uptimeStr(n["uptime"]),
				})
			}
			rows, truncated := output.ApplyLimit(rows, cli.FlagLimit(cmd))
			return cli.RenderResult(cmd, &output.Result{
				Columns:  []string{"name", "running", "type", "mem_used", "disk_free", "fd_used", "sockets_used", "uptime"},
				Rows:     rows,
				JSONData: arr,
			}, meta(name, start, truncated))
		},
	}
}

func newNodeShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show one node's full detail (GET /api/nodes/<name>)",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat rabbitmq node show rabbit@host1
  muxcat rabbitmq node show rabbit@host1 --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET", "/api/nodes/"+esc(args[0]), nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:    raw,
				JSONData: raw,
				Syntax:   "yaml",
			}, meta(name, start, false))
		},
	}
}

// megaBytes uses MiB only when that unit preserves the exact byte count.
func megaBytes(v any) string {
	f, ok := jsonutil.Int64(v)
	if !ok {
		if n, ok := v.(json.Number); ok {
			return n.String() + "B"
		}
		return ""
	}
	if f%(1<<20) != 0 {
		return fmt.Sprintf("%dB", f)
	}
	return fmt.Sprintf("%dMiB", f>>20)
}

// uptimeStr renders milliseconds of uptime as a compact duration.
func uptimeStr(v any) string {
	f, ok := jsonutil.Int64(v)
	if !ok {
		return ""
	}
	seconds := f / 1000
	minutes := seconds / 60
	hours := minutes / 60
	switch {
	case hours >= 24:
		return fmt.Sprintf("%dd%dh", hours/24, hours%24)
	case hours >= 1:
		return fmt.Sprintf("%dh%dm", hours, minutes%60)
	case minutes >= 1:
		return fmt.Sprintf("%dm%ds", minutes, seconds%60)
	}
	return fmt.Sprintf("%ds", seconds)
}
