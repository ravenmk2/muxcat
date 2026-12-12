package mongodb

import (
	"fmt"
	"net"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// FileName is the mongodb connector's config file name.
const FileName = "mongodb.json"

// defaultPort is the MongoDB default port.
const defaultPort = 27017

// Instance is a MongoDB endpoint: pure endpoint properties only. Hosts
// carries a single entry in phase 1; an entry without a port defaults to
// 27017. ReplicaSet is reserved and populated when --uri carries
// replicaSet.
type Instance struct {
	Hosts      []string `json:"hosts"`
	TLS        bool     `json:"tls,omitempty"`
	ReplicaSet string   `json:"replicaSet,omitempty"`
}

// Connection is a session config pointing at an instance: credentials, the
// auth source, and the default database. Password is stored as an enc:v1:
// blob and is never echoed back in output.
type Connection struct {
	Instance   string `json:"instance"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"password,omitempty"`
	AuthSource string `json:"authSource,omitempty"`
	Database   string `json:"database,omitempty"`
	Readonly   bool   `json:"readonly,omitempty"`
	Timeout    string `json:"timeout,omitempty"`
}

// Config is the mongodb.json model.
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
			"specify one with -c/--conn, or create one with muxcat mongodb conn add <name> --host <host> --set-default")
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

// addr renders the first host of an instance with an explicit port.
func addr(inst Instance) string {
	if len(inst.Hosts) == 0 {
		return ""
	}
	return normalizeHost(inst.Hosts[0])
}

// normalizeHost ensures a host entry carries an explicit port (default
// 27017).
func normalizeHost(h string) string {
	if _, _, err := net.SplitHostPort(h); err != nil {
		return net.JoinHostPort(h, fmt.Sprint(defaultPort))
	}
	return h
}
