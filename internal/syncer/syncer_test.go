package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/search5/pumice-cli/internal/fakeserver"
	"github.com/search5/pumice-cli/internal/pull"
	"github.com/search5/pumice-cli/internal/state"
)

const newer = 4_000_000_000_000 // a modification time far in the future: "edited later than anything"

func opts(srv *fakeserver.Server, dir string) Options {
	return Options{
		WSURL: srv.WSURL(), Token: srv.Token, Vault: "V", Dest: dir, GOOS: runtime.GOOS,
		Hostname: "pc", Username: "alice", DeviceName: "pumice-cli@pc",
		Conflict: ServerWins,
		Progress: &bytes.Buffer{}, Sleep: func(time.Duration) {},
		Now: func() time.Time { return time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC) },
	}
}

// pulled seeds the server, then pulls it into a fresh folder: the starting point of most tests.
func pulled(t *testing.T, files ...fakeserver.File) (*fakeserver.Server, string) {
	t.Helper()
	srv := fakeserver.New(t, files)
	dir := t.TempDir()
	_, err := pull.Run(context.Background(), pull.Options{
		WSURL: srv.WSURL(), Token: srv.Token, Vault: "V", Dest: dir, IncludeHidden: true, GOOS: runtime.GOOS,
		Progress: &bytes.Buffer{}, Sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, dir
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// edit writes content and stamps the file as modified at mtimeMs.
func edit(t *testing.T, dir, rel, content string, mtimeMs int64) {
	t.Helper()
	write(t, dir, rel, content)
	tm := time.UnixMilli(mtimeMs)
	if err := os.Chtimes(filepath.Join(dir, filepath.FromSlash(rel)), tm, tm); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

func run(t *testing.T, srv *fakeserver.Server, dir string) Result {
	t.Helper()
	res, err := Run(context.Background(), opts(srv, dir))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func serverText(t *testing.T, srv *fakeserver.Server, path string) string {
	t.Helper()
	b, ok := srv.Get(path)
	if !ok {
		t.Fatalf("server has no live %s", path)
	}
	return string(b)
}

func backups(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == state.DirName {
			return filepath.SkipDir
		}
		if err == nil && !d.IsDir() && strings.Contains(d.Name(), ".sync-conflict-") {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func quiet(r Result) bool {
	return r.Uploaded+r.Downloaded+r.Deleted+r.Merged+r.ConflictBackups+r.RestoredDeletions+len(r.Failed) == 0
}

func lines(s ...string) string { return strings.Join(s, "\n") }

func TestSyncRightAfterPullDoesNothingAndStoresTheCursor(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a")}, fakeserver.File{Path: "d/b.md", Data: []byte("b")})
	res := run(t, srv, dir)
	if !quiet(res) || len(srv.Pushes) != 0 {
		t.Fatalf("res = %+v, pushes = %d", res, len(srv.Pushes))
	}
	st, _ := state.Load(dir)
	id, _ := srv.Cursor()
	if st.SyncedChangeID != id || st.SyncedChangeStamp == nil {
		t.Fatalf("cursor = %d/%v, want %d", st.SyncedChangeID, st.SyncedChangeStamp, id)
	}
	run(t, srv, dir)
	last := srv.Deltas[len(srv.Deltas)-1]
	if last["syncedChangeId"] == nil {
		t.Error("the stored cursor was not sent")
	}
}

func TestNewAndEditedFilesAreUploadedAndServerEditsAreDownloaded(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "mine.md", Data: []byte("v1"), MtimeMs: 1000}, fakeserver.File{Path: "theirs.md", Data: []byte("v1"), MtimeMs: 1000})
	write(t, dir, "new/x.md", "fresh")
	edit(t, dir, "mine.md", "v2 local", newer)
	srv.Put("theirs.md", []byte("v2 server"), newer)
	res := run(t, srv, dir)
	if res.Uploaded != 2 || res.Downloaded != 1 || len(backups(t, dir)) != 0 {
		t.Fatalf("res = %+v, backups = %v", res, backups(t, dir))
	}
	if serverText(t, srv, "new/x.md") != "fresh" || serverText(t, srv, "mine.md") != "v2 local" || read(t, dir, "theirs.md") != "v2 server" {
		t.Error("contents not exchanged")
	}
	if res2 := run(t, srv, dir); !quiet(res2) || len(srv.Pushes) != 2 {
		t.Errorf("second run = %+v, pushes = %d", res2, len(srv.Pushes))
	}
}

func TestLocalDeleteGoesToTheServerWithItsBaseHash(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "gone.md", Data: []byte("1")}, fakeserver.File{Path: "keep.md", Data: []byte("2")})
	os.Remove(filepath.Join(dir, "gone.md"))
	res := run(t, srv, dir)
	if res.Deleted != 1 {
		t.Fatalf("res = %+v", res)
	}
	if _, ok := srv.Get("gone.md"); ok {
		t.Error("server still has gone.md")
	}
	var sent map[string]any
	for _, x := range srv.Deltas[len(srv.Deltas)-1]["localFiles"].([]any) {
		if m := x.(map[string]any); m["path"] == "gone.md" {
			sent = m
		}
	}
	h := fakeserver.Sum([]byte("1"))
	if sent == nil || sent["isDeleted"] != true || sent["baseHash"] != h || sent["localHash"] != h {
		t.Errorf("tombstone = %v", sent)
	}
	if st, _ := state.Load(dir); func() bool { _, ok := st.Files["gone.md"]; return ok }() {
		t.Error("the confirmed delete must leave the state")
	}
	if !quiet(run(t, srv, dir)) {
		t.Error("second run should be quiet")
	}
}

func TestServerDeleteMovesTheLocalFileToTheTrash(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "d/old.md", Data: []byte("old"), MtimeMs: 1000}, fakeserver.File{Path: "keep.md", Data: []byte("k"), MtimeMs: 1000})
	srv.Remove("d/old.md")
	res := run(t, srv, dir)
	if res.Deleted != 1 || exists(dir, "d/old.md") || exists(dir, "d") {
		t.Fatalf("res = %+v", res)
	}
	var found string
	filepath.WalkDir(filepath.Join(dir, state.DirName, "trash"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "old.md" {
			found = p
		}
		return nil
	})
	if found == "" {
		t.Fatal("the deleted file was not kept in the trash")
	}
	if len(backups(t, dir)) != 0 {
		t.Errorf("an unchanged file needs no backup: %v", backups(t, dir))
	}
	if !quiet(run(t, srv, dir)) {
		t.Error("second run should be quiet")
	}
}

func TestFileEditedAfterTheServerDeletedItIsUploadedAgain(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "n.md", Data: []byte("base"), MtimeMs: 1000})
	srv.Remove("n.md")
	edit(t, dir, "n.md", "I kept working", newer)
	res := run(t, srv, dir)
	if res.Uploaded != 1 || res.Deleted != 0 {
		t.Fatalf("res = %+v", res)
	}
	if serverText(t, srv, "n.md") != "I kept working" || read(t, dir, "n.md") != "I kept working" {
		t.Error("the local edit must survive")
	}
}

