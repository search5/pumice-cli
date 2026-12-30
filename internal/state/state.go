// Package state keeps what a synced folder needs between runs: the vault it belongs to and, per
// file, the version last known to match the server (the merge base of the next sync).
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const DirName = ".pumice-cli"

// Entry is what is known about one file that was in sync with the server: Hash is the version last
// confirmed to match (the merge base of the next conflict), ServerHash a server version that was
// seen but not adopted (a merged or kept-local download). Size and MtimeMs describe the local file
// as it was then.
type Entry struct {
	Hash       string `json:"hash"`
	ServerHash string `json:"serverHash,omitempty"`
	Size       int64  `json:"size"`
	MtimeMs    int64  `json:"mtimeMs"`
}

// CacheEntry remembers a local file's hash so an unchanged file is not read again.
type CacheEntry struct {
	Hash    string `json:"hash"`
	Size    int64  `json:"size"`
	MtimeMs int64  `json:"mtimeMs"`
}

type State struct {
	Version int    `json:"version"`
	Vault   string `json:"vault"`
	Owner   string `json:"owner"`
	// Plain: this vault was checked once and its notes are not end-to-end encrypted.
	Plain bool             `json:"plain"`
	Files map[string]Entry `json:"files"`
	// SyncedChangeID and SyncedChangeStamp are the cursor: the server change this device has seen.
	SyncedChangeID    int64                 `json:"syncedChangeId"`
	SyncedChangeStamp *int64                `json:"syncedChangeStamp,omitempty"`
	Cache             map[string]CacheEntry `json:"cache,omitempty"`
}

var (
	ErrNoState = errors.New("이 폴더에는 pumice-cli 상태 파일이 없습니다")
	ErrLocked  = errors.New("다른 sync가 실행 중이거나 이전 실행이 비정상 종료되었습니다")
)

func dir(root string) string { return filepath.Join(root, DirName) }

func Load(root string) (*State, error) {
	path := filepath.Join(dir(root), "state.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoState
	}
	if err != nil {
		return nil, fmt.Errorf("상태 파일을 읽을 수 없음: %s: %w", path, err)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("상태 파일을 읽을 수 없음: %s: %w", path, err)
	}
	if s.Files == nil {
		s.Files = map[string]Entry{}
	}
	return &s, nil
}

func (s *State) Save(root string) error {
	s.Version = 1
	if s.Files == nil {
		s.Files = map[string]Entry{}
	}
	if err := os.MkdirAll(dir(root), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir(root), "state-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir(root), "state.json"))
}

// Lock takes the folder's lock (created exclusively); the returned function releases it.
func Lock(root string) (func(), error) {
	if err := os.MkdirAll(dir(root), 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir(root), "lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("%w (%s를 지우면 됩니다)", ErrLocked, path)
	}
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(f, "%d\n", os.Getpid())
	f.Close()
	return func() { os.Remove(path) }, nil
}
