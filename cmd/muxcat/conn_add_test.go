package main

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector"
)

// Drop every handshake so the test exercises the real connector clients
// without requiring a running backend or relying on an unused port.
func TestConnAddRequiresSuccessfulProbe(t *testing.T) {
	for _, kind := range connector.Names() {
		if kind == "sqlite" {
			continue // Covered by TestConnAddChecksFileBeforeSaving.
		}
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("MUXCAT_HOME", home)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := listener.Close(); err != nil {
					t.Error(err)
				}
			})
			var attempts atomic.Int32
			go func() {
				for {
					c, err := listener.Accept()
					if err != nil {
						return
					}
					attempts.Add(1)
					_ = c.Close()
				}
			}()
			addr := listener.Addr().String()
			args := []string{kind, "conn", "add", "local", "--timeout", "500ms", "--set-default"}
			switch kind {
			case "mysql", "postgres", "mongodb", "redis":
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					t.Fatal(err)
				}
				args = append(args, "--host", host, "--port", port)
			case "amqp", "mqtt":
				args = append(args, "--url", kind+"://"+addr)
			case "etcd":
				args = append(args, "--endpoints", addr)
			default:
				args = append(args, "--url", "http://"+addr)
				if kind == "emqx" {
					localCommand(t, "", "config", "key", "init", "--source=file")
					args = append(args, "--username", "guest", "--password", "s3cret")
				}
			}
			root := cli.NewRoot("test")
			root.SetArgs(args)
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			if err := root.Execute(); err == nil || attempts.Load() == 0 {
				t.Fatal("expected a failed handshake")
			}
			path := filepath.Join(home, kind+".json")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("failed add wrote a config file")
			}
			localCommand(t, "", append(args, "--skip-test")...)
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
			before := attempts.Load()
			root = cli.NewRoot("test")
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			root.SetArgs([]string{"conn", "test", "--connector", kind})
			if err := root.Execute(); err == nil || attempts.Load() <= before {
				t.Fatal("batch test did not attempt a real handshake")
			}
		})
	}
}
