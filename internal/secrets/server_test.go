package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadServerEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JIGSMITH_SECRET_FILE", "")
	for _, secret := range []string{"", "too-short", strings.Repeat(" ", 16), " 123456789012345 "} {
		t.Setenv("JIGSMITH_SECRET", secret)
		_, err := LoadServer(dir, true)
		require.ErrorContains(t, err, "JIGSMITH_SECRET")
		if secret != "" {
			assert.NotContains(t, err.Error(), secret)
		}
	}
	require.NoFileExists(t, filepath.Join(dir, "secret.key"))

	// Validate length without changing existing key derivation.
	for _, secret := range []string{"0123456789abcdef", " 0123456789abcdef  "} {
		t.Setenv("JIGSMITH_SECRET", secret)
		box, err := LoadServer(dir, true)
		require.NoError(t, err)
		existing, err := Load(secret, "")
		require.NoError(t, err)
		assert.Equal(t, existing.DeriveKey("test"), box.DeriveKey("test"))
	}
	t.Setenv("JIGSMITH_SECRET_FILE", filepath.Join(dir, "missing"))
	_, err := LoadServer(dir, true)
	require.ErrorContains(t, err, "JIGSMITH_SECRET_FILE")
	assert.NotContains(t, err.Error(), os.Getenv("JIGSMITH_SECRET"))

	t.Setenv("JIGSMITH_SECRET_FILE", "")
	t.Setenv("JIGSMITH_SECRET", "legacy")
	_, err = LoadServer(dir, false)
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(dir, "secret.key"))
}

func TestShortSecretReaderIsForOldNonemptyValuesOnly(t *testing.T) {
	for _, invalid := range []string{"", "0123456789abcdef", " 0123456789abcdef ", "a\x00b", strings.Repeat(" ", 1<<20+1)} {
		_, err := ReadShortSecret(strings.NewReader(invalid))
		require.Error(t, err)
	}
	for _, old := range []string{"a", " 0123456789abcde\n", " \t "} {
		previous, err := ReadShortSecret(strings.NewReader(old))
		require.NoError(t, err)
		original, err := Load(old, "")
		require.NoError(t, err)
		require.Equal(t, original.DeriveKey("check"), previous.DeriveKey("check"))
	}
}

func TestLoadServerMoveGeneratedKey(t *testing.T) {
	data := t.TempDir()
	file := filepath.Join(data, "secret.key")
	t.Setenv("JIGSMITH_SECRET", "")
	t.Setenv("JIGSMITH_SECRET_FILE", "")
	before, err := LoadServer(data, false)
	require.NoError(t, err)
	plain := "synthetic value"
	sealed, err := before.Encrypt(plain)
	require.NoError(t, err)
	_, err = LoadServer(data, true)
	require.ErrorContains(t, err, "JIGSMITH_SECRET_FILE")

	moved := filepath.Join(t.TempDir(), "moved.key")
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(moved, raw, 0600))
	t.Setenv("JIGSMITH_SECRET_FILE", moved)
	_, err = LoadServer(data, true)
	require.ErrorContains(t, err, "DATA_DIR")
	require.NoError(t, os.Remove(file))
	for _, enabled := range []bool{true, false} {
		after, err := LoadServer(data, enabled)
		require.NoError(t, err)
		got, err := after.Decrypt(sealed)
		require.NoError(t, err)
		assert.Equal(t, plain, got)
	}
	assert.NoFileExists(t, file)

	// A volume may retain a symlink to the external mount. Only the
	// explicitly configured path can select that mount for connectors.
	require.NoError(t, os.Symlink(moved, file))
	_, err = LoadServer(data, true)
	require.NoError(t, err)
	t.Setenv("JIGSMITH_SECRET_FILE", "")
	_, err = LoadServer(data, true)
	require.ErrorContains(t, err, "JIGSMITH_SECRET_FILE")
}

func TestLoadServerRequiresExistingExternalKeyFile(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	require.NoError(t, os.Mkdir(data, 0700))
	t.Setenv("JIGSMITH_SECRET", "")
	outside := filepath.Join(dir, "external.key")
	t.Setenv("JIGSMITH_SECRET_FILE", outside)
	_, err := LoadServer(data, true)
	require.ErrorContains(t, err, "JIGSMITH_SECRET_FILE")
	require.NoFileExists(t, outside)
	for _, size := range []int{31, 33} {
		require.NoError(t, os.WriteFile(outside, make([]byte, size), 0600))
		_, err = LoadServer(data, true)
		require.ErrorContains(t, err, "32")
	}
}

func TestLoadServerRejectsInDataDirAliases(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	require.NoError(t, os.Mkdir(data, 0700))
	key := filepath.Join(data, "nested.key")
	require.NoError(t, os.WriteFile(key, make([]byte, 32), 0600))
	linkedDir := filepath.Join(dir, "linked-data")
	require.NoError(t, os.Symlink(data, linkedDir))
	linkedFile := filepath.Join(dir, "linked-key")
	require.NoError(t, os.Symlink(key, linkedFile))
	nested := filepath.Join(data, "nested")
	require.NoError(t, os.Mkdir(nested, 0700))
	subdirLink := filepath.Join(dir, "linked-subdir")
	require.NoError(t, os.Symlink(nested, subdirLink))
	t.Setenv("JIGSMITH_SECRET", "")
	for _, path := range []string{key, linkedFile, filepath.Join(linkedDir, "nested.key"), subdirLink + "/../nested.key"} {
		t.Setenv("JIGSMITH_SECRET_FILE", path)
		_, err := LoadServer(linkedDir, true)
		require.ErrorContains(t, err, "DATA_DIR", path)
	}

	// PWD can name the current directory through a symlink.
	t.Chdir(linkedDir)
	t.Setenv("JIGSMITH_SECRET_FILE", "nested.key")
	_, err := LoadServer(data, true)
	require.ErrorContains(t, err, "DATA_DIR")
}
