package sqlite

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestBlobExpressionsAndMixedStorageClasses(t *testing.T) {
	addConn(t, "demo", setupEnv(t))
	// The same result column can contain both BLOB and TEXT values.
	sql := `SELECT substr(X'0080FF', 2) AS value
UNION ALL SELECT CAST('ok' AS BLOB)
UNION ALL SELECT 'ok'
UNION ALL SELECT X''
UNION ALL SELECT ''
UNION ALL SELECT NULL`
	var env struct {
		Data struct {
			Rows [][]any `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(queryOK(t, sql, "--json")), &env); err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"0x80FF"}, {"0x6F6B"}, {"ok"}, {"0x"}, {""}, {nil}}
	if !reflect.DeepEqual(env.Data.Rows, want) {
		t.Fatalf("unexpected JSON values: %q", env.Data.Rows)
	}
	if got := queryOK(t, sql, "--stream", "jsonl"); got != "[\"0x80FF\"]\n[\"0x6F6B\"]\n[\"ok\"]\n[\"0x\"]\n[\"\"]\n[null]\n" {
		t.Fatalf("unexpected JSONL values: %q", got)
	}
	for _, flag := range []string{"--output", "--stream"} {
		if got := queryOK(t, sql, flag, "tsv"); got != "value\n0x80FF\n0x6F6B\nok\n0x\n\"\"\nNULL\n" {
			t.Fatalf("%s tsv: %q", flag, got)
		}
	}
	for _, mode := range []string{"plain", "table"} {
		got := queryOK(t, sql, "--output", mode)
		if !strings.Contains(got, "0x80FF") || !strings.Contains(got, "0x6F6B") {
			t.Fatalf("%s lost binary values: %q", mode, got)
		}
	}
}

func TestStreamAndPreflight(t *testing.T) {
	path := setupEnv(t)
	addConn(t, "demo", path)
	queryOK(t, "CREATE TABLE example (id INTEGER, data BLOB)")
	for _, opts := range [][]string{{"--output", "typo"}, {"--limit", "-1"}, {"--timeout", "0s"}, {"--stream", "jsonl"}, {"--stream", "invalid"}} {
		if _, err := runMuxcat(t, append([]string{"sqlite", "query", "INSERT INTO example VALUES (3,NULL)"}, opts...)...); err == nil {
			t.Fatalf("accepted invalid flags: %v", opts)
		}
	}
	queryOK(t, "INSERT INTO example VALUES (1,X'FF'),(2,NULL)")
	sql := "SELECT id,data FROM example ORDER BY id"
	if got := queryOK(t, sql, "--stream", "jsonl", "--limit", "0"); got != "[1,\"0xFF\"]\n[2,null]\n" {
		t.Fatalf("jsonl %q", got)
	}
	if got := queryOK(t, sql, "--stream", "tsv", "--limit", "1"); got != "id\tdata\n1\t0xFF\n" {
		t.Fatalf("tsv %q", got)
	}
	if got := queryOK(t, sql, "--json", "--limit", "1"); !strings.Contains(got, `"truncated": true`) {
		t.Fatal("missing truncation flag")
	}
	if _, err := runMuxcat(t, "sqlite", "query", sql, "--stream", "jsonl", "--json"); err == nil {
		t.Fatal("accepted conflicting formats")
	}
}

func TestJSONExceptionalSQLValues(t *testing.T) {
	addConn(t, "demo", setupEnv(t))
	const sql = "SELECT CAST(X'61FF' AS TEXT), 1e999, -1e999, 1.25"
	want := []any{"0x61FF", "+Inf", "-Inf", 1.25}
	var env struct {
		Data struct{ Rows [][]any }
	}
	if err := json.Unmarshal([]byte(queryOK(t, sql, "--json")), &env); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.Data.Rows, [][]any{want}) {
		t.Fatalf("JSON rows = %#v", env.Data.Rows)
	}
	var row []any
	if err := json.Unmarshal([]byte(queryOK(t, sql, "--stream", "jsonl")), &row); err != nil || !reflect.DeepEqual(row, want) {
		t.Fatalf("JSONL row = %#v, err = %v", row, err)
	}
}
