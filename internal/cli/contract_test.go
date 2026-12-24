package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ravenmk2/muxcat/internal/output"
)

func invoke(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	root := NewRoot("test")
	var out, stderr bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&stderr)
	root.SetArgs(args)
	cmd, err := root.ExecuteC()
	code := 0
	if err != nil {
		code = exitError(cmd, err, args)
	}
	return code, out.String(), stderr.String()
}

func TestConfiguredRowLimitIsExact(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUXCAT_HOME", dir)
	for _, literal := range []string{"9007199254740993", "9223372036854775807", "9223372036854775808"} {
		data := []byte(`{"version":1,"props":{"defaults":{"limit":` + literal + `}}}`)
		if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		want, err := strconv.Atoi(literal)
		d := loadDefaults()
		if d.hasLimit != (err == nil) || (d.hasLimit && d.limit != want) {
			t.Fatalf("limit %s: got %d, hasLimit=%v", literal, d.limit, d.hasLimit)
		}
	}
}

func TestFailureMode(t *testing.T) {
	for _, flags := range [][]string{{"--json"}, {"--output", "json"}, nil} {
		dir := t.TempDir()
		t.Setenv("MUXCAT_HOME", dir)
		if flags == nil {
			runConfig(t, "", "set", "defaults.output", "json")
		}
		for _, args := range [][]string{{"config", "get", "missing"}, {"config", "get"}} {
			code, out, stderr := invoke(t, append(args, flags...)...)
			var env output.Envelope
			if code != output.ExitUsage || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || env.OK || env.Error == nil {
				t.Fatalf("unexpected error output for %v, code %d", flags, code)
			}
		}
	}
}

func TestMarkdownDefault(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	for _, mode := range []string{"md", "markdown"} {
		runConfig(t, "", "set", "defaults.output", mode)
		code, out, stderr := invoke(t, "config", "get", "defaults")
		if code != 0 || stderr != "" || !strings.Contains(out, "- **output**: "+mode) {
			t.Fatalf("default %s: code %d, %q, %q", mode, code, out, stderr)
		}
		code, out, stderr = invoke(t, "config", "get", "defaults", "--json")
		if code != 0 || stderr != "" || !json.Valid([]byte(out)) {
			t.Fatal("--json should override Markdown")
		}
	}
}

func TestConfigValidationEnvelope(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUXCAT_HOME", dir)
	path := filepath.Join(dir, "redis.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"connections":{"demo":{"instance":"demo","password":"s3cret"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"json", "plain", "table", "tsv", "md", "markdown"} {
		code, out, stderr := invoke(t, "config", "validate", path, "--output", mode)
		if code != output.ExitUsage || strings.Contains(out+stderr, "s3cret") {
			t.Fatal("invalid credential accepted or echoed")
		}
		if mode == "json" {
			var env output.Envelope
			if json.Unmarshal([]byte(out), &env) != nil || env.OK || env.Error == nil || env.Data == nil || stderr != "" {
				t.Fatal("expected exactly one failure with validation results")
			}
		}
	}
}

func TestSetMainProtected(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUXCAT_HOME", dir)
	runConfig(t, "", "key", "init", "--source=file")
	path := filepath.Join(dir, "config.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"key.source", "env"}, {"props.key.source", "env"}, {"props.key", "{}"}, {"props", "{}"}, {"props", `{"key":{"source":"env"}}`}, {"defaults.limit", "bad"}, {"defaults.timeout", "0s"}, {"defaults.output", "invalid"}} {
		runConfig(t, output.CodeConfigInvalid, "set", pair[0], pair[1])
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("rejected write changed config")
		}
	}
	runConfig(t, "", "set", "custom_counter", "9007199254740993")
	runConfig(t, "", "set", "defaults.limit", "5")
	if out := runConfig(t, "", "get", "custom_counter", "--json"); !bytes.Contains(out, []byte("9007199254740993")) {
		t.Fatal("config get lost integer precision")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(after, []byte("9007199254740993")) {
		t.Fatal("lost integer precision")
	}
}

func TestPreflightBeforeMutation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUXCAT_HOME", dir)
	for _, flag := range []string{"--output=bad", "--limit=-1", "--timeout=0s", "--timeout=-1s"} {
		code, _, _ := invoke(t, "config", "set", "defaults.limit", "5", flag)
		if code != 2 {
			t.Fatalf("expected usage error for %s", flag)
		}
		if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
			t.Fatalf("side effect with %s", flag)
		}
	}
}

func TestEarlyUsageErrors(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	for _, args := range [][]string{
		{"config", "get", "defaults.output", "--limit", "bad", "--json"},
		{"config", "get", "defaults.output", "--json", "--limit", "bad"},
		{"--json", "unknown"},
		{"unknown", "--output=json"},
		{"config", "path", "s3cret", "--json"},
		{"config", "path", "--bad-flag", "--output", "json"},
	} {
		code, out, stderr := invoke(t, args...)
		var env output.Envelope
		if code != output.ExitUsage || stderr != "" || strings.Contains(out, "s3cret") || json.Unmarshal([]byte(out), &env) != nil || env.OK || env.Error == nil {
			t.Fatalf("bad usage response for %v, exit %d", args, code)
		}
	}
	if code, out, stderr := invoke(t, "config", "path", "--limit", "bad", "--", "--json"); code != 2 || out != "" || stderr == "" {
		t.Fatal("treated a positional argument as an output flag")
	}
}

func TestExplicitAutoAndInvalidTimeout(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUXCAT_HOME", dir)
	runConfig(t, "", "set", "defaults.output", "json")
	code, out, _ := invoke(t, "config", "get", "defaults.output", "--output", "auto")
	if code != 0 || strings.Contains(out, "\"ok\"") {
		t.Fatal("auto did not override configured JSON")
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"version":1,"props":{"defaults":{"timeout":"0s"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := invoke(t, "config", "validate"); code != 2 {
		t.Fatal("zero default timeout passed validation")
	}
	if FlagTimeout(NewRoot("test")) != DefaultTimeout {
		t.Fatal("nonpositive timeout was applied")
	}
	runConfig(t, "", "set", "defaults.timeout", "2s")
}
