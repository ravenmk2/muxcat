package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/secret"
)

func TestConnCredentialUpdate(t *testing.T) {
	for _, tc := range []struct {
		connector, command, flag, field string
		add                             []string
	}{
		{"amqp", "set-passwd", "password", "password", []string{"--url", "amqp://127.0.0.1:5672", "--username", "guest"}},
		{"elasticsearch", "set-passwd", "password", "password", []string{"--url", "http://127.0.0.1:9200", "--username", "guest"}},
		{"emqx", "set-passwd", "password", "password", []string{"--url", "http://127.0.0.1:18083", "--api-key", "guest", "--api-secret", "s3cret", "--username", "guest"}},
		{"etcd", "set-passwd", "password", "password", []string{"--endpoints", "127.0.0.1:2379", "--username", "guest"}},
		{"mongodb", "set-passwd", "password", "password", []string{"--host", "127.0.0.1", "--username", "guest"}},
		{"mqtt", "set-passwd", "password", "password", []string{"--url", "mqtt://127.0.0.1:1883", "--username", "guest"}},
		{"mysql", "set-passwd", "password", "password", []string{"--host", "127.0.0.1", "--database", "shop", "--tls", "--username", "guest"}},
		{"nacos", "set-passwd", "password", "password", []string{"--url", "http://127.0.0.1:8848", "--username", "guest"}},
		{"openobserve", "set-passwd", "password", "password", []string{"--url", "http://127.0.0.1:5080", "--username", "guest"}},
		{"postgres", "set-passwd", "password", "password", []string{"--host", "127.0.0.1", "--username", "guest"}},
		{"rabbitmq", "set-passwd", "password", "password", []string{"--url", "http://127.0.0.1:15672", "--username", "guest"}},
		{"redis", "set-passwd", "password", "password", []string{"--host", "127.0.0.1", "--db", "3", "--tls", "--username", "guest"}},
		{"jenkins", "set-token", "token", "token", []string{"--url", "http://127.0.0.1:8080", "--username", "guest"}},
		{"elasticsearch", "set-apikey", "apikey", "apiKey", []string{"--url", "http://127.0.0.1:9200"}},
		{"emqx", "set-secret", "api-secret", "apiSecret", []string{"--url", "http://127.0.0.1:18083", "--api-key", "guest", "--username", "guest", "--password", "s3cret"}},
	} {
		connector := tc.connector
		t.Run(connector+"/"+tc.command, func(t *testing.T) {
			t.Setenv("MUXCAT_HOME", t.TempDir())
			localCommand(t, "", "config", "key", "init", "--source=file")
			key, _, err := secret.MasterKey()
			if err != nil {
				t.Fatal(err)
			}
			args := []string{connector, "conn", "add", "local", "--skip-test", "--" + tc.flag, "s3cret", "--readonly", "--timeout", "5s"}
			localCommand(t, "", append(args, tc.add...)...)
			file := connector + ".json"
			before, err := config.Inspect(file)
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			root := cli.NewRoot("test")
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetIn(strings.NewReader(" topsecret \r\n"))
			root.SetArgs([]string{connector, "conn", tc.command, "local", "--" + tc.flag + "-stdin", "--json"})
			if err := root.Execute(); err != nil {
				t.Fatalf("credential update failed with %s", output.ToError(err).Code)
			}
			var env output.Envelope
			if json.Unmarshal(stdout.Bytes(), &env) != nil || !env.OK || env.Meta.Connector != connector || env.Meta.Connection != "local" {
				t.Fatal("invalid success envelope")
			}
			if stderr.Len() != 0 || strings.Contains(stdout.String(), "topsecret") || strings.Contains(stdout.String(), secret.Prefix) {
				t.Fatal("unexpected output or leaked credential")
			}
			after, err := config.Inspect(file)
			if err != nil {
				t.Fatal(err)
			}
			path := "connections.local." + tc.field
			value, _ := config.Get(after, path)
			blob, _ := value.(string)
			plain, err := secret.Decrypt(key, blob)
			if err != nil || string(plain) != " topsecret " {
				t.Fatal("stored credential did not round-trip")
			}
			config.Set(before, path, blob)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("fields other than the selected credential changed")
			}
			out := localCommand(t, "", connector, "conn", tc.command, "local", "--"+tc.flag, "s3cret")
			if !strings.Contains(out, "Warning: --"+tc.flag+" ") {
				t.Fatal("missing plaintext flag warning")
			}
			localCommand(t, output.CodeConfigInvalid, connector, "conn", tc.command, "local", "--"+tc.flag+"=")
			localCommand(t, output.CodeConfigInvalid, connector, "conn", tc.command, "local", "--"+tc.flag, "s3cret", "--"+tc.flag+"-stdin")
			localCommand(t, "", connector, "conn", "show", "local", "--json")
		})
	}
}