func TestRefusedDeleteRestoresTheServerVersion(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "n.md", Data: []byte("base"), MtimeMs: 1000})
	os.Remove(filepath.Join(dir, "n.md"))
	srv.Put("n.md", []byte("changed elsewhere"), 2000)
	res := run(t, srv, dir)
	if res.RestoredDeletions != 1 || res.Deleted != 0 {
		t.Fatalf("res = %+v", res)
	}
	if read(t, dir, "n.md") != "changed elsewhere" || serverText(t, srv, "n.md") != "changed elsewhere" {
		t.Error("the refused delete must bring the server's version back")
	}
}

func TestUnsyncedLocalEditsAreBackedUpBeforeAServerDeletion(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "n.md", Data: []byte("base"), MtimeMs: newer - 10})
	srv.RemoveAt("n.md", newer) // deleted later than the local edit below
	edit(t, dir, "n.md", "edited before it was deleted", newer-5)
	res := run(t, srv, dir)
	if res.Deleted != 1 || exists(dir, "n.md") {
		t.Fatalf("res = %+v", res)
	}
	b := backups(t, dir)
	if len(b) != 1 || !strings.HasPrefix(b[0], "n.sync-conflict-") || read(t, dir, b[0]) != "edited before it was deleted" {
		t.Fatalf("backups = %v", b)
	}
}

