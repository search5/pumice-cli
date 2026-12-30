package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/search5/pumice-cli/internal/fakeserver"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/target"
)

const plain = "# a plain note that is longer than twenty-eight bytes"

type lab struct {
	t           *testing.T
	obsCfg      string // Obsidian's config folder
	cfg         string // pumice-cli's config file
	running     bool
	interactive bool
}

func newLab(t *testing.T, srv *fakeserver.Server, registered ...string) *lab {
	t.Helper()
	l := &lab{t: t, obsCfg: filepath.Join(t.TempDir(), "obsidian"), cfg: loggedIn(t, srv), interactive: true}
	os.MkdirAll(l.obsCfg, 0o755)
	vaults := map[string]map[string]any{}
	for i, p := range registered {
		vaults[string(rune('a'+i))+"000000000000000"] = map[string]any{"path": p, "ts": 100 - i}
	}
	b, _ := json.Marshal(map[string]any{"vaults": vaults, "frame": "native"})
	os.WriteFile(filepath.Join(l.obsCfg, "obsidian.json"), b, 0o644)
	return l
}

func (l *lab) run(stdin string, args ...string) (int, *bytes.Buffer, *bytes.Buffer) {
	l.t.Helper()
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	code := Run(args, IO{Stdin: strings.NewReader(stdin), Stdout: out, Stderr: errOut}, Env{
		ConfigPath: l.cfg, Hostname: "pc", GOOS: "linux", Interactive: l.interactive,
		Getenv:          func(k string) string { return map[string]string{"PUMICE_OBSIDIAN_CONFIG": l.obsCfg}[k] },
		ObsidianRunning: func() bool { return l.running },
	})
	return code, out, errOut
}

func (l *lab) registeredPaths() []string {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(l.obsCfg, "obsidian.json"))
	if err != nil {
		l.t.Fatal(err)
	}
	var doc struct {
		Vaults map[string]struct{ Path string } `json:"vaults"`
		Frame  string                           `json:"frame"`
	}
	json.Unmarshal(b, &doc)
	if doc.Frame != "native" {
		l.t.Errorf("another key in obsidian.json was lost: %s", b)
	}
	var out []string
	for _, v := range doc.Vaults {
		out = append(out, v.Path)
	}
	return out
}

func link(t *testing.T, dir, vault, owner string) {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	st := &state.State{Vault: vault, Owner: owner, Plain: true, Files: map[string]state.Entry{}}
	if err := st.Save(dir); err != nil {
		t.Fatal(err)
	}
}

func oneFile(t *testing.T) *fakeserver.Server {
	return fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte(plain)}})
}

func TestFoldersListsRegisteredVaultsWithoutLogin(t *testing.T) {
	root := t.TempDir()
	notes, work := filepath.Join(root, "Notes"), filepath.Join(root, "Work")
	os.MkdirAll(work, 0o755)
	link(t, notes, "Obsidian", "")
	l := newLab(t, oneFile(t), notes, work, filepath.Join(root, "Gone"))
	os.Remove(l.cfg) // not logged in
	code, out, _ := l.run("", "folders")
	s := out.String()
	if code != 0 || !strings.Contains(s, "서버 Obsidian") || !strings.Contains(s, "(연결 안 됨)") || !strings.Contains(s, "(폴더 없음)") || !strings.Contains(s, notes) {
		t.Fatalf("code = %d\n%s", code, s)
	}
	code, out, _ = l.run("", "folders", "--json")
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 3 || rows[0]["serverVault"] != "Obsidian" || rows[0]["linked"] != true || rows[2]["exists"] != false {
		t.Fatalf("json = %s (%v)", out, err)
	}
}

func TestFirstPullRegistersTheFolderInObsidian(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := filepath.Join(t.TempDir(), "Notes")
	if code, _, e := l.run("", "pull", "V", dir); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if got := l.registeredPaths(); len(got) != 1 || got[0] != dir {
		t.Errorf("registered = %v, want [%s]", got, dir)
	}
}

func TestPullAgainOfTheSameVaultIsRefused(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	first := filepath.Join(t.TempDir(), "Notes")
	l.run("", "pull", "V", first)
	second := filepath.Join(t.TempDir(), "Copy")
	for _, args := range [][]string{{"pull", "V", second}, {"pull", "V", second, "--overwrite"}, {"pull", "V", first}} {
		code, _, e := l.run("", args...)
		if code != 2 || !strings.Contains(e.String(), first) || !strings.Contains(e.String(), "sync") {
			t.Errorf("%v: code = %d, stderr = %s", args, code, e)
		}
	}
	if _, err := os.Stat(second); err == nil {
		t.Error("the second folder must not be created")
	}
}

