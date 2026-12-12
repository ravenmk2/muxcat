package sqlite

import (
	"strings"
	"testing"
)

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
