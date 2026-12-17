package sqlite

import (
	"github.com/charmbracelet/lipgloss"

	"github.com/ravenmk2/muxcat/internal/output"
)

// Both SQLite drivers return TEXT as string and BLOB as []byte, including
// expressions and columns whose storage class varies from row to row.
var cellStyle = &output.CellStyle{
	NullText:       "NULL",
	BinaryHex:      true,
	AllBytesBinary: true,
	DateLayout:     "2006-01-02",
	TimeLayout:     "2006-01-02 15:04:05.999999999Z07:00",
	Palette: &output.CellPalette{
		Null:     lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true),
		Number:   lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		String:   lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		Temporal: lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
		Binary:   lipgloss.NewStyle().Foreground(lipgloss.Color("5")),
	},
}
