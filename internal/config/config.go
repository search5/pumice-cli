// Package config stores the server address and device token between runs.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type Config struct {
	Server      string `json:"server"`
	Username    string `json:"username"`
	DeviceToken string `json:"device_token"`
	DeviceName  string `json:"device_name"`
}

var ErrNotLoggedIn = errors.New("로그인하지 않았습니다")

// Path is $PUMICE_CLI_CONFIG, or pumice-cli/config.json under the user's config directory.
func Path() (string, error) {
	if p := os.Getenv("PUMICE_CLI_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("설정 폴더를 찾을 수 없습니다: %w", err)
	}
	return filepath.Join(dir, "pumice-cli", "config.json"), nil
}

func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, ErrNotLoggedIn
	}
	if err != nil {
		return Config{}, fmt.Errorf("설정 파일을 읽을 수 없음: %s: %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("설정 파일을 읽을 수 없음: %s: %w", path, err)
	}
	return c, nil
}

// Save writes through a temporary file and a rename so a crash never leaves half a config.
func Save(path string, c Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !isWindowsChmodError(err) {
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
	return os.Rename(tmp.Name(), path)
}

func Delete(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func isWindowsChmodError(err error) bool { return os.PathSeparator == '\\' }
