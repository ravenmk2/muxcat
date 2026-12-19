package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

type batchReport struct {
	Summary struct{ Total, Passed, Failed int }
	Columns []string
	Rows    [][]any
}

func batchJSON(t *testing.T, want string, flags ...string) (batchReport, output.Meta) {
	t.Helper()
	root := cli.NewRoot("test")
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"conn", "test", "--json"}, flags...))
	err := root.Execute()
	if err != nil {
		e := output.ToError(err)
		if e.Code != want || stdout.Len() != 0 {
			t.Fatalf("expected %q, got %q or extra output", want, e.Code)
		}
		if err := output.WriteEnvelope(&stdout, output.Failure(e, e.Meta)); err != nil {
			t.Fatal(err)
		}
	} else if want != "" {
		t.Fatal("expected failed checks")
	}
	assertBatchSafe(t, stdout.String()+stderr.String())
	var env struct {
		OK    bool
		Data  batchReport
		Meta  output.Meta
		Error *output.ErrorBody
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil || stderr.Len() != 0 || env.OK != (want == "") || (env.Error == nil) != env.OK {
		t.Fatal("expected one envelope including partial results and no diagnostics")
	}
	if !slices.Equal(env.Data.Columns, []string{"connector", "name", "instance", "status", "latency_ms", "detail"}) || env.Data.Rows == nil {
		t.Fatal("invalid report shape")
	}
	return env.Data, env.Meta
}

func assertBatchSafe(t *testing.T, s string) {
	t.Helper()
	for _, secret := range []string{"s3cret", "topsecret", "enc:v1:", "127.0.0.1", "guest", "\x1b["} {
		if strings.Contains(s, secret) {
			t.Fatal("unexpected credentials, endpoint, response or color in batch output")
		}
	}
}

func TestBatchReport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MUXCAT_HOME", home)
	empty, _ := batchJSON(t, "")
	if empty.Summary.Total != 0 || len(empty.Rows) != 0 {
		t.Fatal("unexpected checks for empty config")
	}
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		user, password, ok := r.BasicAuth()
		if !ok || user != "guest" || password != "s3cret" {
			t.Error("expected saved credentials")
		}
		http.Error(w, "topsecret", http.StatusUnauthorized)
	}))
	defer server.Close()
	localCommand(t, "", "config", "key", "init", "--source=file")
	localCommand(t, "", "elasticsearch", "conn", "add", "bad", "--url", server.URL, "--username", "guest", "--password", "s3cret", "--skip-test")
	missing := filepath.Join(home, "missing.db")
	localCommand(t, "", "sqlite", "conn", "add", "z", "--path", missing, "--ensure-db", "--skip-test")
	localCommand(t, "", "sqlite", "conn", "add", "a", "--path", ":memory:")
	localCommand(t, "", "sqlite", "conn", "add", "b", "--path", ":memory:")
	data, meta := batchJSON(t, output.CodeAuthFailed)
	if meta.Truncated || data.Summary.Total != 4 || data.Summary.Passed != 2 || data.Summary.Failed != 2 || len(data.Rows) != 4 {
		t.Fatal("bad totals")
	}
	for i, name := range []string{"bad", "a", "b", "z"} {
		row := data.Rows[i]
		if len(row) != 6 || row[1] != name || row[2] != name || row[3] != []string{output.CodeAuthFailed, "OK", "OK", output.CodeConnectFailed}[i] || row[4] == nil {
			t.Fatal("unexpected result or order")
		}
	}
	data, meta = batchJSON(t, output.CodeConnectFailed, "--connector", "sqlite", "--limit", "1")
	if !meta.Truncated || len(data.Rows) != 1 || data.Rows[0][3] != "OK" || data.Summary.Total != 3 || data.Summary.Failed != 1 || hits.Load() != 1 {
		t.Fatal("limit changed checks or connector filter ran other probes")
	}
	data, meta = batchJSON(t, output.CodeAuthFailed, "--failed-only", "--limit", "1")
	if !meta.Truncated || len(data.Rows) != 1 || data.Summary.Total != 4 || data.Summary.Failed != 2 {
		t.Fatal("incorrect failure filtering")
	}
	for _, mode := range []string{"table", "plain", "tsv"} {
		out := localCommand(t, output.CodeAuthFailed, "conn", "test", "--output", mode, "--failed-only", "--no-color")
		assertBatchSafe(t, out)
		// A narrow terminal can truncate table cells after the first few characters.
		if strings.Contains(out, "OK") || !strings.Contains(out, "AUTH_") || !strings.Contains(out, "CONNECT") || strings.Contains(out, "4 checks") != (mode == "table") {
			t.Fatalf("incorrect %s report", mode)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("batch created a missing SQLite database")
	}
	localCommand(t, "", "sqlite", "conn", "test", "z")
	data, meta = batchJSON(t, "", "--connector", "sqlite", "--failed-only", "--limit", "1")
	if meta.Truncated || len(data.Rows) != 0 || data.Summary.Passed != 3 {
		t.Fatal("single test should still create the file and batch should open it")
	}
	// Missing key material must not block unrelated, credential-free connections.
	if err := os.Rename(filepath.Join(home, "key"), filepath.Join(home, "key.bak")); err != nil {
		t.Fatal(err)
	}
	before := hits.Load()
	data, _ = batchJSON(t, output.CodeKeyUnavailable, "--failed-only")
	if hits.Load() != before || data.Summary.Passed != 3 || len(data.Rows) != 1 || data.Rows[0][3] != output.CodeKeyUnavailable {
		t.Fatal("unavailable key should fail before dialing and only affect stored credentials")
	}
}

func TestBatchInvalidConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MUXCAT_HOME", home)
	for file, doc := range map[string]string{
		"mysql.json":  "{s3cret",
		"redis.json":  `{"version":1,"connections":{"broken":{"instance":"missing"}}}`,
		"sqlite.json": `{"version":1,"instances":{"shared":{"path":":memory:"}},"connections":{"valid":{"instance":"shared"}},"Connections":{"extra":{"instance":"missing"}}}`,
	} {
		if err := os.WriteFile(filepath.Join(home, file), []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := batchJSON(t, output.CodeConfigInvalid)
	if data.Summary.Failed != 2 || len(data.Rows) != 3 || data.Rows[0][1] != "" || data.Rows[0][4] != nil || data.Rows[1][3] != output.CodeConfigInvalid || data.Rows[2][2] != "shared" || data.Rows[2][3] != "OK" {
		t.Fatal("invalid file or missing instance hid other results")
	}
}

func TestBatchStalledHandshake(t *testing.T) {
	for _, kind := range []string{"redis", "mqtt", "amqp"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("MUXCAT_HOME", t.TempDir())
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := listener.Close(); err != nil {
					t.Error(err)
				}
			})
			addr := listener.Addr().String()
			args := []string{kind, "conn", "add", "slow", "--skip-test"}
			switch kind {
			case "redis":
				host, port, _ := net.SplitHostPort(addr)
				args = append(args, "--host", host, "--port", port)
			case "mqtt":
				args = append(args, "--url", "mqtt://"+addr)
			case "amqp":
				args = append(args, "--url", "amqp://"+addr, "--protocol", "0.9.1")
			}
			localCommand(t, "", args...)
			// Leave the TCP connection in the accept queue without sending a reply.
			started := time.Now()
			data, _ := batchJSON(t, output.CodeTimeout, "--timeout", "150ms")
			if time.Since(started) > 2*time.Second || len(data.Rows) != 1 || data.Rows[0][3] != output.CodeTimeout {
				t.Fatal("handshake exceeded its deadline or returned the wrong status")
			}
		})
	}
}

func TestBatchTimeout(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	localCommand(t, "", "elasticsearch", "conn", "add", "slow", "--url", server.URL, "--timeout", "100ms", "--skip-test")
	data, _ := batchJSON(t, output.CodeTimeout, "--timeout", "5s")
	if len(data.Rows) != 1 || data.Rows[0][3] != output.CodeTimeout || data.Rows[0][4].(float64) >= 4000 {
		t.Fatal("saved timeout must take priority")
	}
}
