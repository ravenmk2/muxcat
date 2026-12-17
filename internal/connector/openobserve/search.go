package openobserve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector/httpclient"
	"github.com/ravenmk2/muxcat/internal/output"
)

type searchResult struct {
	Hits    []json.RawMessage `json:"hits"`
	Partial bool              `json:"is_partial"`
	raw     json.RawMessage
}

func (r *searchResult) render(cmd *cobra.Command, name string, start time.Time, sql string) error {
	result := &output.Result{JSONData: r.raw}
	if !cli.JSONMode(cmd) {
		var err error
		result.Columns, result.Rows, err = hitsToTable(r.Hits, projection(sql))
		if err != nil {
			return err
		}
		result.CellStyle = &output.CellStyle{NullText: "NULL"}
	}
	return renderRows(cmd, name, start, result, r.Partial)
}

// When JSON returns the full API response, the text row limit must not mark
// that response as truncated. Only the server can indicate partial results.
func renderRows(cmd *cobra.Command, name string, start time.Time, result *output.Result, partial bool) error {
	if !cli.JSONMode(cmd) {
		if partial {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Warning: OpenObserve returned partial results")
		}
		result.Rows, _ = output.ApplyLimit(result.Rows, cli.FlagLimit(cmd))
	}
	return cli.RenderResult(cmd, result, meta(name, start, partial))
}

func (c *client) search(cmd *cobra.Command, path string, body []byte, from, to time.Time) (*searchResult, error) {
	var result searchResult
	_, err := httpclient.Read(cmd.Context(), c.read, c.hc.Timeout, windowDetails(from, to), func(ctx context.Context) (*response, error) {
		r, err := c.doOnce(ctx, http.MethodPost, path, body)
		if err != nil {
			return r, err
		}
		result.raw = r.body
		if err := json.Unmarshal(r.body, &result); err != nil {
			return r, output.NewError(output.CodeQueryError, "invalid JSON search response: "+err.Error(), "")
		}
		return r, nil
	}, responseIDs)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func windowDetails(from, to time.Time) string {
	format := func(t time.Time) string { return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) }
	return " start_time=" + format(from) + " end_time=" + format(to)
}

func responseIDs(r *response) string {
	var ids struct {
		Trace   string `json:"trace_id"`
		Request string `json:"request_id"`
	}
	_ = json.Unmarshal(r.body, &ids)
	return httpclient.IDs(r.headers, ids.Trace, ids.Request)
}
