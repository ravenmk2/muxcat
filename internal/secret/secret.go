// Package secret manages muxcat's master key and secret encryption.
//
// The selected source in config.json controls credential reads and writes.
// With no selection, MUXCAT_KEY can supply an ephemeral master key.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/zalando/go-keyring"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

const (
	keyringService = "muxcat"
	keyringKey     = "master-key"
	envKey         = "MUXCAT_KEY"

	// Prefix is the ciphertext version prefix.
	Prefix = "enc:v1:"
	// KeySize is the master key length in bytes (AES-256).
	KeySize = 32
)

// keyring functions as package-level variables so tests can replace them
// (CI / keychain-less environments).
var (
	keyringGet = keyring.Get
	keyringSet = keyring.Set
)

// Source identifies where the master key comes from.
type Source string

const (
	SourceNone    Source = ""
	SourceFile    Source = "file"
	SourceKeyring Source = "keyring"
	SourceEnv     Source = "env"
)

const sourcePath = "props.key.source"

// selectedSource receives a schema-validated document, so absence is the
// only way to reach SourceNone.
func selectedSource(doc config.Doc) Source {
	v, ok := config.Get(doc, sourcePath)
	if !ok {
		return SourceNone
	}
	return Source(v.(string))
}

// MasterKey reads the selected backend for both encryption and decryption.
func MasterKey() ([]byte, Source, error) {
	return resolve(make(map[string]any))
}

// Probe returns only diagnostics from this resolution, including on backend
// failure. An invalid config prevents any backend from being probed.
func Probe() (map[string]any, error) {
	fields := make(map[string]any)
	_, _, err := resolve(fields)
	return fields, err
}

func resolve(fields map[string]any) ([]byte, Source, error) {
	doc, err := config.LoadValidatedMain()
	if err != nil {
		return nil, SourceNone, err
	}
	source := selectedSource(doc)
	fields["initialized"] = source != SourceNone
	value, set := os.LookupEnv(envKey)
	fields["env_set"] = set
	if source == SourceNone && set {
		source = SourceEnv
	}
	fields["source"] = string(source)
	switch source {
	case SourceNone:
		return nil, source, output.NewError(output.CodeKeyUnavailable, "master key unavailable",
			"set MUXCAT_KEY or run muxcat config key init")
	case SourceEnv:
		key, err := envMasterKey(value, set)
		fields["env_valid"] = err == nil
		return key, source, err
	default:
		key, err := storedKey(source, false, fields)
		return key, source, err
	}
}

func decodeKey(value string) ([]byte, bool) {
	if len(value) != base64.StdEncoding.EncodedLen(KeySize) {
		return nil, false
	}
	key, err := base64.StdEncoding.Strict().DecodeString(value)
	return key, err == nil && len(key) == KeySize
}

func envMasterKey(value string, set bool) ([]byte, error) {
	if !set {
		return nil, output.NewError(output.CodeKeyUnavailable, "MUXCAT_KEY is missing", "set MUXCAT_KEY in this environment")
	}
	if key, valid := decodeKey(value); valid {
		return key, nil
	}
	return nil, output.NewError(output.CodeKeyUnavailable, "MUXCAT_KEY must be a standard Base64-encoded 32-byte key",
		"supply the Base64 encoding of the original 32 key bytes")
}

func storedKey(source Source, create bool, fields map[string]any) ([]byte, error) {
	if source == SourceFile {
		return fileKey(create, fields)
	}
	value, err := keyringGet(keyringService, keyringKey)
	missing := errors.Is(err, keyring.ErrNotFound)
	fields["keychain_available"] = err == nil || missing
	switch {
	case err == nil:
		key, valid := decodeKey(value)
		fields["keychain_has_key"] = valid
		if valid {
			return key, nil
		}
		return nil, output.NewError(output.CodeKeyUnavailable, "invalid master key in the system keyring", "restore the original keyring entry")
	case !missing:
		return nil, output.NewError(output.CodeKeyUnavailable, "cannot read the system keyring", "check access to the system keyring")
	case !create:
		fields["keychain_has_key"] = false
		return nil, output.NewError(output.CodeKeyUnavailable, "master key missing from the system keyring", "restore the original keyring entry")
	}
	key := make([]byte, KeySize)
	rand.Read(key)
	if err := keyringSet(keyringService, keyringKey, base64.StdEncoding.EncodeToString(key)); err != nil {
		return nil, output.NewError(output.CodeKeyUnavailable, "cannot write to the system keyring", "check access to the system keyring")
	}
	return key, nil
}

