package obsidian

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func writeConfig(t *testing.T, dir string, vaults map[string]map[string]any, extra map[string]any) string {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	doc := map[string]any{"vaults": vaults}
	for k, v := range extra {
		doc[k] = v
	}
	b, _ := json.Marshal(doc)
	p := filepath.Join(dir, "obsidian.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	os.MkdirAll(p, 0o755)
	return p
}

func TestConfigDirsPerPlatform(t *testing.T) {
	none := func(string) string { return "" }
	home := filepath.FromSlash("/home/me")
	got := ConfigDirs("linux", home, none)
	want := []string{
		filepath.Join(home, ".config", "obsidian"),
		filepath.Join(home, ".var", "app", "md.obsidian.Obsidian", "config", "obsidian"),
		filepath.Join(home, "snap", "obsidian", "current", ".config", "obsidian"),
	}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("linux = %v", got)
	}
	xdg := func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return filepath.FromSlash("/x/cfg")
		}
		return ""
	}
	if got := ConfigDirs("linux", home, xdg); got[0] != filepath.Join(filepath.FromSlash("/x/cfg"), "obsidian") {
		t.Errorf("xdg = %v", got)
	}
	if got := ConfigDirs("darwin", home, none); len(got) != 1 || got[0] != filepath.Join(home, "Library", "Application Support", "obsidian") {
		t.Errorf("darwin = %v", got)
	}
	appdata := func(k string) string {
		if k == "APPDATA" {
			return filepath.FromSlash("/ad")
		}
		return ""
	}
	if got := ConfigDirs("windows", home, appdata); len(got) != 1 || got[0] != filepath.Join(filepath.FromSlash("/ad"), "obsidian") {
		t.Errorf("windows = %v", got)
	}
	override := func(k string) string {
		if k == "PUMICE_OBSIDIAN_CONFIG" {
			return filepath.FromSlash("/only/this")
		}
		return filepath.FromSlash("/ignored")
	}
	if got := ConfigDirs("linux", home, override); len(got) != 1 || got[0] != filepath.FromSlash("/only/this") {
		t.Errorf("override = %v", got)
	}
}

func TestListReadsSortsAndMarksMissingFolders(t *testing.T) {
	root := t.TempDir()
	notes := mkdir(t, root, "Notes")
	work := mkdir(t, root, "Documents", "Work")
	cfg := filepath.Join(root, "cfg")
	writeConfig(t, cfg, map[string]map[string]any{
		"a1": {"path": notes, "ts": 300},
		"b2": {"path": work, "ts": 100, "open": true},
		"c3": {"path": filepath.Join(root, "gone"), "ts": 200},
	}, nil)
	vs, notesOut := List([]string{cfg})
	if len(notesOut) != 0 || len(vs) != 3 {
		t.Fatalf("vs = %+v, notes = %v", vs, notesOut)
	}
	if vs[0].Path != notes || vs[1].Name != "gone" || vs[2].Path != work {
		t.Errorf("order = %+v", vs)
	}
	if !vs[0].Exists || vs[1].Exists || !vs[2].Exists {
		t.Errorf("exists = %+v", vs)
	}
}

func TestListMergesSamePathAcrossConfigDirsAndDisambiguatesNames(t *testing.T) {
	root := t.TempDir()
	a := mkdir(t, root, "one", "Notes")
	b := mkdir(t, root, "two", "Notes")
	link := filepath.Join(root, "link")
	if err := os.Symlink(a, link); err != nil {
		t.Skip("no symlinks here")
	}
	c1, c2 := filepath.Join(root, "c1"), filepath.Join(root, "c2")
	writeConfig(t, c1, map[string]map[string]any{"x": {"path": a, "ts": 2}, "y": {"path": b, "ts": 1}}, nil)
	writeConfig(t, c2, map[string]map[string]any{"z": {"path": link, "ts": 3}}, nil)
	vs, _ := List([]string{c1, c2})
	if len(vs) != 2 {
		t.Fatalf("same folder through a link must be one vault: %+v", vs)
	}
	if vs[0].Display == vs[1].Display || vs[0].Display == "Notes" {
		t.Errorf("display names = %q, %q", vs[0].Display, vs[1].Display)
	}
}

func TestListToleratesMissingAndBrokenConfig(t *testing.T) {
	root := t.TempDir()
	vs, notes := List([]string{filepath.Join(root, "nothing")})
	if len(vs) != 0 || len(notes) != 0 {
		t.Errorf("missing config: %v %v", vs, notes)
	}
	bad := filepath.Join(root, "bad")
	os.MkdirAll(bad, 0o755)
	os.WriteFile(filepath.Join(bad, "obsidian.json"), []byte("{not json"), 0o644)
	vs, notes = List([]string{bad})
	if len(vs) != 0 || len(notes) != 1 {
		t.Errorf("broken config: %v %v", vs, notes)
	}
}

