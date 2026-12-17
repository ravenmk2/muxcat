package output

import (
	"encoding/csv"
	"io"
)

// TSVWriter writes tab-delimited records for buffered and streaming results.
type TSVWriter struct {
	csv *csv.Writer
	dst io.Writer
}

func NewTSVWriter(dst io.Writer) *TSVWriter {
	w := csv.NewWriter(dst)
	w.Comma = '\t'
	return &TSVWriter{w, dst}
}

func (w *TSVWriter) Write(fields []string) error {
	if len(fields) != 1 || fields[0] != "" {
		return w.csv.Write(fields)
	}
	// encoding/csv emits an empty line for a single empty field. Readers
	// skip empty lines, so quote this value to preserve the row count.
	if err := w.Flush(); err != nil {
		return err
	}
	_, err := io.WriteString(w.dst, "\"\"\n")
	return err
}

func (w *TSVWriter) Flush() error {
	w.csv.Flush()
	return w.csv.Error()
}
