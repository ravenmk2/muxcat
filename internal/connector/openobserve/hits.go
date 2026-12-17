package openobserve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

func hitsToTable(hits []json.RawMessage, projection []projectedColumn) ([]string, [][]any, error) {
	var keys []string
	seen := make(map[string]bool)
	records := make([]map[string]any, 0, len(hits))
	for i, hit := range hits {
		dec := json.NewDecoder(bytes.NewReader(hit))
		dec.UseNumber()
		if token, _ := dec.Token(); token != json.Delim('{') {
			return nil, nil, output.NewError(output.CodeQueryError,
				fmt.Sprintf("hit %d is not a JSON object", i+1), "use --json for the original response")
		}
		record := make(map[string]any)
		for dec.More() {
			// Each hit is already validated JSON from the search envelope.
			token, _ := dec.Token()
			key := token.(string)
			if _, duplicate := record[key]; duplicate {
				return nil, nil, output.NewError(output.CodeQueryError,
					fmt.Sprintf("hit %d contains duplicate column names", i+1), "use distinct SQL aliases or --json")
			}
			var value any
			if err := dec.Decode(&value); err != nil {
				return nil, nil, output.NewError(output.CodeQueryError, "cannot decode search hit", "")
			}
			record[key] = value
			if !seen[key] {
				keys = append(keys, key)
				seen[key] = true
			}
		}
		records = append(records, record)
	}
	cols, timestamps := tableColumns(keys, projection)
	if len(records) > 0 && len(cols) == 0 {
		return nil, nil, output.NewError(output.CodeQueryError, "search hits have no displayable columns", "use --json for the original response")
	}
	rows := make([][]any, 0, len(records))
	for _, record := range records {
		row := make([]any, len(cols))
		for j, key := range cols {
			row[j] = hitCell(record[key], timestamps[key])
		}
		rows = append(rows, row)
	}
	return cols, rows, nil
}

func hitCell(value any, timestamp bool) any {
	switch v := value.(type) {
	case json.Number:
		if n, ok := jsonutil.Integer(v); ok {
			if timestamp {
				return time.UnixMicro(n).Local().Format("2006-01-02 15:04:05.000000 -07:00")
			}
			return n
		}
	case map[string]any, []any:
		b, _ := json.Marshal(v)
		return string(b)
	}
	return value
}
