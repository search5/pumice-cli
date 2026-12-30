package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	root := t.TempDir()
	s := &State{Vault: "Obsidian", Owner: "bob", Files: map[string]Entry{"a.md": {Hash: "h", Size: 3, MtimeMs: 5}}}
	if err := s.Save(root); err != nil {
		t.Fatal(err)
	}
	got, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Vault != "Obsidian" || got.Owner != "bob" || got.Files["a.md"].Hash != "h" || got.Version != 1 {
		t.Fatalf("got %+v", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".pumice-cli", "state.json")); err != nil {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, ".pumice-cli", "*.tmp")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestLoadMissingIsErrNoState(t *testing.T) {
	if _, err := Load(t.TempDir()); !errors.Is(err, ErrNoState) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadCorruptIsNotErrNoState(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".pumice-cli"), 0o755)
	os.WriteFile(filepath.Join(root, ".pumice-cli", "state.json"), []byte("{broken"), 0o644)
	_, err := Load(root)
	if err == nil || errors.Is(err, ErrNoState) {
		t.Fatalf("err = %v", err)
	}
}

func TestLockIsExclusiveAndReleased(t *testing.T) {
	root := t.TempDir()
	unlock, err := Lock(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(root); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock err = %v", err)
	}
	unlock()
	unlock2, err := Lock(root)
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	unlock2()
	if _, err := os.Stat(filepath.Join(root, ".pumice-cli", "lock")); err == nil {
		t.Error("lock file left behind")
	}
}
