package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ravenmk2/muxcat/internal/cli"
)

// Exercise both halves of the credential path through a real connector.
// The local HTTP server accepts only the original credential.
func TestConnectorMasterKeySources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, token, ok := r.BasicAuth()
		if !ok || user != "guest" || token != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"fullName":"guest"}`))
	}))
	defer server.Close()

	for _, source := range []string{"file", "implicit env"} {
		t.Run(source, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("MUXCAT_HOME", dir)
			value := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'x'}, 32))
			run := func(args ...string) {
				t.Helper()
				root := cli.NewRoot("test")
				var buf bytes.Buffer
				root.SetOut(&buf)
				root.SetErr(&buf)
				root.SetArgs(args)
				err := root.Execute()
				if bytes.Contains(buf.Bytes(), []byte("s3cret")) || bytes.Contains(buf.Bytes(), []byte(value)) {
					t.Fatal("credential appeared in CLI output")
				}
				if err != nil {
					t.Fatal("connector credential flow failed")
				}
			}
			t.Setenv("MUXCAT_KEY", value)
			if source == "file" {
				if err := os.Unsetenv("MUXCAT_KEY"); err != nil {
					t.Fatal(err)
				}
				run("config", "key", "init", "--source=file")
			}
			run("jenkins", "conn", "add", "local", "--url", server.URL, "--username", "guest", "--token", "s3cret")
			data, err := os.ReadFile(filepath.Join(dir, "jenkins.json"))
			if err != nil || !bytes.Contains(data, []byte("enc:v1:")) || bytes.Contains(data, []byte("s3cret")) {
				t.Fatal("expected only an encrypted credential on disk")
			}
			run("jenkins", "conn", "test", "local")
			if source == "file" {
				t.Setenv("MUXCAT_KEY", value)
				run("jenkins", "conn", "test", "local")
			} else if _, err := os.Stat(filepath.Join(dir, "config.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("implicit env use wrote master key configuration")
			}
		})
	}
}
