package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

// Exercise each connector's normal command tree, including the per-client
// authentication and number conversion paths, with an exact integer boundary.
func TestHTTPReadPrecisionAndDiagnostics(t *testing.T) {
	const number = "9007199254740993"
	for _, tc := range []struct {
		name       string
		args, conn []string
		body       string
	}{
		{"es", []string{"search", "logs"}, nil, `{"hits":{"hits":[{"_source":{"n":9007199254740993}}]}}`},
		{"jenkins", []string{"queue", "ls"}, nil, `{"items":[{"id":9007199254740993}]}`},
		{"rabbitmq", []string{"overview"}, nil, `{"queue_totals":{"messages":9007199254740993}}`},
		{"emqx", []string{"metric", "ls"}, []string{"--api-key", "guest", "--api-secret", "s3cret"}, `[{"node":"example","n":9007199254740993}]`},
		{"nacos", []string{"namespace", "ls"}, []string{"--version", "2"}, `{"code":200,"message":"ok","data":[{"quota":9007199254740993}]}`},
		{"o2", []string{"query", "values", "example", "--fields", "n"}, nil, `{"hits":[{"field":"n","values":[{"zo_sql_key":9007199254740993}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MUXCAT_HOME", t.TempDir())
			localCommand(t, "", "config", "key", "init", "--source=file")
			var state atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch state.Load() {
				case 1:
					state.Store(0)
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				case 2:
					w.Header().Set("X-Request-Id", "example-request")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{"message":"service error"}`)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer s.Close()
			localCommand(t, "", append([]string{tc.name, "conn", "add", "local", "--skip-test", "--url", s.URL}, tc.conn...)...)
			args := append([]string{tc.name}, tc.args...)
			for _, mode := range []string{"tsv", "json"} {
				out := localCommand(t, "", append(args, "--output", mode)...)
				if !strings.Contains(out, number) || mode == "json" && !json.Valid([]byte(out)) {
					t.Fatalf("%s output: %s", mode, out)
				}
			}
			state.Store(1)
			out := localCommand(t, "", args...)
			if !strings.Contains(out, "succeeded after retry") || !strings.Contains(out, "retries=1") {
				t.Fatal(out)
			}
			state.Store(2)
			root := cli.NewRoot("test")
			root.SetArgs(args)
			err := root.Execute()
			if err == nil {
				t.Fatal("expected HTTP error")
			}
			e := output.ToError(err)
			if e.Meta.Connection != "local" || e.Meta.Connector == "" || !strings.Contains(e.Message, "request_id=example-request") || !strings.Contains(e.Message, "retries=0") {
				t.Fatalf("unexpected diagnostics: %+v", e)
			}
		})
	}
}

func TestRabbitMQExactQueueArgument(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	request := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		request <- string(body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	localCommand(t, "", "rabbitmq", "conn", "add", "local", "--skip-test", "--url", srv.URL)
	localCommand(t, "", "rabbitmq", "queue", "declare", "example", "--args", `{"x-max-length-bytes":9007199254740993}`)
	if body := <-request; !strings.Contains(body, `"x-max-length-bytes":9007199254740993`) {
		t.Fatal(body)
	}
}

func TestRawHTTPBinaryRoundTrip(t *testing.T) {
	t.Setenv("MUXCAT_HOME", t.TempDir())
	raw := []byte{0xff, 0, 0x80}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, raw) {
			t.Error("request body differs from supplied input")
		}
		w.Header().Set("Set-Cookie", "s3cret")
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(body)
	}))
	defer server.Close()
	for _, name := range []string{"es", "o2", "jenkins", "rabbitmq"} {
		t.Run(name, func(t *testing.T) {
			localCommand(t, "", name, "conn", "add", "local", "--skip-test", "--url", server.URL)
			root := cli.NewRoot("test")
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetIn(bytes.NewReader(raw))
			root.SetArgs([]string{name, "request", "GET", "/echo", "--file", "-", "--json"})
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			var env struct {
				Data struct {
					Body     []byte
					Encoding string `json:"body_encoding"`
				}
			}
			if err := json.Unmarshal(out.Bytes(), &env); err != nil || !bytes.Equal(env.Data.Body, raw) ||
				env.Data.Encoding != "base64" || strings.Contains(out.String(), "s3cret") {
				t.Fatal("binary response or credential masking mismatch")
			}
		})
	}
}
