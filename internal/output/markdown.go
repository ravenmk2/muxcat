package output

import (
	"fmt"
	"io"
	"regexp"
	"strings"
)

type markdownRenderer struct{}

// Escape inline formatting and HTML without changing the displayed text.
var markdownEscaper = strings.NewReplacer(
	"\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "~", "\\~",
	"[", "\\[", "]", "\\]", "&", "&amp;", "<", "&lt;", ">", "&gt;",
	"\r\n", "<br>", "\r", "<br>", "\n", "<br>",
)

// Keep identifiers such as request_path and _timestamp copyable from the
// source. Internal underscores in a word do not start Markdown emphasis.
var markdownIdentifier = regexp.MustCompile(`^_?[a-zA-Z0-9]+(_[a-zA-Z0-9]+)*$`)

func markdownInline(s string) string {
	if strings.Contains(s, "_") && markdownIdentifier.MatchString(s) {
		return s
	}
	return markdownEscaper.Replace(s)
}

func (markdownRenderer) Render(w io.Writer, r *Result) error {
	columns, rows := r.Columns, r.Rows
	if columns == nil {
		m, ok := r.Value.(map[string]any)
		if !ok || r.Message != "" || (r.Bare && len(m) == 1) {
			return renderFallback(w, r, false)
		}
		columns = sortedKeys(m)
		row := make([]any, len(columns))
		for j, k := range columns {
			row[j] = m[k]
		}
		rows = [][]any{row}
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "*No rows.*")
		return err
	}
	for i, row := range rows {
		var b strings.Builder
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "### Row %d\n\n", i+1)
		for j, name := range columns {
			fmt.Fprintf(&b, "- **%s**:", markdownInline(name))
			var v any
			if j < len(row) {
				v = row[j]
			}
			cell := r.formatCell(v, j, false)
			if strings.ContainsAny(cell, "\r\n") {
				// Indent a code block within the list item. Even embedded
				// Markdown fences remain literal inside the block.
				cell = strings.ReplaceAll(strings.ReplaceAll(cell, "\r\n", "\n"), "\r", "\n")
				b.WriteString("\n\n      ")
				b.WriteString(strings.ReplaceAll(cell, "\n", "\n      "))
				b.WriteByte('\n')
			} else if cell != "" {
				b.WriteByte(' ')
				b.WriteString(markdownInline(cell))
			}
			b.WriteByte('\n')
		}
		if _, err := io.WriteString(w, b.String()); err != nil {
			return err
		}
	}
	return nil
}
