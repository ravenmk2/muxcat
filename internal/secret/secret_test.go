package secret

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// Isolate the config and fail if a file/env operation reaches the keyring.
func isolatedHome(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "muxcat")
	t.Setenv(config.DirEnv, dir)
	origGet, origSet := keyringGet, keyringSet
	keyringGet = func(_, _ string) (string, error) { t.Fatal("unexpected keyring read"); return "", nil }
	keyringSet = func(_, _, _ string) error { t.Fatal("unexpected keyring write"); return nil }
	t.Cleanup(func() { keyringGet, keyringSet = origGet, origSet })
	return dir
}

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := testKey(t)
	blob, err := Encrypt(key, []byte("s3cret-password"))
	if err != nil {
		t.Fatalf("Encrypt() error: %v", err)
	}
	if !strings.HasPrefix(blob, Prefix) {
		t.Fatalf("cipher text %q missing %q prefix", blob, Prefix)
	}
	plain, err := Decrypt(key, blob)
	if err != nil {
		t.Fatalf("Decrypt() error: %v", err)
	}
	if string(plain) != "s3cret-password" {
		t.Fatalf("Decrypt() = %q, want %q", plain, "s3cret-password")
	}
}

func TestEncryptRandomNonce(t *testing.T) {
	key := testKey(t)
	a, _ := Encrypt(key, []byte("same"))
	b, _ := Encrypt(key, []byte("same"))
	if a == b {
		t.Fatal("two Encrypt calls on same plaintext should differ (random nonce)")
	}
}

func TestDecryptBadInput(t *testing.T) {
	key := testKey(t)
	if _, err := Decrypt(key, "not-a-muxcat-blob"); err == nil {
		t.Fatal("Decrypt() should reject blob without enc:v1: prefix")
	}
	if _, err := Decrypt(key, Prefix+"!!!not-base64!!!"); err == nil {
		t.Fatal("Decrypt() should reject invalid base64")
	}
	wrong := testKey(t)
	blob, _ := Encrypt(key, []byte("x"))
	if _, err := Decrypt(wrong, blob); err == nil {
		t.Fatal("Decrypt() with wrong key should fail")
	}
}

func TestImplicitEnv(t *testing.T) {
	dir := isolatedHome(t)
	key := testKey(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(key))
	got, src, err := MasterKey()
	if err != nil || src != SourceEnv || !bytes.Equal(got, key) {
		t.Fatal("implicit env resolution failed", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("implicit resolution should leave a fresh home untouched")
	}
}

func TestFileKeyLifecycle(t *testing.T) {
	dir := isolatedHome(t)
	if _, err := InitKey(SourceFile); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "key")
	original, err := os.ReadFile(path)
	if err != nil || len(original) != KeySize {
		t.Fatal("expected 32 raw bytes in key file", err)
	}
	if runtime.GOOS == "linux" {
		for path, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("incorrect permissions on %s, want %o", path, want)
			}
		}
	}
	blob, err := Encrypt(original, []byte("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	other := testKey(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(other))
	check := func(source Source, want []byte) {
		t.Helper()
		key, src, err := MasterKey()
		if err != nil || src != source || !bytes.Equal(key, want) {
			t.Fatal("unexpected key or source", err)
		}
	}
	check(SourceFile, original)
	for _, src := range []Source{SourceNone, SourceFile} {
		if selected, err := InitKey(src); err != nil || selected != SourceFile {
			t.Fatal("repeat init failed", err)
		}
	}
	if _, err := InitKey(SourceEnv); err == nil || !strings.Contains(output.ToError(err).Hint, "unset-source") {
		t.Fatal("direct source switch should require unset-source")
	}
	if err := UnsetSource(); err != nil {
		t.Fatal(err)
	}
	check(SourceEnv, other)
	if _, err := InitKey(SourceFile); err != nil {
		t.Fatal(err)
	}
	check(SourceFile, original)
	key, _, err := MasterKey()
	plain, decErr := Decrypt(key, blob)
	if err != nil || decErr != nil || string(plain) != "s3cret" {
		t.Fatal("old ciphertext unreadable after reselecting file")
	}
}

func TestDanglingConfigDoesNotSelectEnv(t *testing.T) {
	dir := isolatedHome(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(testKey(t)))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing.json", filepath.Join(dir, config.MainFile)); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation unavailable")
		}
		t.Fatal(err)
	}
	if _, _, err := MasterKey(); err == nil || output.ToError(err).Code != output.CodeConfigInvalid {
		t.Fatal("unreadable config target must prevent implicit env use")
	}
}

