// Package obsidian finds the vaults Obsidian has registered on this computer and registers new
// ones. Obsidian keeps them in obsidian.json inside its config folder.
package obsidian

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	configFile = "obsidian.json"
	backupExt  = ".pumice-bak"
	// EnvConfig, when set, names the only config folder to use.
	EnvConfig = "PUMICE_OBSIDIAN_CONFIG"
)

var (
	ErrRunning    = errors.New("옵시디언이 실행 중이거나 실행 여부를 알 수 없습니다")
	ErrNoConfig   = errors.New("옵시디언 설정 파일(obsidian.json)을 찾을 수 없습니다")
	ErrUnreadable = errors.New("옵시디언 설정 파일을 해석할 수 없습니다")
)

// Vault is one registered Obsidian vault.
type Vault struct {
	ID         string
	Name       string // last folder name
	Display    string // Name, with the parent folder added when two vaults share a name
	Path       string
	Exists     bool
	LastOpened int64
}

// ConfigDirs lists the folders that may hold obsidian.json on this system.
func ConfigDirs(goos, home string, getenv func(string) string) []string {
	if v := getenv(EnvConfig); v != "" {
		return []string{v}
	}
	switch goos {
	case "windows":
		base := getenv("APPDATA")
		if base == "" {
			base = filepath.Join(home, "AppData", "Roaming")
		}
		return []string{filepath.Join(base, "obsidian")}
	case "darwin":
		return []string{filepath.Join(home, "Library", "Application Support", "obsidian")}
	}
	base := getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return []string{
		filepath.Join(base, "obsidian"),
		filepath.Join(home, ".var", "app", "md.obsidian.Obsidian", "config", "obsidian"),
		filepath.Join(home, "snap", "obsidian", "current", ".config", "obsidian"),
	}
}

type entry struct {
	Path string `json:"path"`
	TS   int64  `json:"ts"`
}

// canonical resolves links so one folder reached two ways compares equal.
func canonical(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	return filepath.Clean(p)
}

// List reads every config folder and returns the registered vaults, most recently used first, plus
// notes about files that couldn't be read. A missing config is not an error.
func List(dirs []string) ([]Vault, []string) {
	var notes []string
	byPath := map[string]*Vault{}
	for _, dir := range dirs {
		file := filepath.Join(dir, configFile)
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s를 읽을 수 없습니다: %v", file, err))
			continue
		}
		var doc struct {
			Vaults map[string]entry `json:"vaults"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			notes = append(notes, fmt.Sprintf("%s를 해석할 수 없습니다: %v", file, err))
			continue
		}
		for id, e := range doc.Vaults {
			if e.Path == "" {
				continue
			}
			key := canonical(e.Path)
			if old, ok := byPath[key]; ok {
				if e.TS > old.LastOpened {
					old.LastOpened = e.TS
				}
				continue
			}
			fi, err := os.Stat(e.Path)
			byPath[key] = &Vault{ID: id, Name: filepath.Base(key), Path: key, Exists: err == nil && fi.IsDir(), LastOpened: e.TS}
		}
	}
	vs := make([]Vault, 0, len(byPath))
	for _, v := range byPath {
		vs = append(vs, *v)
	}
	sort.Slice(vs, func(i, j int) bool {
		if vs[i].LastOpened != vs[j].LastOpened {
			return vs[i].LastOpened > vs[j].LastOpened
		}
		return vs[i].Path < vs[j].Path
	})
	count := map[string]int{}
	for _, v := range vs {
		count[v.Name]++
	}
	for i := range vs {
		vs[i].Display = vs[i].Name
		if count[vs[i].Name] > 1 {
			vs[i].Display = fmt.Sprintf("%s (%s)", vs[i].Name, filepath.Base(filepath.Dir(vs[i].Path)))
		}
	}
	return vs, notes
}

// RegisterResult tells whether the folder was already registered.
type RegisterResult struct {
	Already bool
	File    string
}

// Register adds path to Obsidian's vault list. It refuses while Obsidian runs (it rewrites the file
// from memory), never changes anything else in the file, and keeps a backup copy.
func Register(dirs []string, path string, now time.Time, running func() bool) (RegisterResult, error) {
	var file string
	var newest time.Time
	for _, dir := range dirs {
		p := filepath.Join(dir, configFile)
		if fi, err := os.Stat(p); err == nil && (file == "" || fi.ModTime().After(newest)) {
			file, newest = p, fi.ModTime()
		}
	}
	if file == "" {
		return RegisterResult{}, ErrNoConfig
	}
	if running() {
		return RegisterResult{File: file}, ErrRunning
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return RegisterResult{File: file}, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return RegisterResult{File: file}, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	vaults := map[string]json.RawMessage{}
	if raw, ok := doc["vaults"]; ok {
		if err := json.Unmarshal(raw, &vaults); err != nil {
			return RegisterResult{File: file}, fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
	}
	target := canonical(path)
	for _, raw := range vaults {
		var e entry
		if json.Unmarshal(raw, &e) == nil && e.Path != "" && canonical(e.Path) == target {
			return RegisterResult{Already: true, File: file}, nil
		}
	}
	var id string
	for {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			return RegisterResult{File: file}, err
		}
		id = hex.EncodeToString(b)
		if _, taken := vaults[id]; !taken {
			break
		}
	}
	raw, _ := json.Marshal(entry{Path: target, TS: now.UnixMilli()})
	vaults[id] = raw
	doc["vaults"], _ = json.Marshal(vaults)
	out, err := json.Marshal(doc)
	if err != nil {
		return RegisterResult{File: file}, err
	}
	fi, _ := os.Stat(file)
	mode := os.FileMode(0o644)
	if fi != nil {
		mode = fi.Mode().Perm()
	}
	if err := os.WriteFile(file+backupExt, data, mode); err != nil {
		return RegisterResult{File: file}, fmt.Errorf("백업을 만들 수 없습니다: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "obsidian-*.tmp")
	if err != nil {
		return RegisterResult{File: file}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return RegisterResult{File: file}, err
	}
	if err := tmp.Close(); err != nil {
		return RegisterResult{File: file}, err
	}
	os.Chmod(tmp.Name(), mode)
	if err := os.Rename(tmp.Name(), file); err != nil {
		return RegisterResult{File: file}, err
	}
	return RegisterResult{File: file}, nil
}

// IsRunning reports whether Obsidian is running. When it can't tell, it says yes: the caller then
// leaves Obsidian's files alone.
func IsRunning(goos string) bool {
	switch goos {
	case "linux":
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return true
		}
		for _, e := range entries {
			if b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm")); err == nil {
				if strings.EqualFold(strings.TrimSpace(string(b)), "obsidian") {
					return true
				}
			}
		}
		return false
	case "darwin":
		err := exec.Command("pgrep", "-x", "Obsidian").Run()
		if err == nil {
			return true
		}
		var ee *exec.ExitError
		return !errors.As(err, &ee) // exit 1 = no match; anything else = unknown
	case "windows":
		out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq Obsidian.exe", "/NH").Output()
		if err != nil {
			return true
		}
		return strings.Contains(strings.ToLower(string(out)), "obsidian.exe")
	}
	return true
}