func TestEditsOnDifferentLinesAreMergedAndUploadedNextTime(t *testing.T) {
	base := lines("one", "two", "three", "four", "five")
	srv, dir := pulled(t, fakeserver.File{Path: "n.md", Data: []byte(base), MtimeMs: 1000})
	edit(t, dir, "n.md", lines("ONE local", "two", "three", "four", "five"), 2000)
	srv.Put("n.md", []byte(lines("one", "two", "three", "four", "FIVE remote")), 3000)
	res := run(t, srv, dir)
	if res.Merged != 1 || res.ConflictBackups != 0 || len(backups(t, dir)) != 0 {
		t.Fatalf("res = %+v, backups = %v", res, backups(t, dir))
	}
	want := lines("ONE local", "two", "three", "four", "FIVE remote")
	if read(t, dir, "n.md") != want {
		t.Fatalf("merged = %q", read(t, dir, "n.md"))
	}
	if len(srv.Pushes) != 0 {
		t.Error("the merged file reaches the server on the next run, as with the plugin")
	}
	res = run(t, srv, dir)
	if res.Uploaded != 1 || serverText(t, srv, "n.md") != want {
		t.Fatalf("second res = %+v, server = %q", res, serverText(t, srv, "n.md"))
	}
}

func TestEditsOnTheSameLineLeaveMarkersAndABackup(t *testing.T) {
	base := lines("one", "two", "three")
	srv, dir := pulled(t, fakeserver.File{Path: "n.md", Data: []byte(base), MtimeMs: 1000})
	edit(t, dir, "n.md", lines("one", "mine", "three"), 2000)
	srv.Put("n.md", []byte(lines("one", "theirs", "three")), 3000)
	res := run(t, srv, dir)
	if res.ConflictBackups != 1 || res.Merged != 0 {
		t.Fatalf("res = %+v", res)
	}
	got := read(t, dir, "n.md")
	if !strings.Contains(got, "<<<<<<< local") || !strings.Contains(got, "mine") || !strings.Contains(got, "theirs") || !strings.Contains(got, ">>>>>>> remote") {
		t.Errorf("merged = %q", got)
	}
	b := backups(t, dir)
	if len(b) != 1 || read(t, dir, b[0]) != lines("one", "mine", "three") {
		t.Errorf("backups = %v", b)
	}
}

func TestNonTextAndBaselessFilesFollowTheConflictSetting(t *testing.T) {
	setup := func() (*fakeserver.Server, string) {
		srv, dir := pulled(t,
			fakeserver.File{Path: "pic.png", Data: []byte{1, 2, 3}, MtimeMs: 1000},
			fakeserver.File{Path: "n.md", Data: []byte("base"), MtimeMs: 1000})
		edit(t, dir, "pic.png", string([]byte{9, 9, 9}), 2000)
		srv.Put("pic.png", []byte{4, 5, 6}, 3000)
		// a text file whose merge base is unknown: forget what the state knew
		st, _ := state.Load(dir)
		delete(st.Files, "n.md")
		st.Save(dir)
		edit(t, dir, "n.md", "local text", 2000)
		srv.Put("n.md", []byte("server text"), 3000)
		return srv, dir
	}

	srv, dir := setup()
	res := run(t, srv, dir)
	if res.ConflictBackups != 2 || read(t, dir, "pic.png") != string([]byte{4, 5, 6}) || read(t, dir, "n.md") != "server text" {
		t.Fatalf("server-wins: res = %+v", res)
	}
	b := backups(t, dir)
	if len(b) != 2 {
		t.Fatalf("backups = %v", b)
	}
	for _, name := range b {
		got := read(t, dir, name)
		if got != string([]byte{9, 9, 9}) && got != "local text" {
			t.Errorf("backup %s holds %q, want the local version", name, got)
		}
	}

	srv, dir = setup()
	o := opts(srv, dir)
	o.Conflict = ClientWins
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.ConflictBackups != 2 || read(t, dir, "pic.png") != string([]byte{9, 9, 9}) || read(t, dir, "n.md") != "local text" {
		t.Fatalf("client-wins: res = %+v", res)
	}
	for _, name := range backups(t, dir) {
		got := read(t, dir, name)
		if got != string([]byte{4, 5, 6}) && got != "server text" {
			t.Errorf("backup %s holds %q, want the server version", name, got)
		}
	}
}

