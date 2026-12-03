package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAtomicFileReplacesExistingContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	for _, value := range []string{"first", "second"} {
		if err := WriteAtomicFile(path, []byte(value), 0o600); err != nil {
			t.Fatalf("WriteAtomicFile(%q) error = %v", value, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != value {
			t.Fatalf("stored content = %q, error = %v; want %q", data, err, value)
		}
	}
}
