package openobserve

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/ravenmk2/muxcat/internal/jsonutil"
)

func hitsToTable(hits []json.RawMessage, projection []projectedColumn) ([]string, [][]any) {
	var keys []string
	seen := make(map[string]bool)
	records := make([]map[string]any, 0, len(hits))
	for _, hit := range hits {
		dec := json.NewDecoder(bytes.NewReader(hit))
		dec.UseNumber()
		if token, _ := dec.Token(); token != json.Delim('{') {
			continue
		}
		record := make(map[string]any)
		for dec.More() {
			// Each hit is already validated JSON from the search envelope.
			token, _ := dec.Token()
			key := token.(string)
			var value any
			if err := dec.Decode(&value); err != nil {
				break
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
	rows := make([][]any, 0, len(records))
	for _, record := range records {
		row := make([]any, len(cols))
		for j, key := range cols {
			row[j] = hitCell(record[key], timestamps[key])
		}
		rows = append(rows, row)
	}
	return cols, rows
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