func fileKey(create bool, fields map[string]any) ([]byte, error) {
	path, err := config.Path("key")
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		fields["file_exists"] = false
		if create {
			return createFileKey(path)
		}
		return nil, output.NewError(output.CodeKeyUnavailable, "master key file is missing", "restore the original key file in the config directory")
	}
	if err != nil {
		return nil, output.NewError(output.CodeKeyUnavailable, "cannot access the master key file", "check the key file permissions")
	}
	fields["file_exists"] = true
	if info.Mode().IsRegular() && info.Size() == KeySize {
		f, err := os.Open(path)
		if err != nil {
			return nil, output.NewError(output.CodeKeyUnavailable, "cannot open the master key file", "check the key file permissions")
		}
		defer func() { _ = f.Close() }()
		key, err := io.ReadAll(io.LimitReader(f, KeySize+1))
		if err != nil {
			return nil, output.NewError(output.CodeKeyUnavailable, "cannot read the master key file", "")
		}
		if len(key) == KeySize {
			fields["file_valid"] = true
			return key, nil
		}
	}
	fields["file_valid"] = false
	return nil, output.NewError(output.CodeKeyUnavailable, "master key file must contain exactly 32 raw bytes", "restore the original key file")
}

func createFileKey(path string) ([]byte, error) {
	key := make([]byte, KeySize)
	rand.Read(key)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, output.NewError(output.CodeKeyUnavailable, "cannot create the master key file", "check the config directory permissions")
	}
	_, writeErr := f.Write(key)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return nil, output.NewError(output.CodeKeyUnavailable, "cannot write the master key file", "")
	}
	return key, nil
}

// InitKey prepares a backend before recording its selection. SourceNone
// means reuse the configured source or choose the platform default.
func InitKey(requested Source) (Source, error) {
	var source Source
	err := config.WithMainLock(func() error {
		doc, err := config.LoadValidatedMain()
		if err != nil {
			return err
		}
		current := selectedSource(doc)
		source = requested
		if source == SourceNone {
			source = current
		}
		if source == SourceNone {
			source = SourceKeyring
			if runtime.GOOS == "linux" {
				source = SourceFile
			}
		}
		if source != SourceFile && source != SourceKeyring && source != SourceEnv {
			return output.NewError(output.CodeConfigInvalid, "invalid master key source", "choose file, keyring or env")
		}
		if current != SourceNone && source != current {
			return output.NewError(output.CodeConfigInvalid, "a different master key source is already selected",
				"run muxcat config key unset-source first. Existing credentials require the original master key")
		}
		if source == SourceEnv {
			_, err = envMasterKey(os.LookupEnv(envKey))
		} else {
			_, err = storedKey(source, current == SourceNone, make(map[string]any))
		}
		if err != nil || current == source {
			return err
		}
		config.Set(doc, sourcePath, string(source))
		return config.Save(config.MainFile, doc)
	})
	return source, err
}

// UnsetSource removes only the selection. Old ciphertext still requires
// the same key bytes, regardless of where they are subsequently supplied.
func UnsetSource() error {
	doc, err := config.LoadValidatedMain()
	if err != nil || selectedSource(doc) == SourceNone {
		return err
	}
	return config.WithMainLock(func() error {
		doc, err := config.LoadValidatedMain()
		if err != nil || selectedSource(doc) == SourceNone {
			return err
		}
		key, _ := config.Get(doc, "props.key")
		delete(key.(map[string]any), "source")
		return config.Save(config.MainFile, doc)
	})
}

// Encrypt encrypts with AES-256-GCM and returns
// enc:v1: + base64(nonce|ciphertext).
func Encrypt(key, plain []byte) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, plain, nil)
	return Prefix + base64.StdEncoding.EncodeToString(ct), nil
}

// Decrypt decrypts ciphertext produced by Encrypt.
func Decrypt(key []byte, blob string) ([]byte, error) {
	if !strings.HasPrefix(blob, Prefix) {
		return nil, output.NewError(output.CodeConfigInvalid,
			"ciphertext is missing the "+Prefix+" prefix; not a muxcat-encrypted value", "")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(blob, Prefix))
	if err != nil {
		return nil, output.NewError(output.CodeConfigInvalid, "ciphertext base64 decode failed: "+err.Error(), "")
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, output.NewError(output.CodeConfigInvalid, "ciphertext has invalid length", "")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return nil, output.NewError(output.CodeConfigInvalid, "decryption failed: "+err.Error(), "the key may not match")
	}
	return plain, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, output.NewError(output.CodeKeyUnavailable, "key must be 32 bytes", "")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
