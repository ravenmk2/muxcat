package elasticsearch

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newSearchCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "search <index>",
		Short: "Search an index (Lucene query_string or a full DSL body)",
		Long: `Search an index with a Lucene query_string (-q) or a full
request body (--file). The two are mutually exclusive; --file owns the
whole DSL body, so --size/--from/--sort cannot be combined with it.
The table includes _id, _score, requested _source and fields columns,
and all returned source and hit fields. Missing explicit columns show
NULL. Multi-index results include _index. --json carries the complete
response. Timeouts, failed shards and early termination mark partial
results with meta.truncated and produce a warning in text modes.`,
		Args: cli.ExactArgs(1, "<index>", "index"),
		Example: `  muxcat es search app-logs --query "level:error" --size 20
  muxcat es search app-logs -q "status:[500 TO 599]" --sort "@timestamp:desc"
  muxcat es search app-logs --file query.json
  cat dsl.json | muxcat es search app-logs --file -`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			index := args[0]
			query := cli.FlagString(cmd, "query")
			file := cli.FlagString(cmd, "file")
			if query != "" && file != "" {
				return output.NewError(output.CodeConfigInvalid,
					"--query and --file are mutually exclusive",
					"use -q for a Lucene query_string, or --file for a full DSL body")
			}
			size, _ := cmd.Flags().GetInt("size")
			from, _ := cmd.Flags().GetInt("from")
			if size < 0 || from < 0 {
				return output.NewError(output.CodeConfigInvalid,
					"--size and --from must be >= 0", "")
			}
			sorts, _ := cmd.Flags().GetStringArray("sort")
			if file != "" && (cmd.Flags().Changed("size") || cmd.Flags().Changed("from") || len(sorts) > 0) {
				return output.NewError(output.CodeConfigInvalid,
					"--size/--from/--sort cannot be combined with --file",
					"with --file the DSL body owns its own pagination and sorting")
			}

			name, _, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}

			var body []byte
			if file != "" {
				if body, err = resolveBody(cmd); err != nil {
					return err
				}
			} else if body, err = searchBody(query, size, from, sorts); err != nil {
				return err
			}

			resp, err := cl.do(cmd.Context(), "POST", "/"+url.PathEscape(index)+"/_search", body)
			if err != nil {
				return err
			}

			sr, err := parseSearchResponse(resp.body)
			if err != nil {
				return err
			}
			result := &output.Result{JSONData: sr.raw}
			if !cli.JSONMode(cmd) {
				result.Columns, result.Rows = searchTable(sr.hits, requestedColumns(body)...)
				if sr.partial {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Warning: partial search results (timeout, failed shards or early termination). See --json for details.")
				}
			}
			truncated := sr.partial || int64(len(sr.hits)) < sr.total || sr.relation == "gte"
			return cli.RenderResult(cmd, result, meta(name, start, truncated))
		},
	}
	c.Flags().StringP("query", "q", "", "Lucene query_string (e.g. level:error)")
	c.Flags().String("file", "", "read a full DSL request body from a file (- reads stdin)")
	c.Flags().Int("size", 10, "number of hits to return")
	c.Flags().Int("from", 0, "offset of the first hit")
	c.Flags().StringArray("sort", nil, "sort clause field:asc|desc (repeatable)")
	return c
}

// searchBody builds the request body for --query / default mode. All user
// input travels through encoding/json; nothing is string-concatenated.
func searchBody(query string, size, from int, sorts []string) ([]byte, error) {
	var q any
	if query == "" {
		q = map[string]any{"match_all": map[string]any{}}
	} else {
		q = map[string]any{"query_string": map[string]any{"query": query}}
	}
	body := map[string]any{"query": q, "size": size, "from": from}
	if len(sorts) > 0 {
		clauses := make([]map[string]any, 0, len(sorts))
		for _, s := range sorts {
			field, order, _ := strings.Cut(s, ":")
			if field == "" {
				return nil, output.NewError(output.CodeConfigInvalid,
					"invalid --sort value: "+s, "expected field:asc|desc")
			}
			if order == "" {
				order = "asc"
			}
			if order != "asc" && order != "desc" {
				return nil, output.NewError(output.CodeConfigInvalid,
					"invalid --sort order in: "+s, "valid orders: asc|desc")
			}
			clauses = append(clauses, map[string]any{field: map[string]any{"order": order}})
		}
		body["sort"] = clauses
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, output.NewError(output.CodeGeneral, "failed to build the search body: "+err.Error(), "")
	}
	return raw, nil
}

// searchHit is one entry of hits.hits.
type searchHit struct {
	index  string
	id     string
	score  any
	source map[string]any
	fields map[string]any
}

// searchResult is the parsed _search response.
type searchResult struct {
	raw      json.RawMessage
	partial  bool
	total    int64
	relation string
	hits     []searchHit
}