func TestSameNameFromAnotherOwnerIsADifferentVault(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	first := filepath.Join(t.TempDir(), "Mine")
	l.run("", "pull", "V", first)
	other := filepath.Join(t.TempDir(), "Bobs")
	if code, _, e := l.run("", "pull", "V", other, "--owner", "bob"); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
}

func TestMissingFolderIsNotEvidenceOfADownload(t *testing.T) {
	srv := oneFile(t)
	root := t.TempDir()
	gone := filepath.Join(root, "Gone")
	link(t, gone, "V", "")
	l := newLab(t, srv, gone)
	os.RemoveAll(gone)
	if code, _, e := l.run("", "pull", "V", filepath.Join(root, "New")); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
}

func TestPullIntoAFolderLinkedToAnotherVaultIsRefused(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := filepath.Join(t.TempDir(), "X")
	link(t, dir, "Other", "")
	if code, _, e := l.run("", "pull", "V", dir); code != 2 || !strings.Contains(e.String(), "Other") {
		t.Errorf("code = %d, stderr = %s", code, e)
	}
}

func TestRegistrationWaitsWhileObsidianRuns(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	l.running = true
	dir := filepath.Join(t.TempDir(), "Notes")
	code, _, e := l.run("", "pull", "V", dir)
	if code != 0 || !strings.Contains(e.String(), "pumice-cli register") || len(l.registeredPaths()) != 0 {
		t.Fatalf("code = %d, registered = %v, stderr = %s", code, l.registeredPaths(), e)
	}
	if code, _, _ := l.run("", "register", dir); code != 1 {
		t.Errorf("register while running: code = %d", code)
	}
	l.running = false
	if code, _, e := l.run("", "register", dir); code != 0 {
		t.Fatalf("register: code = %d, %s", code, e)
	}
	if got := l.registeredPaths(); len(got) != 1 || got[0] != dir {
		t.Errorf("registered = %v", got)
	}
	if code, out, _ := l.run("", "register", dir); code != 0 || !strings.Contains(out.String()+"", "이미") {
		t.Errorf("again: code = %d, out = %s", code, out)
	}
}

func TestRegisterRefusesAFolderThatIsNotLinked(t *testing.T) {
	l := newLab(t, oneFile(t))
	if code, _, _ := l.run("", "register", t.TempDir()); code != 2 {
		t.Errorf("code = %d", code)
	}
}

func TestNoRegisterAndMissingObsidianConfigStillSucceed(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	if code, _, _ := l.run("", "pull", "V", filepath.Join(t.TempDir(), "A"), "--no-register"); code != 0 || len(l.registeredPaths()) != 0 {
		t.Errorf("--no-register: code = %d, registered = %v", code, l.registeredPaths())
	}
	os.Remove(filepath.Join(l.obsCfg, "obsidian.json"))
	if code, _, e := l.run("", "pull", "V", filepath.Join(t.TempDir(), "B")); code != 0 {
		t.Errorf("no obsidian: code = %d, %s", code, e)
	}
}

func TestPullChoosesServerVaultAndLocalTargetFromLists(t *testing.T) {
	srv := oneFile(t)
	srv.VaultNames = []string{"V", "wiki"}
	root := t.TempDir()
	target := filepath.Join(root, "Empty")
	os.MkdirAll(target, 0o755)
	l := newLab(t, srv, target)
	// 1) server vault V, 1) the registered folder
	if code, _, e := l.run("1\n1\n", "pull"); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if b, err := os.ReadFile(filepath.Join(target, "a.md")); err != nil || string(b) != plain {
		t.Errorf("not downloaded into the chosen folder: %v", err)
	}
	st, err := state.Load(target)
	if err != nil || st.Vault != "V" {
		t.Errorf("state = %+v, %v", st, err)
	}
}

func TestPullChoosingANewFolderAsksForItsPath(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := filepath.Join(t.TempDir(), "Fresh")
	// V is the only server vault; the local list holds only "new folder"
	if code, _, e := l.run("1\n1\n"+dir+"\n", "pull"); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.md")); err != nil {
		t.Error("not downloaded into the typed path")
	}
}

