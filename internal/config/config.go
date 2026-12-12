// Package config resolves muxcat's config directory and reads/writes JSON
// config documents.
//
// Config directory: MUXCAT_HOME environment variable >
// os.UserHomeDir()/.config/muxcat. Each document is a JSON file:
// config.json is {version, props}; connector documents are
// {version, instances/connections/...}.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/schema"
)

// MainFile is the main config file name.
const MainFile = "config.json"

// DirEnv is the environment variable that overrides the config directory.
const DirEnv = "MUXCAT_HOME"

// Doc is a config document. Load decodes JSON numbers to float64.
type Doc map[string]any

// Version returns the document version, defaulting to 1 when absent.
func (d Doc) Version() int {
	if v, ok := d["version"].(float64); ok {
		return int(v)
	}
	return 1
}

// Dir resolves the config directory:
// MUXCAT_HOME > os.UserHomeDir()/.config/muxcat.
func Dir() (string, error) {
	if v := os.Getenv(DirEnv); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", output.NewError(output.CodeConfigInvalid,
			"cannot resolve user home directory: "+err.Error(), "set the "+DirEnv+" environment variable to choose a config directory")
	}
	return filepath.Join(home, ".config", "muxcat"), nil
}

// Path returns the full path of a document inside the config directory.
func Path(name string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// Load reads a config document. A missing file yields the zero-value
// document (version=1).
func Load(name string) (Doc, error) {
	return load(name, false, false)
}

// LoadMain preserves numeric literals when reading or editing a setting.
func LoadMain() (Doc, error) {
	return load(MainFile, false, true)
}

// LoadValidatedMain distinguishes an absent config from a malformed one
// before credentials are read or a master key is created.
func LoadValidatedMain() (Doc, error) {
	return load(MainFile, true, true)
}

func load(name string, validate, exact bool) (Doc, error) {
	path, err := Path(name)
	if err != nil {
		return nil, err
	}
	data, err := ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling config symlink is an unreadable selection, not a
		// fresh config. Falling back to an inherited key could lose access.
		if validate {
			if _, linkErr := os.Lstat(path); !errors.Is(linkErr, os.ErrNotExist) {
				return nil, output.NewError(output.CodeConfigInvalid, "cannot read config.json", "check the config file and its target")
			}
		}
		return Doc{"version": float64(1)}, nil
	}
	if err != nil {
		return nil, output.NewError(output.CodeConfigInvalid,
			fmt.Sprintf("failed to read config %s: %v", path, err), "")
	}
	var doc Doc
	if validate {
		if err := schema.Validate(name, data); err != nil {
			return nil, output.NewError(output.CodeConfigInvalid,
				"invalid config.json", "check config.json against the schema (props.key.source accepts file, keyring or env)")
		}
	}
	if exact && json.Valid(data) {
		// Configuration writes must preserve unrelated numeric settings exactly.
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		err = decoder.Decode(&doc)
	} else {
		err = json.Unmarshal(data, &doc)
	}
	if err != nil || doc == nil {
		return nil, output.NewError(output.CodeConfigInvalid,
			fmt.Sprintf("config file %s must contain a JSON object", path), "fix the file and retry")
	}
	if _, ok := doc["version"]; !ok {
		doc["version"] = float64(1)
	}
	return doc, nil
}

// WithMainLock serializes read-modify-write operations, including backend
// initialization. The separate lock stays valid across config.json renames.
func WithMainLock(update func() error) error {
	return withLock(".config.lock", update)
}

func withLock(name string, update func() error) error {
	path, err := Path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return output.NewError(output.CodeConfigInvalid, "failed to create config directory", "")
	}
	lock := flock.New(path)
	if err := lock.Lock(); err != nil {
		return output.NewError(output.CodeConfigInvalid, "failed to lock config directory", "")
	}
	defer func() { _ = lock.Unlock() }()
	return update()
}

// Save writes a config document atomically: 2-space-indented JSON, temp
// file + rename, permission 0600.
func Save(name string, doc Doc) error {
	return save(name, doc)
}

