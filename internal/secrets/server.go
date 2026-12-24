package secrets

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/momja/Jigsmith/internal/exhibitcompat"
)

const minServerSecretBytes = 16

// LoadServer keeps the old generated key for instances without connectors.
// Once enabled, backups of DATA_DIR must not also carry the connector key.
func LoadServer(dataDir string, connectorsEnabled bool) (*Box, error) {
	secret, file := exhibitcompat.Getenv("JIGSMITH_SECRET"), exhibitcompat.Getenv("JIGSMITH_SECRET_FILE")
	if file != "" {
		if secret != "" {
			return nil, errors.New("set only one of JIGSMITH_SECRET and JIGSMITH_SECRET_FILE")
		}
		return loadExternalKey(dataDir, file)
	}
	if connectorsEnabled && len(strings.TrimSpace(secret)) < minServerSecretBytes {
		return nil, errors.New("CONNECTORS_ENABLED requires JIGSMITH_SECRET of at least 16 random bytes or JIGSMITH_SECRET_FILE outside DATA_DIR")
	}
	// Preserve the exact input to Load, including whitespace, on upgrades.
	return Load(secret, dataDir+"/secret.key")
}

// ReadShortSecret is only for the offline upgrade. Preserve every original
// byte, including any whitespace. Empty input must never generate a key.
func ReadShortSecret(input io.Reader) (*Box, error) {
	const maxInput = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(input, maxInput+1))
	if err != nil || len(raw) == 0 || len(raw) > maxInput || bytes.IndexByte(raw, 0) >= 0 || len(bytes.TrimSpace(raw)) >= minServerSecretBytes {
		return nil, errors.New("expected an old short JIGSMITH_SECRET on standard input")
	}
	return Load(string(raw), "")
}

// A moved secret.key contains raw key bytes. Never hash it as a text secret
// or generate a replacement when the configured mount is missing.
func loadExternalKey(dataDir, file string) (*Box, error) {
	invalid := errors.New("JIGSMITH_SECRET_FILE must be a readable 32-byte key file outside DATA_DIR")
	data, err := resolvedPath(dataDir)
	if err != nil {
		return nil, invalid
	}
	path, err := resolvedPath(file)
	if err != nil {
		return nil, invalid
	}
	rel, err := filepath.Rel(data, path)
	if err != nil || filepath.IsLocal(rel) {
		return nil, invalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 32 {
		return nil, invalid
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) != 32 {
		return nil, invalid
	}
	// Copying or hard-linking the generated key leaves it in every backup.
	previous := filepath.Join(data, "secret.key")
	if old, err := os.Lstat(previous); err == nil && old.Mode().IsRegular() && old.Size() == 32 {
		oldKey, err := os.ReadFile(previous)
		if err != nil || bytes.Equal(raw, oldKey) {
			return nil, errors.New("move the original DATA_DIR/secret.key outside DATA_DIR before using JIGSMITH_SECRET_FILE")
		}
	}
	return &Box{key: [32]byte(raw)}, nil
}

func resolvedPath(path string) (string, error) {
	// Resolve PWD aliases too. Abs and Join would clean ".." before
	// resolving the preceding symlink, potentially checking the wrong file.
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = cwd + string(filepath.Separator) + path
	}
	return filepath.EvalSymlinks(path)
}
