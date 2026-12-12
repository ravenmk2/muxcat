package secret

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ravenmk2/muxcat/internal/config"
)

func TestRotateSources(t *testing.T) {
	for _, src := range []Source{SourceEnv, SourceKeyring} {
		t.Run(string(src), func(t *testing.T) {
			isolatedHome(t)
			old := testKey(t)
			encoded := base64.StdEncoding.EncodeToString(old)
			if src == SourceKeyring {
				keyringGet = func(_, _ string) (string, error) { return encoded, nil }
			} else {
				t.Setenv(envKey, encoded)
			}
			if _, err := InitKey(src); err != nil {
				t.Fatal(err)
			}
			blob, err := Encrypt(old, []byte("s3cret"))
			if err != nil {
				t.Fatal(err)
			}
			files := []string{"redis.json", "jenkins.json", "elasticsearch.json", "emqx.json"}
			fields := []string{"password", "token", "apiKey", "apiSecret"}
			for i, file := range files {
				entry := map[string]any{"instance": "guest", fields[i]: blob}
				doc := config.Doc{"version": 1, "connections": map[string]any{"guest": entry}}
				if file == "redis.json" {
					doc["instances"] = map[string]any{"guest": map[string]any{"host": "127.0.0.1", "password": blob}}
				}
				if file == "emqx.json" {
					entry["apiKey"] = "guest"
				}
				if err := config.Save(file, doc); err != nil {
					t.Fatal(err)
				}
			}
			dest := filepath.Join(t.TempDir(), "new")
			n, err := Rotate(dest, files)
			if err != nil || n != 5 {
				t.Fatalf("rotation: %d, %v", n, err)
			}
			if key, current, err := MasterKey(); err != nil || !bytes.Equal(old, key) || current != src {
				t.Fatal("original source changed")
			}
			t.Setenv(config.DirEnv, dest)
			key, current, err := MasterKey()
			if err != nil || bytes.Equal(key, old) || current != SourceFile {
				t.Fatal("unexpected rotated key")
			}
			for i, file := range files {
				doc, err := config.Inspect(file)
				if err != nil {
					t.Fatal(err)
				}
				v, _ := config.Get(doc, "connections.guest."+fields[i])
				plain, err := Decrypt(key, v.(string))
				if err != nil || string(plain) != "s3cret" {
					t.Fatal("incorrect rotated credential")
				}
				if file == "emqx.json" {
					if public, _ := config.Get(doc, "connections.guest.apiKey"); public != "guest" {
						t.Fatal("public identifier changed")
					}
				}
				if file == "redis.json" {
					v, _ := config.Get(doc, "instances.guest.password")
					if _, err := Decrypt(key, v.(string)); err != nil {
						t.Fatal("legacy password not rotated")
					}
				}
			}
			if runtime.GOOS != "windows" {
				for _, name := range append(files, "config.json", "key", ".") {
					info, err := os.Stat(filepath.Join(dest, name))
					if err != nil || info.Mode().Perm()&0o077 != 0 {
						t.Fatal("unsafe export permissions")
					}
				}
			}
		})
	}
}
