// Package schema embeds JSON Schemas (Draft 2020-12) via go:embed and
// provides config document validation.
package schema

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ravenmk2/muxcat/internal/output"
)

//go:embed *.schema.json
var FS embed.FS

// baseURI is the common prefix of the schema $ids.
const baseURI = "https://github.com/ravenmk2/muxcat/schema/"

// SchemaName returns the embedded schema name matching a config file, or
// "" when none matches. Convention: config.json → config.schema.json;
// <connector>.json → <connector>.schema.json.
func SchemaName(configFile string) string {
	name := strings.TrimSuffix(configFile, ".json") + ".schema.json"
	if _, err := FS.Open(name); err != nil {
		return ""
	}
	return name
}

// Validate validates a config document. configFile is the file name (e.g.
// config.json, sqlite.json) and selects the schema; files without a
// matching schema yield CONFIG_INVALID.
func Validate(configFile string, data []byte) error {
	name := SchemaName(configFile)
	if name == "" {
		return output.NewError(output.CodeConfigInvalid,
			"no schema matches "+configFile, "")
	}

	sch, err := compiled(name)
	if err != nil {
		return err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return output.NewError(output.CodeConfigInvalid,
			configFile+" is not valid JSON", "")
	}
	if err := sch.Validate(inst); err != nil {
		// Raw validator messages may contain the rejected credential.
		msg := configFile + " failed validation"
		var failure *jsonschema.ValidationError
		if errors.As(err, &failure) {
			for len(failure.Causes) > 0 {
				failure = failure.Causes[0]
			}
			if len(failure.InstanceLocation) > 0 {
				msg += " at /" + strings.Join(failure.InstanceLocation, "/")
			}
		}
		return output.NewError(output.CodeConfigInvalid, msg, "")
	}
	return nil
}

// Compile lazily and serialize compiler access. Compiled schemas can be
// validated concurrently and only embedded names enter the cache.
var compiler = sync.OnceValues(func() (*jsonschema.Compiler, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	c.RegisterFormat(&jsonschema.Format{Name: "positive-go-duration", Validate: func(value any) error {
		text, _ := value.(string)
		if d, err := time.ParseDuration(text); err != nil || d <= 0 {
			return errors.New("expected a positive duration")
		}
		return nil
	}})
	entries, err := FS.ReadDir(".")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		raw, err := FS.ReadFile(e.Name())
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return nil, output.NewError(output.CodeConfigInvalid,
				fmt.Sprintf("embedded schema %s failed to parse: %v", e.Name(), err), "")
		}
		if err := c.AddResource(baseURI+e.Name(), doc); err != nil {
			return nil, err
		}
	}

	return c, nil
})

var schemaMu sync.Mutex
var schemas = make(map[string]*jsonschema.Schema)

func compiled(name string) (*jsonschema.Schema, error) {
	schemaMu.Lock()
	defer schemaMu.Unlock()
	if sch := schemas[name]; sch != nil {
		return sch, nil
	}
	c, err := compiler()
	if err != nil {
		return nil, err
	}
	sch, err := c.Compile(baseURI + name)
	if err != nil {
		return nil, output.NewError(output.CodeConfigInvalid, fmt.Sprintf("schema %s failed to compile: %v", name, err), "")
	}
	schemas[name] = sch
	return sch, nil
}