func TestCancellingASelectionDoesNothingAndExitsZero(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	code, _, _ := l.run("q\n", "pull")
	if code != 0 || len(srv.Downloads) != 0 {
		t.Errorf("code = %d", code)
	}
}

func TestNonInteractiveNeverAsks(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	l.interactive = false
	for _, args := range [][]string{{"pull"}, {"pull", "V"}, {"sync"}} {
		code, _, e := l.run("1\n", args...)
		if code != 2 || strings.Contains(e.String(), "번호를 입력") {
			t.Errorf("%v: code = %d, stderr = %s", args, code, e)
		}
	}
}

func TestLocalSelectorByNameNumberAndPath(t *testing.T) {
	srv := oneFile(t)
	root := t.TempDir()
	a, b := filepath.Join(root, "one", "Notes"), filepath.Join(root, "two", "Notes")
	c := filepath.Join(root, "Solo")
	for _, d := range []string{a, b, c} {
		os.MkdirAll(d, 0o755)
	}
	l := newLab(t, srv, a, b, c)
	if code, _, e := l.run("", "pull", "V", "--local", "Notes"); code != 2 || !strings.Contains(e.String(), "모호") {
		t.Errorf("ambiguous name: code = %d, %s", code, e)
	}
	if code, _, e := l.run("", "pull", "V", c, "--local", "Solo"); code != 2 {
		t.Errorf("both target and --local: code = %d, %s", code, e)
	}
	if code, _, e := l.run("", "pull", "V", "--local", "Solo"); code != 0 {
		t.Fatalf("by name: code = %d, %s", code, e)
	}
	if _, err := os.Stat(filepath.Join(c, "a.md")); err != nil {
		t.Error("not downloaded into Solo")
	}
	// number 2 is vault b (the second most recent); V is now already downloaded, so it is refused
	if code, _, _ := l.run("", "pull", "V", "--local", "2"); code != 2 {
		t.Errorf("by number: code = %d", code)
	}
	if code, _, e := l.run("", "pull", "W", "--local", "nothing"); code != 2 || !strings.Contains(e.String(), "찾을 수 없") {
		t.Errorf("unknown: code = %d, %s", code, e)
	}
}

func TestFirstSyncOfAnUnlinkedFolderNeedsConfirmation(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "mine.md"), []byte("m"), 0o644)

	code, _, e := l.run("n\n", "sync", dir, "--vault", "V")
	if code != 0 || len(srv.Pushes) != 0 || !strings.Contains(e.String(), "V") {
		t.Fatalf("declined: code = %d, pushes = %d, %s", code, len(srv.Pushes), e)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.md")); err == nil {
		t.Error("declining must not download anything")
	}
	code, _, e = l.run("y\n", "sync", dir, "--vault", "V")
	if code != 0 || len(srv.Pushes) != 1 {
		t.Fatalf("accepted: code = %d, pushes = %d, %s", code, len(srv.Pushes), e)
	}
}

func TestFirstSyncConfirmationCanBeSkippedOrRefusedWhenNonInteractive(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "mine.md"), []byte("m"), 0o644)
	l.interactive = false
	if code, _, _ := l.run("", "sync", dir, "--vault", "V"); code != 2 || len(srv.Pushes) != 0 {
		t.Errorf("without --yes: code = %d, pushes = %d", code, len(srv.Pushes))
	}
	if code, _, _ := l.run("", "sync", dir, "--vault", "V", "--yes"); code != 0 || len(srv.Pushes) != 1 {
		t.Errorf("with --yes: code = %d, pushes = %d", code, len(srv.Pushes))
	}
}

func TestSyncDoesNotTouchObsidiansConfig(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := filepath.Join(t.TempDir(), "N")
	l.run("", "pull", "V", dir, "--no-register")
	p := filepath.Join(l.obsCfg, "obsidian.json")
	before, _ := os.ReadFile(p)
	l.run("", "sync", dir)
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Error("sync rewrote obsidian.json")
	}
}

