package openobserve

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/connector/httpclient"
	"github.com/ravenmk2/muxcat/internal/output"
)

type searchResult struct {
	Hits []json.RawMessage `json:"hits"`
	raw  json.RawMessage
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
