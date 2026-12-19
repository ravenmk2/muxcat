package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"

	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/schema"
)

// Inspect reads an existing document for diagnostics or export. Missing files
// are optional, but an unreadable document or dangling link must be reported.
func Inspect(name string) (Doc, error) {
	raw, err := inspectBytes(name)
	if err != nil || raw == nil {
		return nil, err
	}
	var doc Doc
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return nil, output.NewError(output.CodeConfigInvalid, "invalid "+name, "")
	}
	return doc, nil
}

func inspectBytes(name string) ([]byte, error) {
	path, err := Path(name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	raw, err := ReadFile(path)
	if err != nil {
		return nil, output.NewError(output.CodeConfigInvalid, "cannot read "+name, "check file permissions and links")
	}
	if err := schema.Validate(name, raw); err != nil {
		return nil, err
	}
	return raw, nil
}