func TestListDoesNotTouchTheConfigFile(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "cfg")
	p := writeConfig(t, cfg, map[string]map[string]any{"a": {"path": root, "ts": 1}}, nil)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(p, old, old)
	before, _ := os.ReadFile(p)
	fiBefore, _ := os.Stat(p)
	List([]string{cfg})
	after, _ := os.ReadFile(p)
	fiAfter, _ := os.Stat(p)
	if string(before) != string(after) || !fiBefore.ModTime().Equal(fiAfter.ModTime()) {
		t.Error("List changed the file")
	}
}

var hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)

func notRunning() bool { return false }

func TestRegisterAddsAnEntryAndKeepsEverythingElse(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "cfg")
	existing := mkdir(t, root, "Old")
	p := writeConfig(t, cfg, map[string]map[string]any{"keep": {"path": existing, "ts": 5, "open": true, "future": "x"}},
		map[string]any{"frame": "native", "updateDisabled": true})
	fresh := mkdir(t, root, "New")
	now := time.UnixMilli(1_700_000_000_000)
	res, err := Register([]string{cfg}, fresh, now, notRunning)
	if err != nil || res.Already {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	var doc map[string]json.RawMessage
	raw, _ := os.ReadFile(p)
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["frame"]) != `"native"` || string(doc["updateDisabled"]) != `true` {
		t.Errorf("other keys lost: %s", raw)
	}
	var vaults map[string]map[string]any
	json.Unmarshal(doc["vaults"], &vaults)
	if len(vaults) != 2 || vaults["keep"]["future"] != "x" || vaults["keep"]["open"] != true {
		t.Fatalf("vaults = %v", vaults)
	}
	for id, v := range vaults {
		if id == "keep" {
			continue
		}
		if !hex16.MatchString(id) || v["path"] != fresh || v["ts"] != float64(1_700_000_000_000) || v["open"] != nil {
			t.Errorf("new entry %s = %v", id, v)
		}
	}
	if bak, err := os.ReadFile(p + ".pumice-bak"); err != nil || len(bak) == 0 {
		t.Errorf("no backup: %v", err)
	}
}

func TestRegisterIsIdempotentAndSeesThroughLinks(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "cfg")
	v := mkdir(t, root, "V")
	writeConfig(t, cfg, map[string]map[string]any{"a": {"path": v, "ts": 1}}, nil)
	res, err := Register([]string{cfg}, v, time.Now(), notRunning)
	if err != nil || !res.Already {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	link := filepath.Join(root, "alias")
	if os.Symlink(v, link) == nil {
		if res, err := Register([]string{cfg}, link, time.Now(), notRunning); err != nil || !res.Already {
			t.Errorf("link: res = %+v, err = %v", res, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg, "obsidian.json.pumice-bak")); err == nil {
		t.Error("nothing was written, so no backup is needed")
	}
}

func TestRegisterRefusesWhileObsidianRunsOrWhenUnsure(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "cfg")
	p := writeConfig(t, cfg, map[string]map[string]any{}, nil)
	before, _ := os.ReadFile(p)
	_, err := Register([]string{cfg}, mkdir(t, root, "N"), time.Now(), func() bool { return true })
	if !errors.Is(err, ErrRunning) {
		t.Fatalf("err = %v", err)
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Error("file changed while Obsidian runs")
	}
}

func TestRegisterWithoutConfigOrWithBrokenConfig(t *testing.T) {
	root := t.TempDir()
	if _, err := Register([]string{filepath.Join(root, "none")}, root, time.Now(), notRunning); !errors.Is(err, ErrNoConfig) {
		t.Errorf("no config: %v", err)
	}
	bad := filepath.Join(root, "bad")
	os.MkdirAll(bad, 0o755)
	os.WriteFile(filepath.Join(bad, "obsidian.json"), []byte("{oops"), 0o644)
	if _, err := Register([]string{bad}, root, time.Now(), notRunning); !errors.Is(err, ErrUnreadable) {
		t.Errorf("broken: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(bad, "obsidian.json")); string(b) != "{oops" {
		t.Error("a broken file must be left alone")
	}
}

func TestRegisterWritesToTheMostRecentlyChangedConfig(t *testing.T) {
	root := t.TempDir()
	c1, c2 := filepath.Join(root, "c1"), filepath.Join(root, "c2")
	p1 := writeConfig(t, c1, map[string]map[string]any{}, nil)
	p2 := writeConfig(t, c2, map[string]map[string]any{}, nil)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p1, old, old)
	if _, err := Register([]string{c1, c2}, mkdir(t, root, "N"), time.Now(), notRunning); err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(p1)
	b2, _ := os.ReadFile(p2)
	if string(b1) != `{"vaults":{}}` || len(b2) < 30 {
		t.Errorf("c1 = %s, c2 = %s", b1, b2)
	}
}