// parseSearchResponse decodes a _search body, tolerating both hits.total
// shapes: a bare number (7.x with rest_total_hits_as_int) and the object
// {"value":N,"relation":"eq|gte"} (8/9 default).
func parseSearchResponse(raw []byte) (*searchResult, error) {
	var decoded struct {
		TimedOut        bool `json:"timed_out"`
		TerminatedEarly bool `json:"terminated_early"`
		Shards          struct {
			Failed int `json:"failed"`
		} `json:"_shards"`
		Hits struct {
			Total json.RawMessage `json:"total"`
			Hits  []struct {
				Index  string         `json:"_index"`
				ID     string         `json:"_id"`
				Score  any            `json:"_score"`
				Source map[string]any `json:"_source"`
				Fields map[string]any `json:"fields"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := jsonutil.Unmarshal(raw, &decoded); err != nil {
		return nil, output.NewError(output.CodeQueryError,
			"response is not valid JSON: "+err.Error(), "")
	}
	if decoded.Hits.Hits == nil {
		return nil, output.NewError(output.CodeQueryError, "search response is missing hits.hits", "check the Elasticsearch endpoint")
	}
	total, relation := parseHitsTotal(decoded.Hits.Total)

	sr := &searchResult{
		raw:      json.RawMessage(raw),
		partial:  decoded.TimedOut || decoded.TerminatedEarly || decoded.Shards.Failed > 0,
		total:    total,
		relation: relation,
	}
	for _, h := range decoded.Hits.Hits {
		sr.hits = append(sr.hits, searchHit{index: h.Index, id: h.ID, score: h.Score, source: h.Source, fields: h.Fields})
	}
	return sr, nil
}

// parseHitsTotal accepts both hits.total shapes; relation defaults to "eq".
func parseHitsTotal(raw json.RawMessage) (int64, string) {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, "eq"
	}
	var obj struct {
		Value    int64  `json:"value"`
		Relation string `json:"relation"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		if obj.Relation == "" {
			obj.Relation = "eq"
		}
		return obj.Value, obj.Relation
	}
	return 0, "eq"
}

// searchColumn identifies the namespace as well as the field name. A
// formatted fields value and its original _source value may differ.
type searchColumn struct {
	name  string
	field bool
}

func requestedColumns(body []byte) []searchColumn {
	var dsl struct {
		Source    any   `json:"_source"`
		Fields    []any `json:"fields"`
		DocValues []any `json:"docvalue_fields"`
		Stored    any   `json:"stored_fields"`
	}
	if jsonutil.Unmarshal(body, &dsl) != nil {
		return nil
	}
	var cols []searchColumn
	var excludes []string
	add := func(v any, field bool) {
		name, ok := v.(string)
		if !field {
			for _, pattern := range excludes {
				if matches, _ := path.Match(pattern, name); matches || strings.HasPrefix(name, pattern+".") {
					return
				}
			}
		}
		if ok && name != "" && !strings.ContainsAny(name, "*?") {
			cols = append(cols, searchColumn{name, field})
		}
	}
	source := dsl.Source
	if filter, ok := source.(map[string]any); ok {
		switch x := filter["excludes"].(type) {
		case string:
			excludes = []string{x}
		case []any:
			for _, v := range x {
				if pattern, ok := v.(string); ok {
					excludes = append(excludes, pattern)
				}
			}
		}
		source = filter["includes"]
	}
	if list, ok := source.([]any); ok {
		for _, v := range list {
			add(v, false)
		}
	} else {
		add(source, false)
	}
	for _, v := range slices.Concat(dsl.Fields, dsl.DocValues) {
		if obj, ok := v.(map[string]any); ok {
			v = obj["field"]
		}
		add(v, true)
	}
	if stored, ok := dsl.Stored.([]any); ok {
		for _, name := range stored {
			add(name, true)
		}
	} else if dsl.Stored != "_none_" {
		add(dsl.Stored, true)
	}
	return cols
}

func searchTable(hits []searchHit, selected ...searchColumn) ([]string, [][]any) {
	var cols []searchColumn
	seen := map[searchColumn]bool{}
	add := func(c searchColumn) {
		if !seen[c] {
			cols = append(cols, c)
			seen[c] = true
		}
	}
	for _, c := range selected {
		add(c)
	}
	explicit := len(cols)
	sourceKeys, fieldKeys := map[string]bool{}, map[string]bool{}
	multiIndex := false
	for _, h := range hits {
		if h.index != hits[0].index {
			multiIndex = true
		}
		for k := range h.source {
			sourceKeys[k] = true
		}
		for k := range h.fields {
			fieldKeys[k] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(fieldKeys)) {
		add(searchColumn{k, true})
	}
	for _, k := range slices.Sorted(maps.Keys(sourceKeys)) {
		add(searchColumn{k, false})
	}
	headers := []string{"_id", "_score"}
	used := map[string]bool{"_id": true, "_score": true}
	if multiIndex {
		headers = append(headers, "_index")
		used["_index"] = true
	}
	for _, c := range cols {
		label := c.name
		prefix := "_source."
		if c.field {
			prefix = "fields."
			if sourceKeys[label] || seen[searchColumn{label, false}] {
				label = prefix + label
			}
		}
		for used[label] {
			label = prefix + label
		}
		used[label] = true
		headers = append(headers, label)
	}
	rows := make([][]any, 0, len(hits))
	for _, h := range hits {
		row := []any{h.id, cellValue(h.score)}
		if multiIndex {
			row = append(row, h.index)
		}
		for i, c := range cols {
			var v any
			if c.field {
				v = h.fields[c.name]
			} else {
				v = sourceValue(h.source, c.name)
			}
			if v == nil && i < explicit {
				row = append(row, "NULL")
			} else {
				row = append(row, cellValue(v))
			}
		}
		rows = append(rows, row)
	}
	return headers, rows
}

func sourceValue(value any, name string) any {
	switch v := value.(type) {
	case map[string]any:
		if exact, ok := v[name]; ok {
			return exact
		}
		if key, rest, ok := strings.Cut(name, "."); ok {
			return sourceValue(v[key], rest)
		}
	case []any:
		// Preserve object positions across projections of sibling fields.
		values := make([]any, len(v))
		for i, entry := range v {
			values[i] = sourceValue(entry, name)
		}
		return values
	}
	return nil
}

// cellValue renders a _source value for a table cell: scalars as-is,
// composites as compact JSON, missing/nil as "".
func cellValue(v any) any {
	switch t := v.(type) {
	case nil:
		return ""
	case string, bool, float64, json.Number:
		return t
	default:
		if raw, err := json.Marshal(t); err == nil {
			return string(raw)
		}
		return fmt.Sprint(t)
	}
}
