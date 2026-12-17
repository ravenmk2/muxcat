package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ravenmk2/muxcat/internal/output"
)

func TestLoginErrorOmitsBody(t *testing.T) {
	for _, kind := range []string{"nacos", "emqx"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("MUXCAT_HOME", t.TempDir())
			localCommand(t, "", "config", "key", "init", "--source=file")
			for _, tc := range []struct {
				status     int
				body, code string
			}{
				{200, `{"token":"s3cret","version":5,"accessToken":"s3cret","tokenTtl":"invalid"}`, output.CodeQueryError},
				{403, `{"message":"s3cret"}`, output.CodeAuthFailed},
				{500, "s3cret", output.CodeQueryError},
			} {
				name := fmt.Sprint(tc.status)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.body)
				}))
				t.Cleanup(server.Close)
				args := []string{kind, "conn", "add", name, "--skip-test", "--url", server.URL, "--username", "guest", "--password", "topsecret"}
				if kind == "nacos" {
					args = append(args, "--version", "3")
				}
				localCommand(t, "", args...)
				localCommand(t, tc.code, kind, "conn", "test", name, "--json")
			}
		})
	}
}

func TestRedisExecConfigRedaction(t *testing.T) {
	for _, protocol := range []string{"RESP2", "RESP3"} {
		t.Run(protocol, func(t *testing.T) {
			t.Setenv("MUXCAT_HOME", t.TempDir())
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					go serveConfigReply(conn, protocol)
				}
			}()
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			localCommand(t, "", "redis", "conn", "add", "local", "--skip-test", "--host", "127.0.0.1", "--port", port, "--readonly")
			for _, mode := range []string{"plain", "json", "tsv", "table"} {
				out := localCommand(t, "", "redis", "exec", "--output", mode, "cOnFiG", "gEt", "*")
				if strings.Count(out, "***") != 1 || !strings.Contains(out, "masterauth") || !strings.Contains(out, "6379") {
					t.Fatal("expected one masked value, an empty credential and an unchanged port")
				}
			}
		})
	}
}

// The test client sends single-line bulk strings for HELLO, CLIENT, PING and CONFIG.
func serveConfigReply(conn net.Conn, protocol string) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	in := bufio.NewScanner(conn)
	for in.Scan() {
		var n int
		if _, err := fmt.Sscanf(in.Text(), "*%d", &n); err != nil {
			return
		}
		var cmd string
		for i := 0; i < n; i++ {
			if !in.Scan() || !strings.HasPrefix(in.Text(), "$") {
				return
			}
			if !in.Scan() {
				return
			}
			if i == 0 {
				cmd = strings.ToUpper(in.Text())
			}
		}
		reply := "+OK\r\n"
		switch cmd {
		case "HELLO":
			reply = "%1\r\n+proto\r\n:3\r\n"
			if protocol == "RESP2" {
				reply = "-ERR unknown command 'hello'\r\n"
			}
		case "PING":
			reply = "+PONG\r\n"
		case "CONFIG":
			reply = "%3\r\n"
			if protocol == "RESP2" {
				reply = "*6\r\n"
			}
			reply += "+requirepass\r\n+s3cret\r\n+masterauth\r\n$0\r\n\r\n+port\r\n+6379\r\n"
		}
		if _, err := fmt.Fprint(conn, reply); err != nil {
			return
		}
	}
}
