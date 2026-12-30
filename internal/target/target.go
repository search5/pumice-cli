// Package target keeps the one vault folder that `pumice-cli sync` works on when no folder is given.
// It lives in the user's pumice-cli config folder, next to config.json: it is a setting of this
// computer, not of the vault.
package target

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const fileName = "target.json"

// ErrNone: no folder has been selected.
var ErrNone = errors.New("선택된 동기화 대상이 없습니다")

type Target struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	Vault   string `json:"vault"`
	Owner   string `json:"owner"`
}

// File is where the selection is kept, given the path of config.json.
func File(configPath string) string { return filepath.Join(filepath.Dir(configPath), fileName) }

// Load returns ErrNone when nothing is selected, and a different error when the file is broken
// (it is then left alone, never overwritten).
func Load(configPath string) (Target, error) {
	p := File(configPath)
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Target{}, ErrNone
	}
	if err != nil {
		return Target{}, fmt.Errorf("%s를 읽을 수 없습니다: %w", p, err)
	}
	var t Target
	if err := json.Unmarshal(data, &t); err != nil || t.Path == "" {
		return Target{}, fmt.Errorf("%s가 깨져 있습니다. 확인한 뒤 지우거나 고쳐 주세요", p)
	}
	return t, nil
}

func Save(configPath string, t Target) error {
	t.Version = 1
	p := File(configPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "target-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// Clear removes the selection; nothing selected is not an error.
func Clear(configPath string) error {
	if err := os.Remove(File(configPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