// two linked vaults on this computer, both registered with Obsidian
func twoLinked(t *testing.T, srv *fakeserver.Server) (l *lab, a, b string) {
	t.Helper()
	root := t.TempDir()
	a, b = filepath.Join(root, "Alpha"), filepath.Join(root, "Beta")
	link(t, a, "V", "")
	link(t, b, "W", "")
	os.WriteFile(filepath.Join(a, "from-a.md"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(b, "from-b.md"), []byte("b"), 0o644)
	return newLab(t, srv, a, b), a, b
}

func (l *lab) selected() (target.Target, error) { return target.Load(l.cfg) }

func inElsewhere(t *testing.T) {
	cwd, _ := os.Getwd()
	os.Chdir(t.TempDir())
	t.Cleanup(func() { os.Chdir(cwd) })
}

func TestSelectByNameNumberAndPath(t *testing.T) {
	l, a, b := twoLinked(t, oneFile(t))
	if code, _, e := l.run("", "select", "Beta", "--yes"); code != 0 {
		t.Fatalf("name: code = %d, %s", code, e)
	}
	if got, _ := l.selected(); got.Path != b || got.Vault != "W" {
		t.Errorf("selected = %+v", got)
	}
	if code, _, _ := l.run("", "select", "1", "--yes"); code != 0 {
		t.Fatal("number")
	}
	if got, _ := l.selected(); got.Path != a {
		t.Errorf("by number: %+v", got)
	}
	if code, _, _ := l.run("", "select", "W", "--yes"); code != 0 { // by the server vault's name
		t.Fatal("server name")
	}
	if got, _ := l.selected(); got.Path != b {
		t.Errorf("by server name: %+v", got)
	}
	if code, _, _ := l.run("", "select", a, "--yes"); code != 0 {
		t.Fatal("path")
	}
	if got, _ := l.selected(); got.Path != a {
		t.Errorf("by path: %+v", got)
	}
	if fi, _ := os.Stat(target.File(l.cfg)); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
}

func TestSelectRefusesUnlinkedMissingAndAmbiguous(t *testing.T) {
	srv := oneFile(t)
	root := t.TempDir()
	linked := filepath.Join(root, "one", "Notes")
	plainDir := filepath.Join(root, "two", "Notes")
	link(t, linked, "V", "")
	os.MkdirAll(plainDir, 0o755)
	l := newLab(t, srv, linked, plainDir, filepath.Join(root, "Gone"))
	l.run("", "select", linked, "--yes")
	before, _ := l.selected()
	if code, _, e := l.run("", "select", "Notes", "--yes"); code != 2 || !strings.Contains(e.String(), "모호") {
		t.Errorf("ambiguous: code = %d, %s", code, e)
	}
	l.interactive = false
	if code, _, e := l.run("", "select", plainDir, "--yes"); code != 2 || !strings.Contains(e.String(), "--vault") {
		t.Errorf("unlinked without --vault: code = %d, %s", code, e)
	}
	l.interactive = true
	if code, _, _ := l.run("", "select", "Gone", "--yes"); code != 2 {
		t.Errorf("missing: code = %d", code)
	}
	if code, _, _ := l.run("", "select", "nothing-like-it", "--yes"); code != 2 {
		t.Errorf("unknown: code = %d", code)
	}
	if got, _ := l.selected(); got != before {
		t.Errorf("the selection changed: %+v -> %+v", before, got)
	}
}

func TestSelectWithoutNameListsEveryVaultAndAsks(t *testing.T) {
	srv := oneFile(t)
	l, a, b := twoLinked(t, srv)
	gone := filepath.Join(t.TempDir(), "Loose")
	l = newLab(t, srv, a, b, gone)
	code, out, e := l.run("3\n9\n2\n", "select") // 3 has no folder (refused), 9 doesn't exist, 2 = Beta
	if code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	for _, want := range []string{"Alpha", "Beta", "Loose", "(폴더 없음)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	if got, _ := l.selected(); got.Path != b {
		t.Errorf("selected = %+v", got)
	}
	if !strings.Contains(e.String(), "폴더가 없") {
		t.Errorf("no reason was given for the missing folder:\n%s", e)
	}
	_, out, _ = l.run("", "select", "--show")
	if !strings.Contains(out.String(), b) {
		t.Errorf("show = %s", out)
	}
	_, out, _ = l.run("", "folders")
	if !strings.Contains(out.String(), "*") {
		t.Errorf("folders lacks the selection mark:\n%s", out)
	}
}

func TestSelectWithoutNameIsListOnlyWhenNotInteractive(t *testing.T) {
	l, _, _ := twoLinked(t, oneFile(t))
	l.interactive = false
	code, out, _ := l.run("", "select")
	if code != 2 || !strings.Contains(out.String(), "Alpha") || !strings.Contains(out.String(), "Beta") {
		t.Errorf("code = %d\n%s", code, out)
	}
	if _, err := l.selected(); !errors.Is(err, target.ErrNone) {
		t.Error("nothing may be selected")
	}
}

func TestSelectCancelKeepsTheSelection(t *testing.T) {
	l, a, _ := twoLinked(t, oneFile(t))
	l.run("", "select", "Alpha", "--yes")
	if code, _, _ := l.run("q\n", "select"); code != 0 {
		t.Errorf("code = %d", code)
	}
	if got, _ := l.selected(); got.Path != a {
		t.Errorf("selected = %+v", got)
	}
}

func TestSelectingAnotherVaultAsksFirst(t *testing.T) {
	l, a, b := twoLinked(t, oneFile(t))
	l.run("", "select", "Alpha", "--yes")
	code, _, e := l.run("n\n", "select", "Beta")
	if code != 0 || !strings.Contains(e.String(), a) || !strings.Contains(e.String(), b) {
		t.Fatalf("declined: code = %d, %s", code, e)
	}
	if got, _ := l.selected(); got.Path != a {
		t.Errorf("declining must keep the selection: %+v", got)
	}
	if code, _, _ := l.run("y\n", "select", "Beta"); code != 0 {
		t.Fatal("accepted")
	}
	if got, _ := l.selected(); got.Path != b {
		t.Errorf("accepting must switch: %+v", got)
	}
	for _, p := range []string{a, b} {
		if _, err := state.Load(p); err != nil {
			t.Errorf("state of %s was touched: %v", p, err)
		}
	}
	// the same one again: nothing to ask
	if code, _, e := l.run("", "select", "Beta"); code != 0 || !strings.Contains(e.String()+"", "이미") {
		t.Errorf("same: code = %d, %s", code, e)
	}
	l.interactive = false
	if code, _, _ := l.run("", "select", "Alpha"); code != 2 {
		t.Errorf("non-interactive without --yes: code = %d", code)
	}
	if got, _ := l.selected(); got.Path != b {
		t.Errorf("selection = %+v", got)
	}
}

func TestSelectShowAndClear(t *testing.T) {
	l, a, _ := twoLinked(t, oneFile(t))
	os.Remove(l.cfg) // no login needed
	if code, out, _ := l.run("", "select", "--show"); code != 0 || !strings.Contains(out.String(), "select") {
		t.Errorf("none: code = %d, %s", code, out)
	}
	l.run("", "select", "Alpha", "--yes")
	_, out, _ := l.run("", "select", "--show", "--json")
	var js map[string]any
	if err := json.Unmarshal(out.Bytes(), &js); err != nil || js["path"] != a || js["status"] != "정상" || js["selected"] != true {
		t.Fatalf("json = %s (%v)", out, err)
	}
	os.RemoveAll(a)
	_, out, _ = l.run("", "select", "--show")
	if !strings.Contains(out.String(), "폴더 없음") {
		t.Errorf("missing: %s", out)
	}
	link(t, a, "Other", "") // now linked to another vault
	_, out, _ = l.run("", "select", "--show")
	if !strings.Contains(out.String(), "연결 끊김") {
		t.Errorf("relinked: %s", out)
	}
	if code, _, _ := l.run("", "select", "--clear"); code != 0 {
		t.Fatal("clear")
	}
	if _, err := l.selected(); !errors.Is(err, target.ErrNone) {
		t.Error("not cleared")
	}
	if _, err := state.Load(a); err != nil {
		t.Error("clearing must not touch the folder")
	}
	if code, _, _ := l.run("", "select", "--clear"); code != 0 {
		t.Error("clearing nothing is fine")
	}
	for _, args := range [][]string{{"select", "--show", "--clear"}, {"select", "--show", "Alpha"}, {"select", "--clear", "--local", "x"}} {
		if code, _, _ := l.run("", args...); code != 2 {
			t.Errorf("%v: code = %d", args, code)
		}
	}
}

func TestBrokenTargetFileIsKept(t *testing.T) {
	l, _, _ := twoLinked(t, oneFile(t))
	os.WriteFile(target.File(l.cfg), []byte("{oops"), 0o600)
	if code, _, _ := l.run("", "select", "Alpha", "--yes"); code != 2 {
		t.Errorf("select: code = %d", code)
	}
	if code, _, _ := l.run("", "sync"); code != 2 {
		t.Errorf("sync: code = %d", code)
	}
	if b, _ := os.ReadFile(target.File(l.cfg)); string(b) != "{oops" {
		t.Error("the broken file was overwritten")
	}
}

func TestSyncWithoutAFolderSyncsTheSelectedVaultWhereverItRuns(t *testing.T) {
	srv := oneFile(t)
	l, _, _ := twoLinked(t, srv)
	l.run("", "select", "Beta", "--yes")
	inElsewhere(t)
	code, _, e := l.run("", "sync")
	if code != 0 || !strings.Contains(e.String(), "Beta") {
		t.Fatalf("code = %d, %s", code, e)
	}
	if _, ok := srv.Get("from-b.md"); !ok {
		t.Error("the selected vault was not synced")
	}
	if _, ok := srv.Get("from-a.md"); ok {
		t.Error("another vault was synced")
	}
}

func TestSyncIgnoresTheCurrentFolderWhenSomethingIsSelected(t *testing.T) {
	srv := oneFile(t)
	l, a, _ := twoLinked(t, srv)
	l.run("", "select", "Beta", "--yes")
	cwd, _ := os.Getwd()
	os.Chdir(a)
	t.Cleanup(func() { os.Chdir(cwd) })
	l.run("", "sync")
	if _, ok := srv.Get("from-a.md"); ok {
		t.Error("the current folder was synced instead of the selection")
	}
	if _, ok := srv.Get("from-b.md"); !ok {
		t.Error("the selection was not synced")
	}
}

func TestSyncWithoutSelectionOrWithAMissingFolderPointsToSelect(t *testing.T) {
	srv := oneFile(t)
	l, a, _ := twoLinked(t, srv)
	inElsewhere(t)
	if code, _, e := l.run("", "sync"); code != 2 || !strings.Contains(e.String(), "select") {
		t.Errorf("none: code = %d, %s", code, e)
	}
	l.run("", "select", "Alpha", "--yes")
	os.RemoveAll(a)
	deltas := len(srv.Deltas)
	if code, _, e := l.run("", "sync"); code != 2 || !strings.Contains(e.String(), "select") || len(srv.Deltas) != deltas {
		t.Errorf("missing: code = %d, %s", code, e)
	}
}

func TestOneOffSyncDoesNotChangeTheSelection(t *testing.T) {
	srv := oneFile(t)
	l, a, b := twoLinked(t, srv)
	l.run("", "select", "Alpha", "--yes")
	if code, _, e := l.run("", "sync", b); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if code, _, e := l.run("", "sync", "--local", "Beta"); code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if got, _ := l.selected(); got.Path != a {
		t.Errorf("selection changed to %+v", got)
	}
}

func TestSyncAllIsGone(t *testing.T) {
	l, _, _ := twoLinked(t, oneFile(t))
	if code, _, e := l.run("", "sync", "--all"); code != 2 || !strings.Contains(e.String(), "한 번에 하나") {
		t.Errorf("code = %d, %s", code, e)
	}
}

func TestCloneSelectsTheNewFolderAndPullStillWorks(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	first := filepath.Join(t.TempDir(), "First")
	code, out, e := l.run("", "clone", "V", first)
	if code != 0 || !strings.Contains(out.String()+e.String(), first) {
		t.Fatalf("code = %d, %s", code, e)
	}
	if got, err := l.selected(); err != nil || got.Path != first || got.Vault != "V" {
		t.Fatalf("selected = %+v, %v", got, err)
	}
	// another vault: the selection moves, and the user is told
	second := filepath.Join(t.TempDir(), "Second")
	code, out, e = l.run("", "pull", "V", second, "--owner", "bob")
	if code != 0 || !strings.Contains(out.String()+e.String(), first) || !strings.Contains(out.String()+e.String(), "select") {
		t.Fatalf("pull: code = %d, %s", code, e)
	}
	if got, _ := l.selected(); got.Path != second || got.Owner != "bob" {
		t.Errorf("selected = %+v", got)
	}
	if _, err := state.Load(first); err != nil {
		t.Error("the previous folder was touched")
	}
}

func TestCloneNoSelectAndFailedCloneLeaveTheSelection(t *testing.T) {
	srv := oneFile(t)
	l := newLab(t, srv)
	dir := filepath.Join(t.TempDir(), "A")
	if code, _, _ := l.run("", "clone", "V", dir, "--no-select"); code != 0 {
		t.Fatal("clone")
	}
	if _, err := l.selected(); !errors.Is(err, target.ErrNone) {
		t.Error("--no-select still selected")
	}
	enc := bytes.Repeat([]byte{0xff, 0xfe, 0x80, 0xc3, 0x01}, 20)
	bad := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: append([]byte{1}, enc...)}, {Path: "b.md", Data: append([]byte{2}, enc...)}})
	l2 := newLab(t, bad)
	if code, _, _ := l2.run("", "clone", "V", filepath.Join(t.TempDir(), "E")); code != 5 {
		t.Fatal("encrypted")
	}
	if _, err := l2.selected(); !errors.Is(err, target.ErrNone) {
		t.Error("a failed clone selected something")
	}
}

