package secret

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// Credentials visits only encrypted fields. In EMQX apiKey is the public
// identifier paired with apiSecret. Redis also has legacy instance passwords.
func Credentials(file string, doc config.Doc, visit func(map[string]any, string, string) error) error {
	for _, section := range []string{"connections", "instances"} {
		if section == "instances" && file != "redis.json" {
			continue
		}
		entries, _ := doc[section].(map[string]any)
		for _, entry := range entries {
			fields, _ := entry.(map[string]any)
			for _, field := range []string{"password", "token", "apiSecret", "apiKey"} {
				if field == "apiKey" && file != "elasticsearch.json" {
					continue
				}
				if blob, _ := fields[field].(string); blob != "" {
					if err := visit(fields, field, blob); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// Rotate exports a new file-backed home. The source is read-only. Stage all
// documents in memory and verify every replacement before creating anything.
func Rotate(dest string, files []string) (int, error) {
	if !filepath.IsLocal(filepath.Base(dest)) || filepath.Base(dest) == "." {
		return 0, output.NewError(output.CodeConfigInvalid, "invalid destination directory", "choose a new directory")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return 0, output.NewError(output.CodeConfigInvalid, "destination must be a new directory", "choose a path that does not exist")
	}
	main, err := config.LoadValidatedMain()
	if err != nil {
		return 0, err
	}
	old, _, err := MasterKey()
	if err != nil {
		return 0, err
	}
	defer clear(old)
	next := make([]byte, KeySize)
	rand.Read(next)
	defer clear(next)
	docs := map[string]config.Doc{}
	for _, file := range files {
		if !filepath.IsLocal(file) || file != filepath.Base(file) || file == config.MainFile || file == "key" {
			return 0, output.NewError(output.CodeConfigInvalid, "invalid connector file", "")
		}
		doc, err := config.Inspect(file)
		if err != nil {
			return 0, err
		}
		if doc != nil {
			docs[file] = doc
		}
	}
	// Check for concurrent edits without creating lock files in the source.
	latest, err := config.LoadValidatedMain()
	if err != nil {
		return 0, err
	}
	if !reflect.DeepEqual(main, latest) {
		return 0, changedDuringExport()
	}
	for _, file := range files {
		doc, err := config.Inspect(file)
		if err != nil {
			return 0, err
		}
		if !reflect.DeepEqual(doc, docs[file]) {
			return 0, changedDuringExport()
		}
	}
	count := 0
	for file, doc := range docs {
		err := Credentials(file, doc, func(fields map[string]any, field, blob string) error {
			plain, err := Decrypt(old, blob)
			if err != nil {
				return err
			}
			defer clear(plain)
			replacement, err := Encrypt(next, plain)
			if err != nil {
				return err
			}
			check, err := Decrypt(next, replacement)
			defer clear(check)
			if err != nil || !bytes.Equal(plain, check) {
				return output.NewError(output.CodeConfigInvalid, "rotated credential verification failed", "")
			}
			fields[field] = replacement
			count++
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	config.Set(main, sourcePath, string(SourceFile))
	docs[config.MainFile] = main
	if err := writeExport(dest, docs, next); err != nil {
		return 0, err
	}
	return count, nil
}

func changedDuringExport() error {
	return output.NewError(output.CodeConfigInvalid, "configuration changed during export", "retry after other configuration changes finish")
}

func writeExport(dest string, docs map[string]config.Doc, key []byte) error {
	failed := output.NewError(output.CodeConfigInvalid, "cannot create the rotated configuration", "check the parent directory and use a new path")
	if err := os.Mkdir(dest, 0o700); err != nil {
		return failed
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		_ = os.Remove(dest)
		return failed
	}
	var created []string
	complete := false
	defer func() {
		if !complete {
			for _, name := range created {
				_ = root.Remove(name)
			}
		}
		_ = root.Close()
		if !complete {
			_ = os.Remove(dest)
		}
	}()
	write := func(name string, data []byte) error {
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return failed
		}
		created = append(created, name)
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err != nil || closeErr != nil {
			return failed
		}
		return nil
	}
	if err := write("key", key); err != nil {
		return err
	}
	for name, doc := range docs {
		if name == config.MainFile {
			continue
		}
		data, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return failed
		}
		if err := write(name, append(data, '\n')); err != nil {
			return err
		}
	}
	// Publish the source selection last.
	data, err := json.MarshalIndent(docs[config.MainFile], "", "  ")
	if err != nil {
		return failed
	}
	if err := write(config.MainFile, append(data, '\n')); err != nil {
		return err
	}
	complete = true
	return nil
}