func TestConnEditsKeepCustomFields(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MUXCAT_HOME", home)
	localCommand(t, "", "config", "key", "init", "--source=file")
	file := filepath.Join(home, "redis.json")
	const initial = `{"version":1,"custom":{"counter":9007199254740993,"labels":["demo",null]},"note":null}`
	if err := os.WriteFile(file, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := config.Inspect("redis.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "local", "--skip-test", "--host", "127.0.0.1"},
		{"set-passwd", "local", "--password", "s3cret"},
		{"add", "other", "--skip-test", "--host", "127.0.0.1"},
		{"default", "other"},
		{"rm", "other", "--yes"},
		{"rm", "local", "--yes"},
	} {
		localCommand(t, "", append([]string{"redis", "conn"}, args...)...)
		after, err := config.Inspect("redis.json")
		if err != nil {
			t.Fatal(err)
		}
		if note, ok := after["note"]; !ok || note != nil || !reflect.DeepEqual(before["custom"], after["custom"]) {
			t.Fatalf("custom fields changed after conn %s", args[0])
		}
		if args[0] == "rm" && args[1] == "local" && !reflect.DeepEqual(before, after) {
			t.Fatal("deleted entries survived the last removal")
		}
	}
}

func TestConnPasswdInputs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MUXCAT_HOME", home)
	localCommand(t, "", "config", "key", "init", "--source=file")
	localCommand(t, "", "redis", "conn", "add", "local", "--skip-test", "--host", "127.0.0.1")
	localCommand(t, "", "redis", "conn", "add", "other", "--skip-test", "--host", "127.0.0.1", "--set-default")
	for _, mode := range []string{"table", "plain", "tsv", "json"} {
		out := localCommand(t, "", "redis", "conn", "set-passwd", "local", "--password", "s3cret", "--output", mode)
		if !strings.Contains(out, "Warning: --password") {
			t.Fatal("missing plaintext flag warning")
		}
	}
	localCommand(t, "", "redis", "conn", "passwd", "local", "--password", "s3cret") // Alias.
	localCommand(t, "", "doctor")
	read := func() []byte {
		data, err := os.ReadFile(filepath.Join(home, "redis.json"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read()
	if bytes.Contains(before, []byte("s3cret")) || !bytes.Contains(before, []byte(secret.Prefix)) || !bytes.Contains(before, []byte(`"defaultConnection": "other"`)) {
		t.Fatal("password was not encrypted or default changed")
	}
	localCommand(t, output.CodeConnNotFound, "redis", "conn", "set-passwd", "missing", "--password", "s3cret")
	localCommand(t, output.CodeMissingArgument, "redis", "conn", "set-passwd", "local", "s3cret")
	localCommand(t, output.CodeConfigInvalid, "redis", "conn", "set-passwd", "local", "--password=")
	localCommand(t, output.CodeConfigInvalid, "redis", "conn", "set-passwd", "local", "--password", "s3cret", "--password-stdin")
	localCommand(t, output.CodeMissingArgument, "redis", "conn", "set-passwd", "local", "--password-stdin=s3cret")
	for _, tc := range []struct {
		stdin string
		code  string
	}{
		{"", output.CodeMissingArgument},
		{"\n", output.CodeConfigInvalid},
		{"s3cret\nsecond\n", output.CodeConfigInvalid},
	} {
		root := cli.NewRoot("test")
		root.PersistentPreRunE = nil // Use the non-interactive runtime even on a terminal.
		args := []string{"redis", "conn", "set-passwd", "local"}
		if tc.stdin != "" {
			args = append(args, "--password-stdin")
		}
		root.SetArgs(args)
		root.SetIn(strings.NewReader(tc.stdin))
		var buf bytes.Buffer
		root.SetErr(&buf)
		root.SetOut(&buf)
		err := root.Execute()
		if err == nil || output.ToError(err).Code != tc.code || strings.Contains(buf.String()+err.Error(), "s3cret") {
			t.Fatal("unsafe or missing password input error")
		}
	}
	if err := os.Remove(filepath.Join(home, "key")); err != nil {
		t.Fatal(err)
	}
	localCommand(t, output.CodeKeyUnavailable, "redis", "conn", "set-passwd", "local", "--password", "s3cret")
	if !bytes.Equal(before, read()) {
		t.Fatal("failed update changed the configuration")
	}
}

func TestConnCredentialAuthModes(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	localCommand(t, "", "config", "key", "init", "--source=file")
	localCommand(t, "", "es", "conn", "add", "local", "--skip-test", "--url", "http://127.0.0.1:9200", "--apikey", "s3cret")
	localCommand(t, "", "emqx", "conn", "add", "local", "--skip-test", "--url", "http://127.0.0.1:18083", "--api-key", "guest", "--api-secret", "s3cret")
	for _, name := range []string{"es", "emqx"} {
		localCommand(t, output.CodeConfigInvalid, name, "conn", "set-passwd", "local", "--password", "s3cret")
	}
	localCommand(t, "", "es", "conn", "add", "basic", "--skip-test", "--url", "http://127.0.0.1:9200", "--username", "guest")
	localCommand(t, output.CodeConfigInvalid, "es", "conn", "set-apikey", "basic", "--apikey", "s3cret")
	localCommand(t, "", "emqx", "conn", "add", "both", "--skip-test", "--url", "http://127.0.0.1:18083", "--username", "guest", "--password", "s3cret")
	localCommand(t, output.CodeConfigInvalid, "emqx", "conn", "set-secret", "both", "--api-secret", "s3cret")
	localCommand(t, "", "emqx", "conn", "set-secret", "both", "--api-key", "guest", "--api-secret", "s3cret")
	before, err := config.Inspect("emqx.json")
	if err != nil {
		t.Fatal(err)
	}
	localCommand(t, output.CodeConfigInvalid, "emqx", "conn", "set-secret", "both", "--api-key", "guest2", "--api-secret=")
	failed, err := config.Inspect("emqx.json")
	if err != nil || !reflect.DeepEqual(failed, before) {
		t.Fatal("failed secret update replaced the public identifier")
	}
	localCommand(t, "", "emqx", "conn", "set-secret", "both", "--api-key", "guest2", "--api-secret", "s3cret")
	after, err := config.Inspect("emqx.json")
	if err != nil {
		t.Fatal(err)
	}
	const path = "connections.both.apiSecret"
	old, _ := config.Get(before, path)
	next, _ := config.Get(after, path)
	config.Set(before, path, next)
	config.Set(before, "connections.both.apiKey", "guest2")
	if old == next || !reflect.DeepEqual(before, after) {
		t.Fatal("expected only the API identifier and secret to change")
	}
	localCommand(t, "", "doctor")
}