func TestCloneHelpShowsCloneNotPull(t *testing.T) {
	l := newLab(t, oneFile(t))
	_, out, _ := l.run("", "help")
	if !strings.Contains(out.String(), "pumice-cli clone") || strings.Contains(out.String(), "pumice-cli pull") {
		t.Errorf("usage:\n%s", out)
	}
}

// an Obsidian vault this tool never touched, like one the plugin has been syncing
func unlinkedVault(t *testing.T, srv *fakeserver.Server) (l *lab, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "Existing")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "mine.md"), []byte("local note"), 0o644)
	return newLab(t, srv, dir), dir
}

func TestSelectLinksAnExistingFolderThenSelectsIt(t *testing.T) {
	srv := oneFile(t)
	l, dir := unlinkedVault(t, srv)
	// 1 = server vault V, y = start the first sync
	code, _, e := l.run("1\ny\n", "select", "Existing")
	if code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if st, err := state.Load(dir); err != nil || st.Vault != "V" {
		t.Fatalf("state = %+v, %v", st, err)
	}
	if _, ok := srv.Get("mine.md"); !ok {
		t.Error("the local note was not uploaded")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "a.md")); err != nil || string(b) != plain {
		t.Error("the server note was not downloaded")
	}
	if got, err := l.selected(); err != nil || got.Path != dir || got.Vault != "V" {
		t.Errorf("selected = %+v, %v", got, err)
	}
}

