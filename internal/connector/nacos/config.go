package nacos

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// FileName is the nacos connector's config file name.
const FileName = "nacos.json"

// Instance is a Nacos endpoint: the base URL (server root, without the
// /nacos context path) plus a major-version pin ("auto", "2" or "3").
type Instance struct {
	URL     string `json:"url"`
	Version string `json:"version,omitempty"`
}

// Connection is a session config pointing at an instance: credentials,
// the working namespace, and usage policies. Password is stored as an
// enc:v1: blob and is never echoed back in output.
type Connection struct {
	Instance  string `json:"instance"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Readonly  bool   `json:"readonly,omitempty"`
	Timeout   string `json:"timeout,omitempty"`
}

// Config is the nacos.json model.
type Config config.Connector[Instance, Connection]

var store = config.Store[Instance, Connection]{
	File:       FileName,
	InstanceOf: func(c Connection) string { return c.Instance },
	NotFound:   connNotFound,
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
			"specify one with -c/--conn, or create one with muxcat nacos conn add <name> --url <url> --set-default")
	}
	conn, ok := cfg.Connections[name]
	if !ok {
		return "", Connection{}, connNotFound(name)
	}
	return name, conn, nil
}

// instanceOf returns the instance a connection points to.
func (c *Config) instanceOf(conn Connection) (Instance, error) {
	inst, ok := c.Instances[conn.Instance]
	if !ok {
		return Instance{}, output.NewError(output.CodeConfigInvalid,
			fmt.Sprintf("instance %q referenced by the connection does not exist", conn.Instance), "")
	}
	return inst, nil
}

// namespace returns the connection's working namespace, defaulting to the
// public namespace.
func (conn Connection) namespace() string {
	if conn.Namespace == "" {
		return "public"
	}
	return conn.Namespace
}

// versionPin returns the instance's major-version pin, defaulting to auto.
func (inst Instance) versionPin() string {
	switch inst.Version {
	case "2", "3":
		return inst.Version
	}
	return "auto"
}

// normalizeURL validates a base URL and strips trailing slashes. The URL
// must carry an http/https scheme and must not embed credentials: the
// bearer token is built from the connection's username/password, and
// plaintext credentials never touch the config file.
func normalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", output.NewError(output.CodeConfigInvalid,
			"invalid url", "example: http://127.0.0.1:8848 or https://nacos.example.com")
	}
	if u.User != nil {
		return "", output.NewError(output.CodeConfigInvalid,
			"url must not contain credentials (user:password@host)",
			"pass credentials with --username/--password; they are stored encrypted")
	}
	return strings.TrimRight(u.String(), "/"), nil
}
