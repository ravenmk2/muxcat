package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

func runConfig(t *testing.T, wantCode string, args ...string) []byte {
	t.Helper()
	root := NewRoot("test")
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"config"}, args...))
	err := root.Execute()
	var failure []byte
	if err != nil {
		e := output.ToError(err)
		failure, err = json.Marshal(e)
		if err != nil || e.Code != wantCode {
			t.Fatalf("unexpected error code %s, want %s", e.Code, wantCode)
		}
	} else if wantCode != "" {
		t.Fatalf("expected error %s", wantCode)
	}
	for _, value := range []string{"s3cret", "topsecret", os.Getenv("MUXCAT_KEY")} {
		if value != "" && (strings.Contains(stdout.String(), value) || strings.Contains(stderr.String(), value) || bytes.Contains(failure, []byte(value))) {
			t.Fatal("credential leaked in command output or error")
		}
	}
	return stdout.Bytes()
}

func checkKeyStatus(t *testing.T, want map[string]any) {
	t.Helper()
	var envelope output.Envelope
	if err := json.Unmarshal(runConfig(t, "", "key", "status", "--json"), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.OK || !reflect.DeepEqual(envelope.Data, want) {
		t.Fatalf("status data = %v, want %v", envelope.Data, want)
	}
}

func TestConfigKeySelection(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.DirEnv, dir)
	value := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'x'}, 32))
	t.Setenv("MUXCAT_KEY", value)
	status := map[string]any{"initialized": false, "source": "env", "env_set": true, "env_valid": true}
	checkKeyStatus(t, status)
	runConfig(t, "", "key", "unset-source")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("implicit env use or unset-source wrote to fresh config directory")
	}
	runConfig(t, "", "set", "defaults.limit", "42")
	path := filepath.Join(dir, config.MainFile)
	doc, err := config.Load(config.MainFile)
	if err != nil {
		t.Fatal(err)
	}
	config.Set(doc, "props.custom_counter", json.Number("9007199254740993"))
	if err := config.Save(config.MainFile, doc); err != nil {
		t.Fatal(err)
	}
	runConfig(t, "", "key", "init", "--source=env")
	status["initialized"] = true
	checkKeyStatus(t, status)
	runConfig(t, "", "key", "init")
	runConfig(t, "", "validate")
	runConfig(t, output.CodeConfigInvalid, "key", "init", "--source=file", "--yes")
	if _, err := os.Stat(filepath.Join(dir, "key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("env initialization or rejected switch created a key file")
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte(value)) || !bytes.Contains(data, []byte("9007199254740993")) {
		t.Fatal("init must preserve other settings and store only the source name")
	}
	runConfig(t, "", "key", "unset-source")
	runConfig(t, "", "key", "unset-source")
	runConfig(t, "", "validate")
	runConfig(t, "", "key", "init", "--source=file")
	checkKeyStatus(t, map[string]any{"initialized": true, "source": "file", "env_set": true, "file_exists": true, "file_valid": true})
	for _, mode := range []string{"plain", "tsv", "table"} {
		data := runConfig(t, "", "key", "status", "--output", mode)
		if !bytes.Contains(data, []byte("file_valid: true")) || bytes.Contains(data, []byte("env_valid")) {
			t.Errorf("unexpected fields in %s output", mode)
		}
	}
	runConfig(t, "", "key", "unset-source")
	doc, err = config.Load(config.MainFile)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := config.Get(doc, "props.defaults.limit"); !ok || v != 42.0 {
		t.Fatal("other config values must survive init and unset")
	}
	if _, ok := config.Get(doc, "props.key.source"); ok {
		t.Fatal("unset must remove source entirely")
	}
}

func TestConfigKeyInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.DirEnv, dir)
	t.Setenv("MUXCAT_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'x'}, 32)))
	path := filepath.Join(dir, config.MainFile)
	for _, contents := range []string{
		"{", "null", "[]", `{}`, `{"version":2}`,
		`{"version":1,"props":null}`, `{"version":1,"props":{"key":"s3cret"}}`,
		`{"version":1,"props":{"key":{"source":""}}}`, `{"version":1,"props":{"key":{"source":null}}}`,
		`{"version":1,"props":{"key":{"source":"keychain"}}}`, `{"version":1,"props":{"key":{"source":"topsecret"}}}`,
		`{"version":1,"props":{"key":{"source":1}}}`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"key", "init", "--source=file"}, {"key", "status", "--json"}, {"key", "unset-source"}, {"validate"}} {
			runConfig(t, output.CodeConfigInvalid, args...)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != contents {
			t.Fatal("malformed config was modified")
		}
	}
}

func TestConfigKeyInvalidEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.DirEnv, dir)
	t.Setenv("MUXCAT_KEY", "")
	if err := os.Unsetenv("MUXCAT_KEY"); err != nil {
		t.Fatal(err)
	}
	runConfig(t, output.CodeKeyUnavailable, "key", "status")
	runConfig(t, output.CodeKeyUnavailable, "key", "init", "--source=env")
	key := bytes.Repeat([]byte{0xff}, 32)
	for _, value := range []string{"", "topsecret", base64.StdEncoding.EncodeToString([]byte("short")),
		base64.RawStdEncoding.EncodeToString(key), base64.URLEncoding.EncodeToString(key), base64.StdEncoding.EncodeToString(key) + "\n"} {
		t.Setenv("MUXCAT_KEY", value)
		runConfig(t, output.CodeKeyUnavailable, "key", "status", "--json")
		runConfig(t, output.CodeKeyUnavailable, "key", "init", "--source=env")
	}
	for _, value := range []string{"", "topsecret", "keychain"} {
		runConfig(t, output.CodeConfigInvalid, "key", "init", "--source="+value)
	}
	if _, err := os.Stat(filepath.Join(dir, config.MainFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed validation recorded a source")
	}
	t.Setenv("MUXCAT_KEY", base64.StdEncoding.EncodeToString(key))
	runConfig(t, "", "key", "init", "--source=env")
	if err := os.WriteFile(filepath.Join(dir, "key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("MUXCAT_KEY"); err != nil {
		t.Fatal(err)
	}
	runConfig(t, output.CodeKeyUnavailable, "key", "status", "--json")
	for _, value := range []string{"", "topsecret"} {
		t.Setenv("MUXCAT_KEY", value)
		runConfig(t, output.CodeKeyUnavailable, "key", "status", "--json")
		runConfig(t, output.CodeKeyUnavailable, "key", "init")
	}
}