func TestDecliningTheFirstSyncLinksAndSelectsNothing(t *testing.T) {
	srv := oneFile(t)
	l, dir := unlinkedVault(t, srv)
	code, _, e := l.run("1\nn\n", "select", "Existing")
	if code != 0 || len(srv.Pushes) != 0 {
		t.Fatalf("code = %d, pushes = %d, %s", code, len(srv.Pushes), e)
	}
	if _, err := state.Load(dir); err == nil {
		t.Error("a state file was created")
	}
	if _, err := l.selected(); !errors.Is(err, target.ErrNone) {
		t.Error("something was selected")
	}
}

func TestLinkingWithoutATerminalNeedsVaultAndYes(t *testing.T) {
	srv := oneFile(t)
	l, dir := unlinkedVault(t, srv)
	l.interactive = false
	if code, _, e := l.run("", "select", "Existing"); code != 2 || !strings.Contains(e.String(), "--vault") {
		t.Errorf("no --vault: code = %d, %s", code, e)
	}
	if code, _, _ := l.run("", "select", "Existing", "--vault", "V"); code != 2 {
		t.Errorf("no --yes: code = %d", code)
	}
	if len(srv.Pushes) != 0 || len(srv.Downloads) != 0 {
		t.Error("the server was touched before everything was given")
	}
	if code, _, e := l.run("", "select", "Existing", "--vault", "V", "--yes"); code != 0 {
		t.Fatalf("complete: code = %d, %s", code, e)
	}
	if got, _ := l.selected(); got.Path != dir {
		t.Errorf("selected = %+v", got)
	}
}

