package redis

import (
	"fmt"
	"net"
	"strconv"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// FileName is the redis connector's config file name.
const FileName = "redis.json"

// Instance is a redis standalone endpoint: pure endpoint properties only.
// Username/Password/DB are legacy fields kept as fallbacks for configs
// written before credentials and db moved to connections; new configs never
// write them.
type Instance struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"` // legacy fallback
	Password string `json:"password,omitempty"` // legacy fallback (enc:v1: blob)
	DB       int    `json:"db,omitempty"`       // legacy fallback
	TLS      bool   `json:"tls,omitempty"`
}

// Connection is a session config pointing at an instance: credentials, the
// logical database, and usage policies. Password is stored as an enc:v1:
// blob and is never echoed back in output.
type Connection struct {
	Instance       string `json:"instance"`
	Username       string `json:"username,omitempty"`
	Password       string `json:"password,omitempty"`
	DB             *int   `json:"db,omitempty"`
	Readonly       bool   `json:"readonly,omitempty"`
	AllowDangerous bool   `json:"allowDangerous,omitempty"`
	Timeout        string `json:"timeout,omitempty"`
}

// Config is the redis.json model.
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
			"specify one with -c/--conn, or create one with muxcat redis conn add <name> --host <host> --set-default")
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

// effectiveDB resolves the logical database: the connection-level db wins;
// the instance-level db is a legacy fallback for old configs.
func effectiveDB(inst Instance, conn Connection) int {
	if conn.DB != nil {
		return *conn.DB
	}
	return inst.DB
}

// effectiveUsername / effectivePassword resolve credentials: connection-level
// values win; instance-level fields are a legacy fallback for configs written
// before credentials moved to connections.
func effectiveUsername(inst Instance, conn Connection) string {
	if conn.Username != "" {
		return conn.Username
	}
	return inst.Username
}

func effectivePassword(inst Instance, conn Connection) string {
	if conn.Password != "" {
		return conn.Password
	}
	return inst.Password
}

// addr renders the host:port of an instance.
func addr(inst Instance) string {
	return net.JoinHostPort(inst.Host, strconv.Itoa(inst.Port))
}
