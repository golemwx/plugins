package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golemwx/plugins/pig/conversation"
)

func TestStoreScopesMemoryByConversation(t *testing.T) {
	root := t.TempDir()
	store := New(root)
	if err := store.Append("room-a", true, "同一群的约定"); err != nil {
		t.Fatalf("Append(room-a) error = %v", err)
	}
	if err := store.Append("room-b", true, "另一个群的约定"); err != nil {
		t.Fatalf("Append(room-b) error = %v", err)
	}
	roomA, err := store.Read("room-a", true)
	if err != nil {
		t.Fatalf("Read(room-a) error = %v", err)
	}
	if !strings.Contains(roomA, "同一群的约定") || strings.Contains(roomA, "另一个群的约定") {
		t.Fatalf("room-a memory = %q; conversations were not isolated", roomA)
	}
}

func TestStoreReadsGlobalMemoryWithoutWritingToIt(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	globalPath := filepath.Join(root, "memory", "global.md")
	if err := os.WriteFile(globalPath, []byte("shared fact"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := New(root)
	content, err := store.Read("alice", false)
	if err != nil || !strings.Contains(content, "shared fact") {
		t.Fatalf("Read() = (%q, %v), want global fact", content, err)
	}
	if err := store.Append("alice", false, "private fact"); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	storedGlobal, err := os.ReadFile(globalPath)
	if err != nil || string(storedGlobal) != "shared fact" {
		t.Fatalf("global memory changed to %q, error = %v", storedGlobal, err)
	}
}

func TestStoreResetAllClearsMemoryFilesOnly(t *testing.T) {
	root := t.TempDir()
	store := New(root)
	if err := store.Append("room-a", true, "group fact"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory", "global.md"), []byte("global fact"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory", "unrelated.bin"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.ResetAll(); err != nil {
		t.Fatalf("ResetAll() error = %v", err)
	}
	for _, path := range []string{
		filepath.Join(root, "memory", "groups", conversation.Hash("room-a")+".md"),
		filepath.Join(root, "memory", "global.md"),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("path %q still exists, error = %v", path, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "memory", "unrelated.bin")); err != nil || string(data) != "keep" {
		t.Fatalf("unrelated data = %q, error = %v", data, err)
	}
}