func save(name string, doc any) error {
	path, err := Path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return output.NewError(output.CodeConfigInvalid,
			"failed to create config directory: "+err.Error(), "")
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if name != MainFile && schema.SchemaName(name) != "" {
		if err := schema.Validate(name, data); err != nil {
			return err
		}
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".muxcat-*.tmp")
	if err != nil {
		return output.NewError(output.CodeConfigInvalid, "failed to create temp file: "+err.Error(), "")
	}
	tmpName := tmp.Name()
	// Permission bits are best-effort on Windows; failure does not abort.
	_ = os.Chmod(tmpName, 0o600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return output.NewError(output.CodeConfigInvalid, "failed to write config: "+err.Error(), "")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return output.NewError(output.CodeConfigInvalid, "failed to write config: "+err.Error(), "")
	}
	err = retrySharingViolation(func() error { return os.Rename(tmpName, path) })
	if err != nil {
		_ = os.Remove(tmpName)
		return output.NewError(output.CodeConfigInvalid,
			fmt.Sprintf("failed to save config %s: %v", path, err), "")
	}
	return nil
}

// NormalizePath implicitly prefixes dot paths of config.json with "props."
// (except "version", "props" itself, and paths already carrying the prefix).
func NormalizePath(name, path string) string {
	if name != MainFile {
		return path
	}
	if path == "version" || path == "props" || strings.HasPrefix(path, "props.") {
		return path
	}
	return "props." + path
}

// Get reads a document field by dot path, descending through maps segment
// by segment.
func Get(doc Doc, path string) (any, bool) {
	cur := any(map[string]any(doc))
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[seg]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// Set writes a document field by dot path, creating intermediate maps as
// needed.
func Set(doc Doc, path string, value any) {
	segs := strings.Split(path, ".")
	cur := map[string]any(doc)
	for i, seg := range segs {
		if i == len(segs)-1 {
			cur[seg] = value
			return
		}
		next, ok := cur[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[seg] = next
		}
		cur = next
	}
}

// ParseValue parses a command-line string as a JSON value
// (number/bool/null/quoted string), falling back to the raw string.
func ParseValue(s string) any {
	var v any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if json.Valid([]byte(s)) && dec.Decode(&v) == nil {
		return v
	}
	return s
}

// SetMain validates the resulting document so an invalid setting can
// still be repaired. Secret source changes belong to config key only.
func SetMain(path, value string) error {
	return WithMainLock(func() error {
		doc, err := LoadMain()
		if err != nil {
			return err
		}
		before, hadKey := Get(doc, "props.key")
		if path == "props.key" || strings.HasPrefix(path, "props.key.") {
			return protectedKeyError()
		}
		Set(doc, path, ParseValue(value))
		after, hasKey := Get(doc, "props.key")
		if hadKey != hasKey || !reflect.DeepEqual(before, after) {
			return protectedKeyError()
		}
		data, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		if err := schema.Validate(MainFile, data); err != nil {
			return err
		}
		if v, ok := Get(doc, "props.defaults.timeout"); ok {
			text, _ := v.(string)
			if d, err := time.ParseDuration(text); err != nil || d <= 0 {
				return output.NewError(output.CodeConfigInvalid, "defaults.timeout must be a positive duration", "examples: 5s, 1m")
			}
		}
		return Save(MainFile, doc)
	})
}

func protectedKeyError() error {
	return output.NewError(output.CodeConfigInvalid, "config set cannot change the master key source", "use muxcat config key init or muxcat config key unset-source")
}

// Windows may briefly deny an open during replacement, or a rename while
// another reader is closing its handle. Retry the individual operation,
// never the transaction or a command that may have external side effects.
func retrySharingViolation(op func() error) error {
	const (
		accessDenied     = syscall.Errno(5)
		sharingViolation = syscall.Errno(32)
	)
	err := op()
	if runtime.GOOS != "windows" {
		return err
	}
	for delay := time.Millisecond; delay <= 64*time.Millisecond; delay *= 2 {
		if !errors.Is(err, sharingViolation) && !errors.Is(err, accessDenied) {
			break
		}
		time.Sleep(delay)
		err = op()
	}
	return err
}

// ReadFile reads a config file even when another process is replacing it.
func ReadFile(path string) ([]byte, error) {
	var data []byte
	err := retrySharingViolation(func() error {
		var err error
		data, err = os.ReadFile(path)
		return err
	})
	return data, err
}