func TestFileRawBytesAndFailures(t *testing.T) {
	dir := isolatedHome(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(testKey(t)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "key")
	raw := append(bytes.Repeat([]byte{0, 0xff}, 15), ' ', '\n')
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InitKey(SourceFile); err != nil {
		t.Fatal(err)
	}
	got, _, err := MasterKey()
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatal("file bytes must be preserved exactly")
	}
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		if _, src, err := MasterKey(); err == nil || src != SourceFile {
			t.Fatal("unreadable file must fail without fallback")
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, size := range []int{0, 31, 33, 44} {
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InitKey(SourceFile); err == nil {
			t.Fatal("init accepted an invalid key file")
		}
		if _, src, err := MasterKey(); err == nil || src != SourceFile {
			t.Fatal("invalid file must fail without fallback")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := MasterKey(); err == nil {
		t.Fatal("missing file must fail without fallback")
	}
	if _, err := InitKey(SourceNone); err == nil {
		t.Fatal("repeat init should not replace a lost key")
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := MasterKey(); err == nil {
		t.Fatal("directory must not be accepted as a key file")
	}
}

func TestKeyringLifecycle(t *testing.T) {
	isolatedHome(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(testKey(t)))
	var stored string
	var writes int
	keyringGet = func(service, entry string) (string, error) {
		if service != "muxcat" || entry != "master-key" {
			t.Fatal("wrong keyring entry")
		}
		if stored == "" {
			return "", keyring.ErrNotFound
		}
		return stored, nil
	}
	keyringSet = func(service, entry, value string) error {
		if service != "muxcat" || entry != "master-key" {
			t.Fatal("wrong keyring entry")
		}
		stored = value
		writes++
		return nil
	}
	if _, err := InitKey(SourceKeyring); err != nil {
		t.Fatal(err)
	}
	original, err := base64.StdEncoding.DecodeString(stored)
	if err != nil || len(original) != KeySize {
		t.Fatal("invalid generated keyring entry")
	}
	if err := UnsetSource(); err != nil {
		t.Fatal(err)
	}
	for _, src := range []Source{SourceKeyring, SourceNone} {
		if _, err := InitKey(src); err != nil {
			t.Fatal(err)
		}
		if got, src, err := MasterKey(); err != nil || src != SourceKeyring || !bytes.Equal(got, original) {
			t.Fatal("keyring resolution failed")
		}
	}
	st, err := Probe()
	if err != nil || st["keychain_available"] != true || st["keychain_has_key"] != true || st["env_valid"] != nil {
		t.Fatal("incorrect keyring diagnostics")
	}
	for _, invalid := range []string{"", "s3cret", base64.StdEncoding.EncodeToString([]byte("short"))} {
		stored = invalid
		if _, src, err := MasterKey(); err == nil || src != SourceKeyring {
			t.Fatal("unusable keyring must fail without fallback")
		}
	}
	keyringGet = func(_, _ string) (string, error) { return "", errors.New("topsecret") }
	st, err = Probe()
	if err == nil || st["source"] != "keyring" || st["keychain_available"] != false || st["env_valid"] != nil {
		t.Fatal("unavailable keyring should report failure without using env")
	}
	if writes != 1 {
		t.Fatal("existing keyring entry was overwritten")
	}
}

func TestKeyringUnavailable(t *testing.T) {
	dir := isolatedHome(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(testKey(t)))
	for _, readErr := range []error{errors.New("topsecret"), keyring.ErrNotFound} {
		keyringGet = func(_, _ string) (string, error) { return "", readErr }
		keyringSet = func(_, _, _ string) error { return errors.New("topsecret") }
		_, err := InitKey(SourceKeyring)
		if err == nil || output.ToError(err).Code != output.CodeKeyUnavailable || strings.Contains(err.Error(), "topsecret") {
			t.Fatal("expected sanitized keyring error")
		}
		if _, err := os.Stat(filepath.Join(dir, config.MainFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("failed init recorded a source")
		}
	}
}

func TestPlatformDefault(t *testing.T) {
	isolatedHome(t)
	want := SourceFile
	if runtime.GOOS != "linux" {
		want = SourceKeyring
		existing := base64.StdEncoding.EncodeToString(testKey(t))
		keyringGet = func(_, _ string) (string, error) { return existing, nil }
	}
	got, err := InitKey(SourceNone)
	if err != nil || got != want {
		t.Fatalf("default source = %q, want %q, error %v", got, want, err)
	}
}

func TestConcurrentInit(t *testing.T) {
	isolatedHome(t)
	t.Setenv(envKey, base64.StdEncoding.EncodeToString(testKey(t)))
	var wg sync.WaitGroup
	winners := make(chan Source, 2)
	for _, src := range []Source{SourceFile, SourceEnv} {
		wg.Go(func() {
			if _, err := InitKey(src); err == nil {
				winners <- src
			} else if output.ToError(err).Code != output.CodeConfigInvalid {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(winners)
	_, src, err := MasterKey()
	if err != nil || len(winners) != 1 || <-winners != src {
		t.Fatal("concurrent init must select a single usable source")
	}
}
