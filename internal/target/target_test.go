package target

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveLoadClear(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "sub", "config.json")
	if _, err := Load(cfg); !errors.Is(err, ErrNone) {
		t.Fatalf("empty: %v", err)
	}
	if err := Save(cfg, Target{Path: "/home/me/Notes", Vault: "Obsidian", Owner: "bob"}); err != nil {
		t.Fatal(err)
	}
	got, err := Load(cfg)
	if err != nil || got.Path != "/home/me/Notes" || got.Vault != "Obsidian" || got.Owner != "bob" || got.Version != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(File(cfg)); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v", fi.Mode().Perm())
		}
	}
	if err := Clear(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(cfg); !errors.Is(err, ErrNone) {
		t.Errorf("after clear: %v", err)
	}
	if err := Clear(cfg); err != nil {
		t.Errorf("clearing nothing: %v", err)
	}
}

func TestBrokenFileIsReportedAndKept(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(File(cfg), []byte("{oops"), 0o600)
	if _, err := Load(cfg); err == nil || errors.Is(err, ErrNone) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(File(cfg)); string(b) != "{oops" {
		t.Error("a broken file must be left alone")
	}
}
