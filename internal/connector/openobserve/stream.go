package openobserve

import (
	"fmt"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// openForCmd resolves the connection for a data command and builds an
// authenticated client with the effective timeout.
func openForCmd(cmd *cobra.Command) (string, Connection, *client, time.Duration, error) {
	cfg, err := loadConfig()
	if err != nil {
		return "", Connection{}, nil, 0, err
	}
	name, conn, err := resolve(cfg, cli.FlagString(cmd, "conn"))
	if err != nil {
		return "", Connection{}, nil, 0, err
	}
	timeout, err := queryTimeout(conn, cli.FlagTimeout(cmd))
	if err != nil {
		return "", Connection{}, nil, 0, err
	}
	cl, err := newClient(cfg, conn, timeout)
	if err != nil {
		return "", Connection{}, nil, 0, err
	}
	cl.read.Connection, cl.read.Stderr = name, cmd.ErrOrStderr()
	return name, conn, cl, timeout, nil
}

// decodeBody parses a response body as JSON into a generic value.
func decodeBody(raw []byte) (any, error) {
	var v any
	if err := jsonutil.Unmarshal(raw, &v); err != nil {
		return nil, output.NewError(output.CodeQueryError,
			"response is not valid JSON: "+err.Error(), "")
	}
	return v, nil
}

// validStreamType checks the --type enum of the streams APIs.
func validStreamType(t string) bool {
	switch t {
	case "logs", "metrics", "traces":
		return true
	}
	return false
}

func newStreamCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "stream",
		Short: "Inspect OpenObserve streams",
		Long: `Inspect the streams of the connection's organization: list
streams of a type (logs by default), or show one stream's schema
fields.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(newStreamLsCmd(), newStreamSchemaCmd())
	return c
}

func newStreamLsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ls",
		Short: "List streams (GET /api/{org}/streams)",
		Long:  "List stream statistics. --limit caps text rows. --json keeps the entire server response.",
		Args:  cobra.NoArgs,
		Example: `  muxcat openobserve stream ls
  muxcat openobserve stream ls --type traces
  muxcat openobserve stream ls --fetch-schema --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			streamType := cli.FlagString(cmd, "type")
			if !validStreamType(streamType) {
				return output.NewError(output.CodeConfigInvalid,
					"invalid --type value: "+streamType, "valid values: logs|metrics|traces")
			}
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			path := fmt.Sprintf("/api/%s/streams?type=%s&fetchSchema=%t",
				url.PathEscape(conn.org()), streamType, cli.FlagBool(cmd, "fetch-schema"))
			ctx := cmd.Context()
			resp, err := cl.do(ctx, "GET", path, nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}

			cols := []string{"name", "stream_type", "storage_type", "doc_num", "storage_size", "compressed_size"}
			var rows [][]any
			if m, ok := raw.(map[string]any); ok {
				if list, ok := m["list"].([]any); ok {
					for _, item := range list {
						s, ok := item.(map[string]any)
						if !ok {
							continue
						}
						stats, _ := s["stats"].(map[string]any)
						rows = append(rows, []any{
							s["name"], s["stream_type"], s["storage_type"],
							stats["doc_num"], stats["storage_size"], stats["compressed_size"],
						})
					}
				}
			}
			return renderRows(cmd, name, start, &output.Result{
				Columns:  cols,
				Rows:     rows,
				JSONData: raw,
			}, false)
		},
	}
	c.Flags().String("type", "logs", "stream type: logs|metrics|traces")
	c.Flags().Bool("fetch-schema", false, "include each stream's schema in the response")
	return c
}

func newFieldsCmd() *cobra.Command {
	c := newStreamSchemaCmd()
	c.Use = "fields <stream>"
	c.Short = "List field names and types (shortcut for stream schema)"
	c.Args = cli.ExactArgs(1, "<stream>", "stream")
	c.Example = `  muxcat o2 fields app_logs
  muxcat o2 fields app_logs --json
  muxcat o2 fields app_traces --type traces`
	return c
}

func newStreamSchemaCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "schema <name>",
		Short: "Show a stream's schema (GET /api/{org}/streams/{name}/schema)",
		Long:  "Show field names and types. --limit caps text rows. --json keeps the entire server response.",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat openobserve stream schema app_logs
  muxcat openobserve stream schema app_logs --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			streamType := cli.FlagString(cmd, "type")
			if !validStreamType(streamType) {
				return output.NewError(output.CodeConfigInvalid,
					"invalid --type value: "+streamType, "valid values: logs|metrics|traces")
			}
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			path := fmt.Sprintf("/api/%s/streams/%s/schema?type=%s",
				url.PathEscape(conn.org()), url.PathEscape(args[0]), streamType)
			resp, err := cl.do(cmd.Context(), "GET", path, nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}

			cols := []string{"name", "type"}
			var rows [][]any
			if m, ok := raw.(map[string]any); ok {
				if fields, ok := m["schema"].([]any); ok {
					for _, f := range fields {
						field, ok := f.(map[string]any)
						if !ok {
							continue
						}
						rows = append(rows, []any{field["name"], field["type"]})
					}
				}
			}
			return renderRows(cmd, name, start, &output.Result{
				Columns:  cols,
				Rows:     rows,
				JSONData: raw,
			}, false)
		},
	}
	c.Flags().String("type", "logs", "stream type: logs|metrics|traces")
	return c
}