func TestIgnoredAndHiddenPathsAreLeftAlone(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a")})
	write(t, dir, ".obsidian/workspace.json", "{}")
	write(t, dir, ".trash/old.md", "x")
	write(t, dir, ".obsidian/app.json", "{}")
	write(t, dir, "private/x.md", "x")
	srv.Put("private/y.md", []byte("y"), newer)
	o := opts(srv, dir)
	o.Ignore = []string{"private"}
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Uploaded != 0 || res.Downloaded != 0 || len(srv.Pushes) != 0 || exists(dir, "private/y.md") {
		t.Fatalf("res = %+v", res)
	}
}

func TestFilesPulledFromHiddenFoldersKeepBeingTracked(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: ".obsidian/app.json", Data: []byte(`{"a":1}`), MtimeMs: 1000})
	if res := run(t, srv, dir); !quiet(res) {
		t.Fatalf("an untouched pulled hidden file must not be downloaded again: %+v", res)
	}
	edit(t, dir, ".obsidian/app.json", `{"a":2}`, newer)
	if res := run(t, srv, dir); res.Uploaded != 1 {
		t.Fatalf("res = %+v", res)
	}
}

func TestBookmarksAndPluginsAreLeftToObsidian(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a")},
		fakeserver.File{Path: ".obsidian/bookmarks.json", Data: []byte(`{"items":[]}`), MtimeMs: 1000},
		fakeserver.File{Path: ".obsidian/plugins/p/main.js", Data: []byte("code"), MtimeMs: 1000})
	edit(t, dir, ".obsidian/bookmarks.json", `{"items":[1]}`, newer)
	edit(t, dir, ".obsidian/plugins/p/main.js", "changed", newer)
	write(t, dir, ".obsidian/plugins/q/main.js", "new local plugin")
	srv.Put(".obsidian/plugins/p/data.json", []byte("server"), newer)
	srv.Put(".obsidian/community-plugins.json", []byte("[]"), newer)
	res := run(t, srv, dir)
	if !quiet(res) || len(srv.Pushes) != 0 {
		t.Fatalf("res = %+v, pushes = %+v", res, srv.Pushes)
	}
	if exists(dir, ".obsidian/plugins/p/data.json") || exists(dir, ".obsidian/community-plugins.json") {
		t.Error("server-side bookmark or plugin files must not be downloaded")
	}
	os.Remove(filepath.Join(dir, ".obsidian/plugins/p/main.js"))
	if res := run(t, srv, dir); res.Deleted != 0 || len(srv.Live()) != 5 {
		t.Errorf("a deleted plugin file must not be deleted on the server: %+v", res)
	}
}

