package mongodb

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

// renderDocs builds only the representation requested by the caller. A
// sparse result can have many more distinct columns than values per row.
func renderDocs(cmd *cobra.Command, connName string, docs []bson.D, truncated bool, start time.Time, selected ...string) error {
	result := &output.Result{}
	if cli.JSONMode(cmd) {
		jsonDocs := make([]any, 0, len(docs))
		for _, d := range docs {
			v, err := relaxedJSON(d)
			if err != nil {
				return output.NewError(output.CodeGeneral, "failed to encode a result document: "+err.Error(), "")
			}
			jsonDocs = append(jsonDocs, v)
		}
		result.JSONData = jsonDocs
	} else {
		result.Columns, result.Rows = docsTable(docs, selected...)
	}
	return cli.RenderResult(cmd, result, meta(connName, start, truncated))
}

// docsTable preserves explicit projections, then appends every other
// top-level field in first-seen order. A sparse _id goes first as usual.
func docsTable(docs []bson.D, selected ...string) (columns []string, rows [][]any) {
	columns = []string{}
	seen := map[string]bool{}
	add := func(key string) {
		if key != "_id" && !seen[key] {
			columns = append(columns, key)
		}
		seen[key] = true
	}
	for _, key := range selected {
		add(key)
	}
	explicit := len(columns)
	explicitID := seen["_id"]
	for _, d := range docs {
		for _, e := range d {
			add(e.Key)
		}
	}
	if seen["_id"] {
		columns = append([]string{"_id"}, columns...)
		explicit++
	}

	rows = make([][]any, 0, len(docs))
	for _, d := range docs {
		vals := make(map[string]any, len(d))
		for _, e := range d {
			vals[e.Key] = e.Value
		}
		row := make([]any, len(columns))
		for i, name := range columns {
			if v, ok := vals[name]; ok {
				row[i] = docCell(v)
			} else if i < explicit && (name != "_id" || explicitID) {
				row[i] = "null"
			} else {
				row[i] = ""
			}
		}
		rows = append(rows, row)
	}
	return columns, rows
}

// docCell renders a document value for a table cell: scalars via
// cellString, everything else as a compact Extended JSON string.
func docCell(v any) any {
	if s, ok := cellString(v); ok {
		return s
	}
	if s, err := compactExtJSON(v, false); err == nil {
		return s
	}
	return fmt.Sprint(v)
}

// cellString renders a directly-renderable scalar; the bool result
// reports whether the value is one.
func cellString(v any) (string, bool) {
	switch t := v.(type) {
	case nil:
		return "null", true
	case string:
		return t, true
	case bool:
		return strconv.FormatBool(t), true
	case int32:
		return strconv.FormatInt(int64(t), 10), true
	case int64:
		return strconv.FormatInt(t, 10), true
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64), true
	case bson.DateTime:
		return t.Time().UTC().Format(time.RFC3339Nano), true
	case bson.ObjectID:
		return t.Hex(), true
	default:
		return "", false
	}
}

// relaxedJSON embeds the driver-produced Extended JSON directly in the envelope.
func relaxedJSON(v any) (any, error) {
	s, err := compactExtJSON(v, true)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(s), nil
}

// compactExtJSON encodes any BSON value (documents, arrays, scalars) as a
// compact relaxed Extended JSON string. MarshalExtJSON only accepts
// top-level documents, so non-documents go through a wrapper document.
func compactExtJSON(v any, escapeHTML bool) (string, error) {
	if _, ok := v.(bson.D); ok {
		raw, err := bson.MarshalExtJSON(v, false, escapeHTML)
		return string(raw), err
	}
	raw, err := bson.MarshalExtJSON(bson.D{{Key: "v", Value: v}}, false, escapeHTML)
	if err != nil {
		return "", err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	return string(m["v"]), nil
}

// docLookup returns the value of a top-level document key.
func docLookup(d bson.D, key string) any {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

// Mongo returns nested projections inside their top-level document. Exclusions
// do not declare a column; computed expressions do.
func projectionFields(p bson.D) []string {
	var names []string
	for _, e := range p {
		switch e.Value {
		case false, int32(0), int64(0), float64(0):
			continue
		}
		name, _, _ := strings.Cut(e.Key, ".")
		names = append(names, name)
	}
	return names
}
