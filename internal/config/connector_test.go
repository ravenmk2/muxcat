package config

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"

	"github.com/ravenmk2/muxcat/internal/output"
)

func testStore() Store[string, string] {
	return Store[string, string]{
		File: "test.json", InstanceOf: func(c string) string { return c },
		NotFound: func(name string) *output.Error { return output.NewError(output.CodeConnNotFound, name, "") },
	}
}

func TestConcurrentAdd(t *testing.T) {
	store := testStore()
	if name := os.Getenv("MUXCAT_TEST_CHILD_NAME"); name != "" {
		if err := store.CheckAdd(name); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Add(name, "example.com", name, false); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv(DirEnv, t.TempDir())
	const count = 8
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConcurrentAdd$")
			cmd.Env = append(os.Environ(), fmt.Sprintf("MUXCAT_TEST_CHILD_NAME=demo%d", i))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v: %s", err, out)
			}
		})
	}
	wg.Wait()
	cfg, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Connections) != count || len(cfg.Instances) != count || cfg.DefaultConnection == "" {
		t.Fatalf("lost updates: %d connections, %d instances", len(cfg.Connections), len(cfg.Instances))
	}
}

func TestStaleRemoval(t *testing.T) {
	t.Setenv(DirEnv, t.TempDir())
	s := testStore()
	old, err := s.Add("demo", "example.com", "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("demo", old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("demo", "127.0.0.1", "demo", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("demo", old); err == nil {
		t.Fatal("removed a replacement connection")
	}
	cfg, err := s.Load()
	if err != nil || cfg.Instances["demo"] != "127.0.0.1" {
		t.Fatal("replacement was lost")
	}
}