func TestFailedDownloadKeepsTheCursorBack(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a"), MtimeMs: 1000})
	before, _ := state.Load(dir)
	srv.Put("a.md", []byte("a2"), newer)
	srv.Put("b.md", []byte("b"), newer)
	srv.BreakDownload("b.md")
	res := run(t, srv, dir)
	if len(res.Failed) != 1 || res.Failed[0] != "b.md" {
		t.Fatalf("res = %+v", res)
	}
	after, _ := state.Load(dir)
	if after.SyncedChangeID != before.SyncedChangeID {
		t.Errorf("cursor moved from %d to %d despite a failed download", before.SyncedChangeID, after.SyncedChangeID)
	}
	srv.FixDownload("b.md")
	res = run(t, srv, dir)
	if len(res.Failed) != 0 || read(t, dir, "b.md") != "b" {
		t.Fatalf("second res = %+v", res)
	}
	if st, _ := state.Load(dir); st.SyncedChangeID == before.SyncedChangeID {
		t.Error("the cursor should move once everything was applied")
	}
}

func TestFailedUploadIsRetriedAndKeepsTheCursorBack(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a")})
	before, _ := state.Load(dir)
	write(t, dir, "bad.md", "x")
	write(t, dir, "good.md", "y")
	srv.FailPush["bad.md"] = true
	res := run(t, srv, dir)
	if res.Uploaded != 1 || len(res.Failed) != 1 || res.Failed[0] != "bad.md" {
		t.Fatalf("res = %+v", res)
	}
	if st, _ := state.Load(dir); st.SyncedChangeID != before.SyncedChangeID {
		t.Error("the cursor must not move past a failed upload")
	}
	delete(srv.FailPush, "bad.md")
	if res = run(t, srv, dir); res.Uploaded != 1 || len(res.Failed) != 0 || serverText(t, srv, "bad.md") != "x" {
		t.Fatalf("second res = %+v", res)
	}
}

func TestLocalFileChangedBeforeTheOverwriteIsKeptAndHoldsTheCursor(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "n.md", Data: []byte("base"), MtimeMs: 1000})
	before, _ := state.Load(dir)
	srv.Put("n.md", []byte("server edit"), newer)
	o := opts(srv, dir)
	o.BeforeReplace = func(rel string) { write(t, dir, rel, "typed just now") }
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, dir, "n.md") != "typed just now" || res.Skipped != 1 {
		t.Fatalf("content = %q, res = %+v", read(t, dir, "n.md"), res)
	}
	if st, _ := state.Load(dir); st.SyncedChangeID != before.SyncedChangeID {
		t.Error("the cursor must stay behind a skipped download")
	}
}

func manyFiles(n int) []fakeserver.File {
	var fs []fakeserver.File
	for i := 0; i < n; i++ {
		fs = append(fs, fakeserver.File{Path: fmt.Sprintf("n%02d.md", i), Data: []byte{byte('a' + i%26), byte(i)}})
	}
	return fs
}

