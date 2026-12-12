package jenkins

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// FileName is the jenkins connector's config file name.
const FileName = "jenkins.json"

// Instance is a Jenkins endpoint: the base URL only. Credentials live on
// connections, so one instance can serve multiple connections (different
// users).
type Instance struct {
	URL string `json:"url"`
}

// Connection is a session config pointing at an instance: credentials and
// usage policies. Token is the Jenkins API token (not the web login
// password), stored as an enc:v1: blob and never echoed back in output.
type Connection struct {
	Instance string `json:"instance"`
	Username string `json:"username,omitempty"`
	Token    string `json:"token,omitempty"`
	Readonly bool   `json:"readonly,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
}

// Config is the jenkins.json model.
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
			"specify one with -c/--conn, or create one with muxcat jenkins conn add <name> --url <url> --set-default")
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

// normalizeURL validates a base URL and strips trailing slashes. The URL
// must carry an http/https scheme and must not embed credentials: basic
// auth is built from the connection's username/token, and plaintext
// credentials never touch the config file.
func normalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", output.NewError(output.CodeConfigInvalid,
			"invalid url", "example: http://127.0.0.1:8080 or https://jenkins.example.com")
	}
	if u.User != nil {
		return "", output.NewError(output.CodeConfigInvalid,
			"url must not contain credentials (user:password@host)",
			"pass credentials with --username/--token; they are stored encrypted")
	}
	return strings.TrimRight(u.String(), "/"), nil
}