func TestLinkingFromTheNumberedList(t *testing.T) {
	srv := oneFile(t)
	l, dir := unlinkedVault(t, srv)
	if code, _, e := l.run("1\n1\ny\n", "select"); code != 0 { // folder 1, server vault 1, y
		t.Fatalf("code = %d, %s", code, e)
	}
	if got, _ := l.selected(); got.Path != dir {
		t.Errorf("selected = %+v", got)
	}
}

func TestLinkingRefusesAServerVaultAlreadyClonedElsewhere(t *testing.T) {
	srv := oneFile(t)
	root := t.TempDir()
	clone := filepath.Join(root, "Clone")
	link(t, clone, "V", "")
	loose := filepath.Join(root, "Loose")
	os.MkdirAll(loose, 0o755)
	l := newLab(t, srv, clone, loose)
	code, _, e := l.run("", "select", "Loose", "--vault", "V", "--yes")
	if code != 2 || !strings.Contains(e.String(), clone) {
		t.Fatalf("code = %d, %s", code, e)
	}
	if _, err := state.Load(loose); err == nil {
		t.Error("a state file was created")
	}
}

func TestLinkingNeedsALoginButSelectingALinkedFolderDoesNot(t *testing.T) {
	srv := oneFile(t)
	l, _ := unlinkedVault(t, srv)
	os.Remove(l.cfg)
	if code, _, _ := l.run("", "select", "Existing", "--vault", "V", "--yes"); code != 3 {
		t.Errorf("code = %d, want 3", code)
	}
	root := t.TempDir()
	linked := filepath.Join(root, "Linked")
	link(t, linked, "V", "")
	l2 := newLab(t, srv, linked)
	os.Remove(l2.cfg)
	if code, _, e := l2.run("", "select", "Linked"); code != 0 {
		t.Errorf("linked folder without login: code = %d, %s", code, e)
	}
}

