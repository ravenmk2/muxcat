package sqlite

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// FileName is the sqlite connector's config file name.
const FileName = "sqlite.json"

// Instance is a sqlite endpoint: a database file path.
type Instance struct {
	Path string `json:"path"`
	// EnsureDb allows creating the database file on first use when it does
	// not exist; without it, opening a missing file is an error.
	EnsureDb bool `json:"ensureDb,omitempty"`
}

// Connection is a session config pointing at an instance. sqlite has no
// password field.
type Connection struct {
	Instance string `json:"instance"`
	Readonly bool   `json:"readonly,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
}

// Config is the sqlite.json model.
type Config config.Connector[Instance, Connection]

var store = config.Store[Instance, Connection]{
	File:                   FileName,
	InstanceOf:             func(c Connection) string { return c.Instance },
	NotFound:               connNotFound,
	AllowSharedReplacement: true,
}

func loadConfig() (*Config, error) {
	cfg, err := store.Load()
	return (*Config)(cfg), err
}

func (cfg *Config) remove(name string) error {
	return store.Remove(name, (*config.Connector[Instance, Connection])(cfg))
}

// resolve resolves a connection from the -c/--conn flag, falling back to
// defaultConnection.
func resolve(cfg *Config, flagConn string) (string, Connection, error) {
	name := flagConn
	if name == "" {
		name = cfg.DefaultConnection
	}
	if name == "" {
		return "", Connection{}, output.NewError(output.CodeConnNotFound,
			"no connection specified and no default connection set",
			"specify one with -c/--conn, or create one with muxcat sqlite conn add <name> --path <file> --set-default")
	}
	conn, ok := cfg.Connections[name]
	if !ok {
		return "", Connection{}, output.NewError(output.CodeConnNotFound,
			fmt.Sprintf("connection not found: %s", name),
			"list connections with muxcat sqlite conn ls, or create one with muxcat sqlite conn add")
	}
	return name, conn, nil
}

// instancePath resolves the file path of the instance a connection points
// to (with ~ expansion).
func (c *Config) instancePath(conn Connection) (string, error) {
	inst, ok := c.Instances[conn.Instance]
	if !ok {
		return "", output.NewError(output.CodeConfigInvalid,
			fmt.Sprintf("instance %q referenced by the connection does not exist", conn.Instance), "")
	}
	return ExpandHome(inst.Path), nil
}

// ExpandHome expands a leading ~ to the user's home directory.
func ExpandHome(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// dsnEscaper escapes the characters that would otherwise corrupt the
// file: URI query string when a path contains them.
var dsnEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

// dsn builds a DSN from the _pragma= common subset supported by both
// drivers; readonly connections get mode=ro.
func dsn(path string, readonly bool) string {
	if path == ":memory:" {
		return ":memory:"
	}
	d := "file:" + dsnEscaper.Replace(path) + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	if readonly {
		d += "&mode=ro"
	}
	return d
}
