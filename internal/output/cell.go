package output

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/ravenmk2/muxcat/internal/jsonutil"
)

// CellStyle controls how tabular cells are formatted in text modes. It is
// a per-connector opt-in: a nil *CellStyle on Result means the legacy
// default formatting.
type CellStyle struct {
	NullText       string // rendering for SQL NULL, e.g. "NULL"; legacy default is ""
	BinaryHex      bool   // binary-typed []byte -> 0x uppercase hex; legacy default false (raw string conversion)
	AllBytesBinary bool   // driver returns []byte exclusively for BLOB values, even without a declared column type
	DateLayout     string // Go layout for time.Time on DATE columns, e.g. "2006-01-02"
	TimeLayout     string // Go layout for other time.Time, e.g. "2006-01-02 15:04:05.999999"
	// TimeTZLayout optionally overrides TimeLayout for timezone-aware
	// temporal types (DatabaseTypeName containing "TZ", e.g. TIMESTAMPTZ);
	// empty falls back to TimeLayout.
	TimeTZLayout string
	Palette      *CellPalette // per-category lipgloss styles; nil = no cell coloring
	// ColumnStyle optionally customizes the cells of a named column
	// (value-based coloring for semantic columns, e.g. a status flag).
	// It returns the rendered cell and true to take over, or ("", false)
	// to fall through to the category-based formatting.
	ColumnStyle func(column string, v any, color bool) (string, bool)
}

// CellPalette holds the per-category styles applied when color is on.
type CellPalette struct {
	Null, Number, String, Temporal, Binary lipgloss.Style
}

// FormatCell renders a result cell for text output. dbType is the column's
// DatabaseTypeName() ("" = untyped); color enables the palette. A nil
// receiver yields the legacy default: nil -> "", []byte -> string,
// everything else fmt.Sprint, never colored.
func (s *CellStyle) FormatCell(v any, dbType string, color bool) string {
	if s == nil {
		return legacyCell(v)
	}
	// A zero-value Style renders its input unchanged, so a nil palette (or
	// color off) naturally degrades to plain text.
	pal := CellPalette{}
	if color && s.Palette != nil {
		forceColorProfile()
		pal = *s.Palette
	}
	switch val := v.(type) {
	case nil:
		return pal.Null.Render(s.NullText)
	case time.Time:
		layout := s.TimeLayout
		if strings.EqualFold(dbType, "DATE") && s.DateLayout != "" {
			layout = s.DateLayout
		} else if s.TimeTZLayout != "" && strings.Contains(strings.ToUpper(dbType), "TZ") {
			layout = s.TimeTZLayout
		}
		if layout == "" {
			return fmt.Sprint(val)
		}
		return pal.Temporal.Render(val.Format(layout))
	case []byte:
		if s.BinaryHex && s.BytesAreBinary(dbType) {
			return pal.Binary.Render(BinaryHex(val))
		}
		if !color || s.Palette == nil {
			return string(val)
		}
		return pal.String.Render(string(val))
	case string:
		if !color || s.Palette == nil {
			return val
		}
		return pal.String.Render(val)
	case json.Number:
		return pal.Number.Render(legacyCell(val))
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return pal.Number.Render(fmt.Sprint(val))
	default:
		return fmt.Sprint(val)
	}
}

// FormatColumn renders a cell of the named column: the ColumnStyle hook
// gets first refusal, then the value-category formatting of FormatCell.
// A nil receiver yields the legacy default.
func (s *CellStyle) FormatColumn(column string, v any, dbType string, color bool) string {
	if s == nil {
		return legacyCell(v)
	}
	if color && s.ColumnStyle != nil {
		forceColorProfile()
		if out, ok := s.ColumnStyle(column, v, color); ok {
			return out
		}
	}
	return s.FormatCell(v, dbType, color)
}

// legacyCell is the default cell formatting without an attached CellStyle.
func legacyCell(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	if n, ok := v.(json.Number); ok {
		if i, exact := jsonutil.Integer(n); exact {
			return strconv.FormatInt(i, 10)
		}
		return n.String()
	}
	return fmt.Sprint(v)
}

// forceProfileOnce guards forceColorProfile.
var forceProfileOnce sync.Once

// forceColorProfile forces lipgloss's default renderer to TrueColor so the
// already-made color decision cannot be vetoed by stdout-based detection
// (same pattern as cli.renderError). Palette styles consult the renderer's
// profile at Render time, so this also covers styles built earlier.
func forceColorProfile() {
	forceProfileOnce.Do(func() {
		lipgloss.DefaultRenderer().SetColorProfile(termenv.TrueColor)
	})
}

// binaryTypes are the DatabaseTypeName() tokens whose []byte values render
// as 0x hex (the official mysql cli's --binary-as-hex semantics; BYTEA is
// the PostgreSQL counterpart).
var binaryTypes = map[string]bool{
	"BINARY": true, "VARBINARY": true,
	"TINYBLOB": true, "BLOB": true, "MEDIUMBLOB": true, "LONGBLOB": true,
	"GEOMETRY": true, "BIT": true,
	"BYTEA": true,
}

// BytesAreBinary is shared by row scanning and text rendering. Some SQL
// drivers also use []byte for text, so only opt in for drivers that don't.
func (s *CellStyle) BytesAreBinary(dbType string) bool {
	return (s != nil && s.AllBytesBinary) || IsBinaryType(dbType)
}

// IsBinaryType reports whether a database type name is a binary type.
// Multi-token names (e.g. "UNSIGNED BIGINT") are checked token by token.
func IsBinaryType(dbType string) bool {
	for _, tok := range strings.Fields(strings.ToUpper(dbType)) {
		if binaryTypes[tok] {
			return true
		}
	}
	return false
}

// BinaryHex renders binary bytes as an uppercase 0x hex literal, matching
// the official mysql cli's --binary-as-hex output.
func BinaryHex(b []byte) string {
	return "0x" + strings.ToUpper(hex.EncodeToString(b))
}

// BinaryCellsToHex returns a copy of rows with every []byte cell converted
// to its 0x hex string, for JSON output (raw []byte would base64-encode,
// and lossy string conversion corrupts non-UTF-8 data into �). It is an
// opt-in helper: connectors call it explicitly for their JSON rows.
func BinaryCellsToHex(rows [][]any) [][]any {
	out := make([][]any, len(rows))
	for i, row := range rows {
		cells := make([]any, len(row))
		for j, v := range row {
			if b, ok := v.([]byte); ok {
				cells[j] = BinaryHex(b)
			} else {
				cells[j] = v
			}
		}
		out[i] = cells
	}
	return out
}
