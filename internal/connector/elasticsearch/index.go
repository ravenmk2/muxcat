package elasticsearch

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// catJSON fetches a _cat JSON endpoint and decodes the array of row
// objects. _cat numeric fields commonly arrive as strings.
func (c *client) catJSON(ctx context.Context, path string) ([]map[string]any, error) {
	resp, err := c.do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := jsonutil.Unmarshal(resp.body, &rows); err != nil {
		return nil, output.NewError(output.CodeQueryError,
			"response is not valid JSON: "+err.Error(), "")
	}
	return rows, nil
}

// Preserve nulls and placeholders. Using json.Number avoids rounding large
// counts and fractional loads through a float64 intermediate.
func catNum(value any) any {
	if s, ok := value.(string); ok {
		var parsed any
		if jsonutil.Unmarshal([]byte(s), &parsed) == nil {
			if n, ok := parsed.(json.Number); ok {
				return n
			}
		}
	}
	return value
}

func newIndexCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "index",
		Short: "Inspect Elasticsearch indices",
		Long: `Inspect indices: list them with health/doc-count/size from the
_cat API, or show one index's settings, mappings and aliases.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(newIndexLsCmd(), newIndexShowCmd())
	return c
}

func newIndexLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List all indices",
		Long:  "List indices with document counts and sizes. Missing counts are null in JSON.",
		Args:  cobra.NoArgs,
		Example: `  muxcat es index ls
  muxcat es index ls --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			name, _, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			rows, err := cl.catJSON(cmd.Context(),
				"/_cat/indices?format=json&h=health,status,index,docs.count,store.size,pri,rep&s=index")
			if err != nil {
				return err
			}
			out := make([][]any, 0, len(rows))
			for _, r := range rows {
				out = append(out, []any{
					r["index"], r["health"], r["status"], catNum(r["docs.count"]),
					r["store.size"], catNum(r["pri"]), catNum(r["rep"]),
				})
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"name", "health", "status", "docs", "size", "pri", "rep"},
				Rows:    out,
			}, meta(name, start, false))
		},
	}
}

func newIndexShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show settings, mappings and aliases for each matching index",
		Args:  cli.ExactArgs(1, "<name>", "name"),
		Example: `  muxcat es index show app-logs
  muxcat es index show app-logs --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			index := args[0]
			name, _, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET", "/"+url.PathEscape(index), nil)
			if err != nil {
				return err
			}
			var body map[string]any
			if err := jsonutil.Unmarshal(resp.body, &body); err != nil {
				return output.NewError(output.CodeQueryError,
					"response is not valid JSON: "+err.Error(), "")
			}
			result := &output.Result{JSONData: body}
			if len(body) == 1 {
				for key, doc := range body {
					result.Value = indexSummary(key, doc)
				}
			} else {
				result.Columns = []string{"index", "shards", "replicas", "field_count", "fields", "aliases"}
				for _, key := range slices.Sorted(maps.Keys(body)) {
					summary := indexSummary(key, body[key])
					var row []any
					for _, column := range result.Columns {
						row = append(row, cellValue(summary[column]))
					}
					result.Rows = append(result.Rows, row)
				}
			}
			return cli.RenderResult(cmd, result, meta(name, start, false))
		},
	}
}

func sortedNames(m map[string]any) []string {
	names := slices.AppendSeq([]string{}, maps.Keys(m))
	slices.Sort(names)
	return names
}

// indexSummary extracts the stable parts of GET /<index>: shard/replica
// settings, top-level mapping fields and alias names.
func indexSummary(index string, raw any) map[string]any {
	value := map[string]any{"index": index}
	doc, _ := raw.(map[string]any)
	if settings, _ := doc["settings"].(map[string]any); settings != nil {
		if idx, _ := settings["index"].(map[string]any); idx != nil {
			value["shards"] = catNum(idx["number_of_shards"])
			value["replicas"] = catNum(idx["number_of_replicas"])
		}
	}
	if mappings, _ := doc["mappings"].(map[string]any); mappings != nil {
		if props, _ := mappings["properties"].(map[string]any); props != nil {
			value["field_count"] = len(props)
			value["fields"] = sortedNames(props)
		}
	}
	if aliases, _ := doc["aliases"].(map[string]any); aliases != nil {
		value["aliases"] = sortedNames(aliases)
	}
	return value
}
