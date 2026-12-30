package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveLoadRoundTripWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pumice-cli", "config.json")
	want := Config{Server: "https://host", Username: "alice", DeviceToken: "tok", DeviceName: "pumice-cli@pc"}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got != want {
		t.Fatalf("Load = %+v, %v; want %+v", got, err, want)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("file mode = %v, want 0600", fi.Mode().Perm())
		}
		di, _ := os.Stat(filepath.Dir(path))
		if di.Mode().Perm() != 0o700 {
			t.Errorf("dir mode = %v, want 0700", di.Mode().Perm())
		}
	}
}

func TestLoadMissingIsNotLoggedIn(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v, want ErrNotLoggedIn", err)
	}
}

func TestLoadCorruptFileNamesThePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte("{not json"), 0o600)
	_, err := Load(path)
	if err == nil || errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v, want a corrupt-file error", err)
	}
	if !contains(err.Error(), path) {
		t.Errorf("error %q should name %s", err, path)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Error("a corrupt config must not be deleted")
	}
}

func TestPathUsesEnvOverride(t *testing.T) {
	t.Setenv("PUMICE_CLI_CONFIG", "/x/y.json")
	p, err := Path()
	if err != nil || p != "/x/y.json" {
		t.Fatalf("Path = %q, %v", p, err)
	}
}

func TestDeleteMissingIsNotAnError(t *testing.T) {
	if err := Delete(filepath.Join(t.TempDir(), "none.json")); err != nil {
		t.Fatal(err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
