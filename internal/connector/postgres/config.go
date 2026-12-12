package postgres

import (
	"fmt"
	"net"
	"strconv"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// FileName is the postgres connector's config file name.
const FileName = "postgres.json"

// Instance is a PostgreSQL endpoint: pure endpoint properties only.
type Instance struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	TLS  bool   `json:"tls,omitempty"`
}

// Connection is a session config pointing at an instance: credentials, the
// default database, and usage policies. Password is stored as an enc:v1:
// blob and is never echoed back in output.
type Connection struct {
	Instance string `json:"instance"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Database string `json:"database,omitempty"`
	Readonly bool   `json:"readonly,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
}

// Config is the postgres.json model.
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
			"specify one with -c/--conn, or create one with muxcat postgres conn add <name> --host <host> --set-default")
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

// addr renders the host:port of an instance.
func addr(inst Instance) string {
	return net.JoinHostPort(inst.Host, strconv.Itoa(inst.Port))
}