func TestLinkingAnEncryptedVaultIsRefusedAndNotSelected(t *testing.T) {
	enc := bytes.Repeat([]byte{0xff, 0xfe, 0x80, 0xc3, 0x01}, 20)
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: append([]byte{1}, enc...)}, {Path: "b.md", Data: append([]byte{2}, enc...)}})
	l, dir := unlinkedVault(t, srv)
	l.interactive = false
	if code, _, _ := l.run("", "select", "Existing", "--vault", "V", "--yes"); code != 5 {
		t.Errorf("code = %d, want 5", code)
	}
	if len(srv.Pushes) != 0 {
		t.Error("something was uploaded to an encrypted vault")
	}
	if _, err := state.Load(dir); err == nil {
		t.Error("a state file was created")
	}
	if _, err := l.selected(); !errors.Is(err, target.ErrNone) {
		t.Error("selected")
	}
}

func TestVaultFlagIsOnlyForUnlinkedFolders(t *testing.T) {
	l, _, _ := twoLinked(t, oneFile(t))
	if code, _, _ := l.run("", "select", "Alpha", "--vault", "V", "--yes"); code != 2 {
		t.Errorf("code = %d", code)
	}
}

func TestLinkingThenReplacingAnExistingSelectionAsksOnce(t *testing.T) {
	srv := oneFile(t)
	root := t.TempDir()
	old := filepath.Join(root, "Old")
	link(t, old, "W", "")
	fresh := filepath.Join(root, "Fresh")
	os.MkdirAll(fresh, 0o755)
	l := newLab(t, srv, old, fresh)
	l.run("", "select", "Old", "--yes")
	// server vault 1 (V), y = first sync, n = do not switch
	code, _, e := l.run("1\ny\nn\n", "select", "Fresh")
	if code != 0 {
		t.Fatalf("code = %d, %s", code, e)
	}
	if _, err := state.Load(fresh); err != nil {
		t.Error("the link should stay even though the switch was declined")
	}
	if got, _ := l.selected(); got.Path != old {
		t.Errorf("selection = %+v", got)
	}
}

func TestLinkingWarnsAboutTheObsidianPlugin(t *testing.T) {
	srv := oneFile(t)
	l, dir := unlinkedVault(t, srv)
	os.MkdirAll(filepath.Join(dir, ".obsidian", "plugins", "pumice"), 0o755)
	_, _, e := l.run("1\ny\n", "select", "Existing")
	if !strings.Contains(e.String(), "플러그인") {
		t.Errorf("no warning:\n%s", e)
	}
	l2, _ := unlinkedVault(t, oneFile(t))
	_, _, e = l2.run("1\ny\n", "select", "Existing")
	if strings.Contains(e.String(), "플러그인으로도") {
		t.Error("warned without a plugin folder")
	}
}
