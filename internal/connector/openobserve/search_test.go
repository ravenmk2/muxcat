package openobserve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

func TestProjectedSearchOutput(t *testing.T) {
	setupEnv(t)
	const reply = `{"is_partial":true,"trace_id":"example-id","hits":[{"_timestamp":1674213225158123,"first_seen":1674213225158123,"LAST_SEEN":1.674213225158123e15,"counter":9007199254740993},{"counter":0,"empty":"","nullable":null}]}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, reply)
	}))
	defer s.Close()
	(&o2Server{Server: s}).addConn(t, "local")
	const sql = `WITH src AS (SELECT body AS hidden FROM app)
SELECT substring(coalesce(body, ', FROM'), 1, 105) AS resp,
  _timestamp, min(src."_timestamp") AS first_seen, MAX(_timestamp) AS LAST_SEEN,
  counter, empty, nullable FROM src`
	when := time.UnixMicro(1674213225158123).Local().Format("2006-01-02 15:04:05.000000 -07:00")
	lines := []string{
		"_timestamp\tresp\tfirst_seen\tLAST_SEEN\tcounter\tempty\tnullable",
		when + "\tNULL\t" + when + "\t" + when + "\t9007199254740993\tNULL\tNULL",
		"NULL\tNULL\tNULL\tNULL\t0\t\tNULL",
	}
	out, err := runMuxcat(t, "o2", "query", sql, "--output", "tsv")
	if err != nil || strings.TrimSpace(out) != "Warning: OpenObserve returned partial results\n"+strings.Join(lines, "\n") {
		t.Fatalf("tsv: %v\n%s", err, out)
	}
	out, err = runMuxcat(t, "o2", "query", sql, "--output", "table")
	if err != nil || !strings.Contains(out, "resp") || strings.Count(out, "NULL") < 2 {
		t.Fatalf("table: %v\n%s", err, out)
	}
	out, err = runMuxcat(t, "o2", "query", sql, "--json")
	var env struct {
		Data json.RawMessage
		Meta output.Meta
	}
	if err != nil || json.Unmarshal([]byte(out), &env) != nil || !env.Meta.Truncated {
		t.Fatalf("json: %v\n%s", err, out)
	}
	var data bytes.Buffer
	if err := json.Compact(&data, env.Data); err != nil || data.String() != reply {
		t.Fatalf("raw response changed: %s", data.String())
	}
}

func TestTimestampExpressions(t *testing.T) {
	const sql = `select max(_timestamp), min(_timestamp + 1) as n, count(*) as _timestamp,
		cast(x as int) as "a,b", /* ignored, AS z */ log from app`
	hits := []json.RawMessage{json.RawMessage(`{"max(app._timestamp)":1234567,"n":1.674213225158123e15,"_timestamp":2,"log":"ok"}`)}
	cols, rows, err := hitsToTable(hits, projection(sql))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cols, "|") != "_timestamp|max(app._timestamp)|n|a,b|log" ||
		rows[0][0] != int64(2) || rows[0][2] != int64(1674213225158123) ||
		!strings.Contains(fmt.Sprint(rows[0][1]), ".234567 ") {
		t.Fatalf("cols=%v rows=%v", cols, rows)
	}
	cols, rows, err = hitsToTable([]json.RawMessage{json.RawMessage(`{}`)}, projection("SELECT min(_timestamp) FROM app"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cols, "|") != "min(_timestamp)" || rows[0][0] != nil {
		t.Fatalf("missing aggregate column: cols=%v rows=%v", cols, rows)
	}
}

func TestSearchDataIntegrity(t *testing.T) {
	setupEnv(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/default/app/_values":
			_, _ = fmt.Fprint(w, `{"hits":[{"field":"code","values":[{"zo_sql_key":[9007199254740993],"zo_sql_num":18446744073709551615}]}]}`)
		case "/api/default/app/_around":
			_, _ = fmt.Fprint(w, `{"hits":[{"empty":""},{"late":1234567890.123456789}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"hits":[{"a":1,"a":2},null]}`)
		}
	}))
	defer s.Close()
	(&o2Server{Server: s}).addConn(t, "local")
	out, err := runMuxcat(t, "o2", "query", "values", "app", "--fields", "code", "--output", "tsv")
	if err != nil || out != "field\tvalue\tcount\ncode\t[9007199254740993]\t18446744073709551615\n" {
		t.Fatalf("values: %q, %v", out, err)
	}
	out, err = runMuxcat(t, "o2", "query", "around", "app", "--key", "42", "--output", "tsv")
	if err != nil || out != "empty\tlate\n\tNULL\nNULL\t1234567890.123456789\n" {
		t.Fatalf("around: %q, %v", out, err)
	}
	for _, args := range [][]string{{"o2", "query", "SELECT * FROM app"}, {"o2", "query", "around", "app", "--key", "42"}} {
		env := runJSON(t, append(args, "--limit", "1")...)
		if env["meta"].(map[string]any)["truncated"] == true || len(env["data"].(map[string]any)["hits"].([]any)) != 2 {
			t.Fatalf("raw response was truncated or marked incomplete: %v", env)
		}
	}
	if _, err := runMuxcat(t, "o2", "query", "SELECT * FROM app"); err == nil || output.ToError(err).Code != output.CodeQueryError {
		t.Fatalf("duplicate columns were overwritten: %v", err)
	}
	if _, _, err := hitsToTable([]json.RawMessage{json.RawMessage("null")}, nil); err == nil {
		t.Fatal("non-object hit disappeared")
	}
}

func TestSearchStdinAndMicrosecondWindow(t *testing.T) {
	setupEnv(t)
	s := newO2Server(t)
	s.addConn(t, "local")
	const sql = "SELECT * FROM app"
	if _, err := runMuxcatIn(t, sql, "o2", "query", "--sql-file", "-", "--timeout", "1500ms"); err != nil {
		t.Fatal(err)
	}
	body := s.lastSearchBody()
	if body["query"].(map[string]any)["sql"] != sql || body["timeout"] != float64(2) {
		t.Fatalf("incorrect request: %v", body)
	}
	_, err := runMuxcat(t, "o2", "query", sql, "--start-time", "2026-01-01T00:00:00.0000001Z", "--end-time", "2026-01-01T00:00:00.0000009Z")
	if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatalf("accepted empty microsecond window: %v", err)
	}
}

func TestIngestValidatesEveryObjectBeforeSending(t *testing.T) {
	setupEnv(t)
	s := newO2Server(t)
	s.addConn(t, "local")
	for _, tc := range []struct{ format, body string }{
		{"json", "null"}, {"json", "[]"}, {"json", `[{},null]`}, {"json", `[1]`}, {"json", "[{\"msg\":\"\xff\"}]"},
		{"multi", "\n{}\n[]"}, {"multi", "null"}, {"multi", "42"},
	} {
		_, err := runMuxcatIn(t, tc.body, "o2", "ingest", "logs", "app", "--format", tc.format)
		if err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
			t.Fatalf("accepted %q: %v", tc.body, err)
		}
	}
	if path, _ := s.lastIngest(); path != "" {
		t.Fatal("sent invalid records")
	}
}

func TestSearchRetryDiagnostics(t *testing.T) {
	for _, scenario := range []string{"recover", "disconnect", "status", "short body", "invalid JSON", "partial header", "raw POST"} {
		t.Run(scenario, func(t *testing.T) {
			setupEnv(t)
			var attempts atomic.Int32
			bodies := make(chan string, 4)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				bodies <- string(body)
				n := attempts.Add(1)
				if scenario == "recover" && n == 1 || scenario == "disconnect" || scenario == "raw POST" || scenario == "partial header" {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					if scenario == "partial header" {
						_, _ = fmt.Fprint(conn, "HTTP/1.1 200")
					}
					_ = conn.Close()
					return
				}
				w.Header().Set("X-Request-Id", "example-request")
				switch scenario {
				case "recover":
					_, _ = fmt.Fprint(w, `{"hits":[],"trace_id":"example-trace"}`)
				case "status":
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = fmt.Fprint(w, `{"message":"rejected s3cret","trace_id":"example-trace"}`)
				case "short body":
					w.Header().Set("Content-Length", "100")
					_, _ = fmt.Fprint(w, "{")
				case "invalid JSON":
					_, _ = fmt.Fprint(w, "{")
				}
			}))
			defer s.Close()
			(&o2Server{Server: s}).addConn(t, "local", "--password", "s3cret")
			root := cli.NewRoot("test")
			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs([]string{"o2", "query", "SELECT * FROM app", "--start-time", "1000000", "--end-time", "2000000", "--json"})
			if scenario == "recover" {
				root.SetArgs([]string{"o2", "query", "SELECT * FROM app", "--last", "7d", "--json"})
			}
			if scenario == "raw POST" {
				root.SetArgs([]string{"o2", "request", "POST", "/api/default/_search"})
			}
			err := root.Execute()
			wantAttempts := int32(1)
			if scenario == "recover" || scenario == "disconnect" {
				wantAttempts = 2
			}
			if attempts.Load() != wantAttempts {
				t.Fatalf("attempts=%d, want %d", attempts.Load(), wantAttempts)
			}
			firstBody := <-bodies
			if wantAttempts == 2 && firstBody != <-bodies {
				t.Fatal("retry changed request body")
			}
			if scenario == "raw POST" {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			diagnostic := stderr.String()
			if scenario == "recover" {
				if err != nil || !json.Valid(stdout.Bytes()) || !strings.Contains(diagnostic, "succeeded after retry") {
					t.Fatalf("retry: %v, stdout=%s stderr=%s", err, stdout.String(), diagnostic)
				}
			} else {
				if err == nil {
					t.Fatal("expected error")
				}
				e := output.ToError(err)
				if e.Meta.Connection != "local" || e.Meta.Connector != "openobserve" {
					t.Fatalf("error meta: %+v", e.Meta)
				}
				diagnostic = e.Message + " " + e.Hint
			}
			var request struct {
				Query struct {
					Start int64 `json:"start_time"`
					End   int64 `json:"end_time"`
				}
			}
			if err := json.Unmarshal([]byte(firstBody), &request); err != nil {
				t.Fatal(err)
			}
			start := time.UnixMicro(request.Query.Start).UTC()
			end := time.UnixMicro(request.Query.End).UTC()
			if scenario == "recover" && end.Sub(start) != 7*24*time.Hour {
				t.Fatalf("unexpected 7d window: %s to %s", start, end)
			}
			for _, want := range []string{`connection="local"`, "start_time=" + start.Format(time.RFC3339Nano), "end_time=" + end.Format(time.RFC3339Nano), "elapsed_ms=", fmt.Sprintf("retries=%d", wantAttempts-1)} {
				if !strings.Contains(diagnostic, want) {
					t.Errorf("missing %q in %q", want, diagnostic)
				}
			}
			if strings.Contains(diagnostic, "s3cret") || strings.Contains(diagnostic, "SELECT") {
				t.Fatal("diagnostic included the password or SQL")
			}
			if scenario != "disconnect" && scenario != "partial header" && !strings.Contains(diagnostic, "request_id=example-request") {
				t.Fatalf("missing request ID: %s", diagnostic)
			}
			if (scenario == "recover" || scenario == "status") && !strings.Contains(diagnostic, "trace_id=example-trace") {
				t.Fatalf("missing trace ID: %s", diagnostic)
			}
		})
	}
}