func removeAllNotes(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func TestMassDeleteProtection(t *testing.T) {
	srv, dir := pulled(t, manyFiles(30)...)
	removeAllNotes(dir)
	deltas := len(srv.Deltas)
	if _, err := Run(context.Background(), opts(srv, dir)); !errors.Is(err, ErrMassDelete) {
		t.Fatalf("err = %v, want ErrMassDelete", err)
	}
	if len(srv.Live()) != 30 || len(srv.Deltas) != deltas {
		t.Errorf("the server must not be contacted for deletes: live=%d", len(srv.Live()))
	}
	o := opts(srv, dir)
	o.AllowMassDelete = true
	res, err := Run(context.Background(), o)
	if err != nil || res.Deleted != 30 || len(srv.Live()) != 0 {
		t.Fatalf("res = %+v, err = %v, live = %d", res, err, len(srv.Live()))
	}
}

func TestAFewDeletionsAreNotMassDeletes(t *testing.T) {
	srv, dir := pulled(t, manyFiles(12)...)
	removeAllNotes(dir)
	if res := run(t, srv, dir); res.Deleted != 12 {
		t.Fatalf("res = %+v", res)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a"), MtimeMs: 1000}, fakeserver.File{Path: "b.md", Data: []byte("b"), MtimeMs: 1000}, fakeserver.File{Path: "c.md", Data: []byte("c")})
	write(t, dir, "new.md", "n")
	edit(t, dir, "a.md", "a2", newer)
	srv.Put("b.md", []byte("b2"), newer)
	os.Remove(filepath.Join(dir, "c.md"))
	before, _ := os.ReadFile(filepath.Join(dir, ".pumice-cli", "state.json"))
	o := opts(srv, dir)
	o.DryRun = true
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(srv.Pushes) != 0 || read(t, dir, "b.md") != "b" || serverText(t, srv, "c.md") != "c" {
		t.Error("dry run changed something")
	}
	after, _ := os.ReadFile(filepath.Join(dir, ".pumice-cli", "state.json"))
	if !bytes.Equal(before, after) {
		t.Error("dry run rewrote the state file")
	}
	joined := strings.Join(res.Plan, "\n")
	for _, want := range []string{"올리기: new.md", "올리기: a.md", "받기: b.md", "서버 삭제: c.md"} {
		if !strings.Contains(joined, want) {
			t.Errorf("plan lacks %q:\n%s", want, joined)
		}
	}
}

func TestLockedFolderIsNotSynced(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a")})
	os.WriteFile(filepath.Join(dir, ".pumice-cli", "lock"), []byte("123"), 0o644)
	if _, err := Run(context.Background(), opts(srv, dir)); !errors.Is(err, state.ErrLocked) {
		t.Fatalf("err = %v", err)
	}
	os.Remove(filepath.Join(dir, ".pumice-cli", "lock"))
	run(t, srv, dir)
	if exists(dir, ".pumice-cli/lock") {
		t.Error("lock left behind")
	}
}

func TestFirstSyncWithoutStateNeedsAVault(t *testing.T) {
	srv := fakeserver.New(t, []fakeserver.File{{Path: "server-only.md", Data: []byte("s")}})
	dir := t.TempDir()
	write(t, dir, "local-only.md", "l")
	o := opts(srv, dir)
	o.Vault = ""
	if _, err := Run(context.Background(), o); !errors.Is(err, ErrNoVault) {
		t.Fatalf("err = %v, want ErrNoVault", err)
	}
	res := run(t, srv, dir)
	if res.Uploaded != 1 || res.Downloaded != 1 || serverText(t, srv, "local-only.md") != "l" || read(t, dir, "server-only.md") != "s" {
		t.Fatalf("res = %+v", res)
	}
}

func TestEncryptedVaultIsRefusedBySync(t *testing.T) {
	enc := bytes.Repeat([]byte{0xff, 0xfe, 0x80, 0xc3, 0x01}, 20)
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: append([]byte{1}, enc...)}, {Path: "b.md", Data: append([]byte{2}, enc...)}})
	dir := t.TempDir()
	write(t, dir, "mine.md", "plain local note")
	if _, err := Run(context.Background(), opts(srv, dir)); !errors.Is(err, pull.ErrEncrypted) {
		t.Fatalf("err = %v, want ErrEncrypted", err)
	}
	if len(srv.Pushes) != 0 || exists(dir, "a.md") {
		t.Error("nothing may be uploaded or saved for an encrypted vault")
	}
}

func TestPlainCheckIsNotRepeatedOnceRecorded(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a plain note that is longer than twenty-eight bytes")})
	before := len(srv.Downloads)
	run(t, srv, dir)
	if len(srv.Downloads) != before {
		t.Errorf("sync downloaded again to re-check: %d -> %d", before, len(srv.Downloads))
	}
}

func TestServerRejectedPathsAreReportedNotCountedAsFailures(t *testing.T) {
	srv, dir := pulled(t, fakeserver.File{Path: "a.md", Data: []byte("a")})
	srv.RejectPath = "odd.md"
	write(t, dir, "odd.md", "x")
	res := run(t, srv, dir)
	if len(res.Failed) != 0 || len(res.Rejected) != 1 || res.Rejected[0].Path != "odd.md" {
		t.Fatalf("res = %+v", res)
	}
}
