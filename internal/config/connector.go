package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/ravenmk2/muxcat/internal/output"
)

// Connector is the common on-disk layout. Endpoint and connection fields
// remain typed and are owned by the connector.
// The structural alias lets each connector define its own Config type
// with methods and still share the generic snapshot reader.
type Connector[I, C any] = struct {
	Version           int          `json:"version"`
	Instances         map[string]I `json:"instances,omitempty"`
	Connections       map[string]C `json:"connections,omitempty"`
	DefaultConnection string       `json:"defaultConnection,omitempty"`
}

type Store[I, C any] struct {
	File             string
	InstanceOf       func(C) string
	NotFound         func(string) *output.Error
	ValidateInstance func(I) *output.Error
}

func (s Store[I, C]) Load() (*Connector[I, C], error) {
	return s.load(nil)
}

// Inspect validates and decodes the same bytes for all probes of this type.
// An absent file has no connections.
func (s Store[I, C]) Inspect() (*Connector[I, C], error) {
	data, err := inspectBytes(s.File)
	if err != nil || data == nil {
		return nil, err
	}
	// Like conn ls, only use the exact keys validated by the schema.
	// A struct decoder also accepts unrelated custom fields like "Connections".
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	var cfg Connector[I, C]
	for key, dst := range map[string]any{"instances": &cfg.Instances, "connections": &cfg.Connections} {
		if raw, ok := fields[key]; ok {
			if err := json.Unmarshal(raw, dst); err != nil {
				return nil, output.NewError(output.CodeConfigInvalid, "invalid "+s.File, "")
			}
		}
	}
	return &cfg, nil
}

// Only writers need the extra top-level fields allowed by the schema.
// Capture them from the same bytes as the locked typed snapshot.
func (s Store[I, C]) load(extra map[string]json.RawMessage) (*Connector[I, C], error) {
	path, err := Path(s.File)
	if err != nil {
		return nil, err
	}
	data, err := ReadFile(path)
	cfg := &Connector[I, C]{Version: 1}
	if err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil || cfg == nil {
			return nil, output.NewError(output.CodeConfigInvalid, s.File+" has invalid structure", "check the file with muxcat config validate")
		}
		if extra != nil {
			if err := json.Unmarshal(data, &extra); err != nil {
				return nil, output.NewError(output.CodeConfigInvalid, s.File+" has invalid structure", "")
			}
			// Match encoding/json's case-insensitive struct field lookup.
			// Remove owned fields even when omitempty drops their new value.
			for key := range extra {
				switch strings.ToLower(key) {
				case "version", "instances", "connections", "defaultconnection":
					delete(extra, key)
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, output.NewError(output.CodeConfigInvalid, "failed to read config "+path+": "+err.Error(), "")
	}
	if cfg.Instances == nil {
		cfg.Instances = map[string]I{}
	}
	if cfg.Connections == nil {
		cfg.Connections = map[string]C{}
	}
	if s.ValidateInstance != nil {
		for name, inst := range cfg.Instances {
			if err := s.ValidateInstance(inst); err != nil {
				return nil, output.NewError(output.CodeConfigInvalid, fmt.Sprintf("instance %q: %s", name, err.Message), err.Hint)
			}
		}
	}
	return cfg, nil
}

// update always reloads under a stable, per-file lock. Never wait for a
// prompt or network I/O here. The returned snapshot is for rendering only.
func (s Store[I, C]) update(change func(*Connector[I, C]) error) (*Connector[I, C], error) {
	var cfg *Connector[I, C]
	err := withLock("."+s.File+".lock", func() error {
		var err error
		extra := make(map[string]json.RawMessage)
		cfg, err = s.load(extra)
		if err != nil {
			return err
		}
		if err = change(cfg); err != nil {
			return err
		}
		if len(extra) == 0 {
			return save(s.File, cfg)
		}
		// Merge the updated fields without decoding custom numbers as float64.
		updated, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(updated, &extra); err != nil {
			return err
		}
		return save(s.File, extra)
	})
	return cfg, err
}

// CheckAdd fails early before prompting. Add repeats the check under lock.
func (s Store[I, C]) CheckAdd(name string) error {
	cfg, err := s.Load()
	if err != nil {
		return err
	}
	return s.checkAdd(cfg, name)
}

func (s Store[I, C]) checkAdd(cfg *Connector[I, C], name string) error {
	if _, ok := cfg.Connections[name]; ok {
		return output.NewError(output.CodeConfigInvalid, "connection already exists: "+name, "remove it first with muxcat "+strings.TrimSuffix(s.File, ".json")+" conn rm "+name)
	}
	if _, ok := cfg.Instances[name]; ok {
		for n, c := range cfg.Connections {
			if s.InstanceOf(c) == name {
				return output.NewError(output.CodeConfigInvalid, fmt.Sprintf("instance %q already exists and is referenced by connection %q", name, n), "choose another name, or remove connection "+n+" first")
			}
		}
	}
	return nil
}

func (s Store[I, C]) Add(name string, inst I, conn C, setDefault bool) (*Connector[I, C], error) {
	return s.update(func(cfg *Connector[I, C]) error {
		if err := s.checkAdd(cfg, name); err != nil {
			return err
		}
		cfg.Instances[name] = inst
		cfg.Connections[name] = conn
		if setDefault || cfg.DefaultConnection == "" {
			cfg.DefaultConnection = name
		}
		return nil
	})
}

func (s Store[I, C]) SetDefault(name string) (*Connector[I, C], error) {
	return s.update(func(cfg *Connector[I, C]) error {
		if _, ok := cfg.Connections[name]; !ok {
			return s.NotFound(name)
		}
		cfg.DefaultConnection = name
		return nil
	})
}

// checkUnchanged prevents applying a decision made before a prompt to
// a replacement connection or a different endpoint.
func (s Store[I, C]) checkUnchanged(name string, before, current *Connector[I, C], action string) error {
	conn, ok := current.Connections[name]
	if !ok {
		return s.NotFound(name)
	}
	instance := s.InstanceOf(conn)
	old, existed := before.Connections[name]
	if !existed || !reflect.DeepEqual(conn, old) || !reflect.DeepEqual(current.Instances[instance], before.Instances[instance]) {
		return output.NewError(output.CodeConfigInvalid, "connection changed during "+action, "check the connection and retry")
	}
	return nil
}

// ReplaceConnection only replaces the selected connection. Other changes
// made while the caller was prompting are retained from the locked reload.
func (s Store[I, C]) ReplaceConnection(name string, before *Connector[I, C], replacement C) error {
	_, err := s.update(func(cfg *Connector[I, C]) error {
		if err := s.checkUnchanged(name, before, cfg, "update"); err != nil {
			return err
		}
		cfg.Connections[name] = replacement
		return nil
	})
	return err
}

func (s Store[I, C]) Remove(name string, before *Connector[I, C]) error {
	updated, err := s.update(func(cfg *Connector[I, C]) error {
		if err := s.checkUnchanged(name, before, cfg, "removal"); err != nil {
			return err
		}
		instance := s.InstanceOf(cfg.Connections[name])
		delete(cfg.Connections, name)
		if cfg.DefaultConnection == name {
			cfg.DefaultConnection = ""
			for n := range cfg.Connections {
				if cfg.DefaultConnection == "" || n < cfg.DefaultConnection {
					cfg.DefaultConnection = n
				}
			}
		}
		for _, c := range cfg.Connections {
			if s.InstanceOf(c) == instance {
				return nil
			}
		}
		delete(cfg.Instances, instance)
		return nil
	})
	if err == nil {
		*before = *updated
	}
	return err
}
