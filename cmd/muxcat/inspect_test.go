package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

func localCommand(t *testing.T, want string, args ...string) string {
	t.Helper()
	root := cli.NewRoot("test")
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs(args)
	err := root.Execute()
	code := ""
	if err != nil {
		code = output.ToError(err).Code
	}
	if code != want {
		t.Fatalf("command %s: got %s, want %s", args[0], code, want)
	}
	if strings.Contains(buf.String(), "s3cret") || strings.Contains(buf.String(), "enc:v1:") || (err != nil && strings.Contains(err.Error(), "s3cret")) {
		t.Fatal("credential in output")
	}
	return buf.String()
}

func TestInspectAndRotate(t *testing.T) {
	home := t.TempDir()
	dest := filepath.Join(t.TempDir(), "rotated")
	t.Setenv("MUXCAT_HOME", home)
	localCommand(t, "", "config", "key", "init", "--source=file")
	localCommand(t, "", "redis", "conn", "add", "cache", "--skip-test", "--host", "127.0.0.1", "--password", "s3cret")
	localCommand(t, "", "sqlite", "conn", "add", "demo", "--path", ":memory:")
	localCommand(t, "", "config", "set", "custom_counter", "9007199254740993")
	for _, mode := range []string{"plain", "table", "tsv", "json"} {
		out := localCommand(t, "", "conn", "ls", "--output", mode)
		if !strings.Contains(out, "cache") || !strings.Contains(out, "demo") || strings.Contains(out, "127.0.0.1") {
			t.Fatal("unexpected connection summary")
		}
		localCommand(t, "", "doctor", "--output", mode)
	}
	localCommand(t, output.CodeUnsupportedOperation, "tui", "--json")
	localCommand(t, output.CodeConnectorUnknown, "connector", "describe", "unknown")
	var desc struct {
		Data struct {
			Commands []struct {
				Path  string
				Flags []struct{ Name string }
			}
		}
	}
	data := localCommand(t, "", "connector", "describe", "sqlite", "--json")
	if err := json.Unmarshal([]byte(data), &desc); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range desc.Data.Commands {
		if c.Path == "muxcat sqlite query" {
			for _, f := range c.Flags {
				if f.Name == "stream" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("missing query flag metadata")
	}
	read := func(dir, name string) []byte {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	original := map[string][]byte{}
	for _, name := range []string{"key", "redis.json", "config.json", "sqlite.json"} {
		original[name] = read(home, name)
	}
	localCommand(t, output.CodeConfigInvalid, "config", "key", "rotate", "--out", home)
	report := localCommand(t, "", "config", "key", "rotate", "--out", dest, "--json")
	if !strings.Contains(report, `"credentials": 1`) {
		t.Fatal("incorrect rotation count")
	}
	localCommand(t, output.CodeConfigInvalid, "config", "key", "rotate", "--out", dest)
	for name, before := range original {
		if !bytes.Equal(before, read(home, name)) {
			t.Fatal("source modified")
		}
		if (name == "key" || name == "redis.json") && bytes.Equal(before, read(dest, name)) {
			t.Fatal("key or ciphertext was reused")
		}
	}
	if !bytes.Contains(read(dest, "config.json"), []byte("9007199254740993")) {
		t.Fatal("lost unrelated setting")
	}
	t.Setenv("MUXCAT_HOME", dest)
	localCommand(t, "", "doctor", "--json")
	if err := os.WriteFile(filepath.Join(dest, "key"), original["key"], 0o600); err != nil {
		t.Fatal(err)
	}
	localCommand(t, output.CodeConfigInvalid, "doctor", "--json")
	bad := filepath.Join(t.TempDir(), "invalid")
	localCommand(t, output.CodeConfigInvalid, "config", "key", "rotate", "--out", bad)
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("failed rotation left files")
	}
	t.Setenv("MUXCAT_HOME", home)
	localCommand(t, "", "doctor", "--json")
}
