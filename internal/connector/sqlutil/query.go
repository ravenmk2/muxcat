// Package sqlutil handles common database/sql input and result processing.
// Connectors retain SQL routing, read-only policy and driver error mapping.
package sqlutil

import (
	"database/sql"
	"encoding/json"
	"io"
	"math"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

// columnInfo is an element of columns in query data.
type columnInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// ResolveInput resolves the SQL text: positional argument > --file
// <path> > --file - (stdin) > implicit stdin when it is not a TTY.
func ResolveInput(cmd *cobra.Command, args []string, connector string, stdinIsTTY func() bool) (string, error) {
	file := cli.FlagString(cmd, "file")
	if len(args) == 1 && file != "" {
		return "", output.NewError(output.CodeMissingArgument,
			"SQL given both as an argument and via --file",
			"choose one: muxcat "+connector+" query \"SQL\" or muxcat "+connector+" query --file <path>")
	}
	if len(args) == 1 {
		return args[0], nil
	}
	if file != "" {
		if file == "-" {
			return readStdin(cmd)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return "", output.NewError(output.CodeMissingArgument,
				"cannot read --file "+file+": "+err.Error(), "")
		}
		return string(data), nil
	}
	if stdinIsTTY() {
		return "", output.NewError(output.CodeMissingArgument,
			"no SQL provided",
			"usage: muxcat "+connector+" query \"SQL\", muxcat "+connector+" query --file <path>, or echo \"SQL\" | muxcat "+connector+" query")
	}
	return readStdin(cmd)
}

func readStdin(cmd *cobra.Command) (string, error) {
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", output.NewError(output.CodeMissingArgument,
			"cannot read SQL from stdin: "+err.Error(), "")
	}
	return string(data), nil
}

// StreamFlag adds opt-in streaming to result-set queries only.
func StreamFlag(c *cobra.Command) {
	c.Flags().String("stream", "", "stream result rows as jsonl (one array per line) or tsv (with header), without an envelope")
}

func CheckStream(cmd *cobra.Command, returnsRows bool) error {
	if !cmd.Flags().Changed("stream") {
		return nil
	}
	format := cli.FlagString(cmd, "stream")
	if format != "jsonl" && format != "tsv" {
		return output.NewError(output.CodeConfigInvalid, "invalid --stream format", "choose jsonl or tsv")
	}
	if !returnsRows {
		return output.NewError(output.CodeUnsupportedOperation, "--stream requires a result set", "")
	}
	if cli.JSONMode(cmd) || (cmd.Flags().Changed("output") && cli.FlagString(cmd, "output") != "plain") {
		return output.NewError(output.CodeConfigInvalid, "--stream requires plain output", "omit --json and use --output plain to override a JSON default")
	}
	return nil
}

// ReadRows owns the scan destinations. Each row keeps its own values,
// while the slice of pointers is reused. JSON needs hex for binary values.
func ReadRows(cmd *cobra.Command, rs *sql.Rows, style *output.CellStyle) (*output.Result, bool, error) {
	return ReadRowsWithDecoder(cmd, rs, style, nil)
}

// ReadRowsWithDecoder allows a connector to interpret non-binary text
// returned by a driver before either buffered or streaming output.
func ReadRowsWithDecoder(cmd *cobra.Command, rs *sql.Rows, style *output.CellStyle, decode func(dbType, text string) any) (*output.Result, bool, error) {
	limit := cli.FlagLimit(cmd)
	stream := cli.FlagString(cmd, "stream")
	jsonMode := cli.JSONMode(cmd) || stream == "jsonl"
	types, err := rs.ColumnTypes()
	if err != nil {
		return nil, false, err
	}
	result := &output.Result{CellStyle: style, Columns: make([]string, len(types)), ColumnTypes: make([]string, len(types)), Rows: make([][]any, 0)}
	binary := make([]bool, len(types))
	for i, ct := range types {
		result.Columns[i] = ct.Name()
		result.ColumnTypes[i] = ct.DatabaseTypeName()
		binary[i] = style.BytesAreBinary(result.ColumnTypes[i])
	}
	var encoder *json.Encoder
	var writer *output.TSVWriter
	var cells []string
	if stream == "jsonl" {
		encoder = json.NewEncoder(cmd.OutOrStdout())
	}
	if stream == "tsv" {
		writer = output.NewTSVWriter(cmd.OutOrStdout())
		if err := writer.Write(result.Columns); err != nil {
			return nil, false, err
		}
		cells = make([]string, len(types))
	}
	dest := make([]any, len(types))
	truncated := false
	for count := 0; rs.Next(); count++ {
		if limit > 0 && count >= limit {
			truncated = true
			break
		}
		values := make([]any, len(types))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rs.Scan(dest...); err != nil {
			return nil, false, err
		}
		for i, v := range values {
			switch b := v.(type) {
			case []byte:
				if jsonMode && (binary[i] || !utf8.Valid(b)) {
					values[i] = output.BinaryHex(b)
				} else if !binary[i] && decode != nil {
					values[i] = decode(result.ColumnTypes[i], string(b))
				} else if !binary[i] {
					values[i] = string(b)
				}
			case string:
				if jsonMode && !utf8.ValidString(b) {
					values[i] = output.BinaryHex([]byte(b))
				}
			case float64:
				// JSON has no numeric representation for infinity or NaN.
				if jsonMode && (math.IsInf(b, 0) || math.IsNaN(b)) {
					values[i] = strconv.FormatFloat(b, 'g', -1, 64)
				}
			case time.Time:
				if jsonMode {
					// Match time.Time's JSON format and allow SQL's extended years.
					values[i] = b.Format(time.RFC3339Nano)
				}
			}
		}
		switch stream {
		case "jsonl":
			if err := encoder.Encode(values); err != nil {
				return nil, false, err
			}
		case "tsv":
			for i, v := range values {
				cells[i] = style.FormatColumn(result.Columns[i], v, result.ColumnTypes[i], false)
			}
			if err := writer.Write(cells); err != nil {
				return nil, false, err
			}
			if err := writer.Flush(); err != nil {
				return nil, false, err
			}
		default:
			result.Rows = append(result.Rows, values)
		}
	}
	if err := rs.Err(); err != nil {
		return nil, false, err
	}
	if writer != nil {
		if err := writer.Flush(); err != nil {
			return nil, false, err
		}
	}
	if stream != "" {
		return nil, truncated, nil
	}
	if jsonMode {
		cols := make([]columnInfo, len(types))
		for i := range cols {
			cols[i] = columnInfo{Name: result.Columns[i], Type: result.ColumnTypes[i]}
		}
		result.JSONData = map[string]any{"columns": cols, "rows": result.Rows, "row_count": len(result.Rows), "rows_affected": 0}
	}
	return result, truncated, nil
}

func ExecResult(affected int64) *output.Result {
	return &output.Result{
		Message:  "OK, rows affected: " + strconv.FormatInt(affected, 10),
		JSONData: map[string]any{"columns": []columnInfo{}, "rows": [][]any{}, "row_count": 0, "rows_affected": affected},
	}
}
