package pull

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/search5/pumice-cli/internal/fakeserver"
	"github.com/search5/pumice-cli/internal/state"
)

func opts(f *fakeserver.Server, dest string) Options {
	return Options{
		WSURL: f.WSURL(), Token: f.Token, Vault: "Obsidian", Dest: dest,
		IncludeHidden: true, GOOS: runtime.GOOS, Progress: &bytes.Buffer{},
		Sleep: func(time.Duration) {}, DeviceName: "pumice-cli@test", Username: "alice",
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPullIntoEmptyFolder(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{
		{Path: "a.md", Data: []byte("hello"), MtimeMs: 1_700_000_000_000},
		{Path: "폴더/노트.md", Data: []byte("한글 내용"), MtimeMs: 1_600_000_000_000},
		{Path: "empty.md", Data: []byte{}, MtimeMs: 1_500_000_000_000},
		{Path: "gone.md", Data: []byte("x"), Deleted: true},
		{Path: ".obsidian/app.json", Data: []byte("{}"), MtimeMs: 1_400_000_000_000},
	})
	dest := filepath.Join(t.TempDir(), "vault")
	res, err := Run(context.Background(), opts(f, dest))
	if err != nil {
		t.Fatal(err)
	}
	if res.Downloaded != 4 || len(res.Failed) != 0 || len(res.Rejected) != 0 {
		t.Fatalf("res = %+v", res)
	}
	if read(t, filepath.Join(dest, "a.md")) != "hello" || read(t, filepath.Join(dest, "폴더", "노트.md")) != "한글 내용" {
		t.Error("contents differ")
	}
	if _, err := os.Stat(filepath.Join(dest, "empty.md")); err != nil {
		t.Error("empty file missing")
	}
	if _, err := os.Stat(filepath.Join(dest, "gone.md")); err == nil {
		t.Error("a deleted entry must not be created")
	}
	fi, _ := os.Stat(filepath.Join(dest, "a.md"))
	if fi.ModTime().UnixMilli() != 1_700_000_000_000 {
		t.Errorf("mtime = %d", fi.ModTime().UnixMilli())
	}
	if len(f.Inits) != 1 || f.Inits[0]["token"] != "secret-token" || f.Inits[0]["vaultId"] != "Obsidian" || f.Inits[0]["vaultOwner"] != "" {
		t.Errorf("init = %v", f.Inits)
	}
	if lf, _ := f.Deltas[0]["localFiles"].([]any); len(lf) != 0 {
		t.Errorf("localFiles = %v, want empty", lf)
	}
	if left, _ := filepath.Glob(filepath.Join(dest, "*.tmp")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestSecondRunSkipsEverythingWithoutDownloading(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("1")}, {Path: "b/c.md", Data: []byte("2")}})
	dest := t.TempDir()
	if _, err := Run(context.Background(), opts(f, dest)); err != nil {
		t.Fatal(err)
	}
	before := len(f.Downloads)
	res, err := Run(context.Background(), opts(f, dest))
	if err != nil {
		t.Fatal(err)
	}
	if res.Same != 2 || res.Downloaded != 0 || len(f.Downloads) != before {
		t.Fatalf("res = %+v, downloads %d -> %d", res, before, len(f.Downloads))
	}
}

func TestPartialRunFetchesOnlyMissingAndRespectsOverwrite(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{
		{Path: "same.md", Data: []byte("same")},
		{Path: "diff.md", Data: []byte("server")},
		{Path: "new.md", Data: []byte("new")},
	})
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "same.md"), []byte("same"), 0o644)
	os.WriteFile(filepath.Join(dest, "diff.md"), []byte("local edit"), 0o644)

	res, err := Run(context.Background(), opts(f, dest))
	if err != nil {
		t.Fatal(err)
	}
	if res.Same != 1 || res.Different != 1 || res.Downloaded != 1 {
		t.Fatalf("res = %+v", res)
	}
	if read(t, filepath.Join(dest, "diff.md")) != "local edit" {
		t.Error("a different local file must be kept without --overwrite")
	}
	if len(f.Downloads) != 1 || len(f.Downloads[0]) != 1 || f.Downloads[0][0] != "new.md" {
		t.Errorf("downloads = %v", f.Downloads)
	}

	o := opts(f, dest)
	o.Overwrite = true
	res, err = Run(context.Background(), o)
	if err != nil || res.Downloaded != 1 {
		t.Fatalf("overwrite res = %+v, %v", res, err)
	}
	if read(t, filepath.Join(dest, "diff.md")) != "server" {
		t.Error("--overwrite should replace the file")
	}
}

func TestHashMismatchIsNotSavedAndRetried(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{
		{Path: "flaky.md", Data: []byte("ok"), FailTimes: 1},
		{Path: "broken.md", Data: []byte("bad"), WireHash: strings.Repeat("f", 64)},
	})
	dest := t.TempDir()
	res, err := Run(context.Background(), opts(f, dest))
	if err != nil {
		t.Fatal(err)
	}
	if res.Downloaded != 1 || len(res.Failed) != 1 || res.Failed[0] != "broken.md" {
		t.Fatalf("res = %+v", res)
	}
	if read(t, filepath.Join(dest, "flaky.md")) != "ok" {
		t.Error("flaky file should succeed on retry")
	}
	if _, err := os.Stat(filepath.Join(dest, "broken.md")); err == nil {
		t.Error("a file that fails verification must not be saved")
	}
	if left, _ := filepath.Glob(filepath.Join(dest, ".pumice-cli-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	if len(f.Downloads) != 3 { // first pass + two retries of the failed paths
		t.Errorf("download requests = %d, want 3", len(f.Downloads))
	}
}

func TestBatchesOfFiftyOneAtATime(t *testing.T) {
	var files []fakeserver.File
	for i := 0; i < 120; i++ {
		files = append(files, fakeserver.File{Path: fmt.Sprintf("n%03d.md", i), Data: []byte{byte(i)}})
	}
	f := fakeserver.New(t, files)
	res, err := Run(context.Background(), opts(f, t.TempDir()))
	if err != nil || res.Downloaded != 120 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if len(f.Downloads) != 3 || len(f.Downloads[0]) != 50 || len(f.Downloads[1]) != 50 || len(f.Downloads[2]) != 20 {
		sizes := []int{}
		for _, d := range f.Downloads {
			sizes = append(sizes, len(d))
		}
		t.Errorf("batch sizes = %v", sizes)
	}
}

func TestMultiFrameFileIsJoined(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 1000)
	f := fakeserver.New(t, []fakeserver.File{{Path: "big.md", Data: data, Chunks: 7}})
	dest := t.TempDir()
	if res, err := Run(context.Background(), opts(f, dest)); err != nil || res.Downloaded != 1 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if read(t, filepath.Join(dest, "big.md")) != string(data) {
		t.Error("chunks not joined correctly")
	}
}

func TestExcludeHiddenAndOwnerPassThrough(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{{Path: ".obsidian/app.json", Data: []byte("{}")}, {Path: "a.md", Data: []byte("a")}, {Path: "x/.hidden/y.md", Data: []byte("y")}})
	o := opts(f, t.TempDir())
	o.IncludeHidden = false
	o.Owner = "bob"
	res, err := Run(context.Background(), o)
	if err != nil || res.Downloaded != 1 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if f.Inits[0]["vaultOwner"] != "bob" {
		t.Errorf("vaultOwner = %v", f.Inits[0]["vaultOwner"])
	}
	for _, d := range f.Downloads {
		for _, p := range d {
			if strings.Contains(p, ".") && strings.HasPrefix(p, ".") || strings.Contains(p, "/.") {
				t.Errorf("hidden path requested: %s", p)
			}
		}
	}
}

func TestUnsafePathsAreRejectedAndOthersStillDownload(t *testing.T) {
	base := t.TempDir()
	dest := filepath.Join(base, "vault")
	f := fakeserver.New(t, []fakeserver.File{
		{Path: "../escape.md", Data: []byte("x")},
		{Path: "/abs.md", Data: []byte("x")},
		{Path: "a/../../escape2.md", Data: []byte("x")},
		{Path: `back\slash.md`, Data: []byte("x")},
		{Path: "fine.md", Data: []byte("ok")},
	})
	res, err := Run(context.Background(), opts(f, dest))
	if err != nil {
		t.Fatal(err)
	}
	if res.Downloaded != 1 || len(res.Rejected) != 4 {
		t.Fatalf("res = %+v", res)
	}
	entries, _ := os.ReadDir(base)
	if len(entries) != 1 || entries[0].Name() != "vault" {
		t.Errorf("something was written outside the destination: %v", entries)
	}
	for _, d := range f.Downloads {
		if len(d) != 1 || d[0] != "fine.md" {
			t.Errorf("unsafe path requested: %v", d)
		}
	}
}

func TestWindowsRulesApplyByGOOS(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{{Path: "고해성사란 무엇인가?.md", Data: []byte("q")}, {Path: "ok.md", Data: []byte("o")}})
	o := opts(f, t.TempDir())
	o.GOOS = "windows"
	res, err := Run(context.Background(), o)
	if err != nil || res.Downloaded != 1 || len(res.Rejected) != 1 || !strings.Contains(res.Rejected[0].Reason, "윈도우") {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestCaseCollisionOnCaseInsensitiveSystems(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{{Path: "Note.md", Data: []byte("1")}, {Path: "note.md", Data: []byte("2")}})
	o := opts(f, t.TempDir())
	o.GOOS = "darwin"
	res, err := Run(context.Background(), o)
	if err != nil || res.Downloaded != 1 || len(res.Rejected) != 1 || res.Rejected[0].Path != "note.md" {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestSymlinkedFolderIsNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	dest := t.TempDir()
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(dest, "link"))
	f := fakeserver.New(t, []fakeserver.File{{Path: "link/x.md", Data: []byte("x")}, {Path: "ok.md", Data: []byte("o")}})
	res, err := Run(context.Background(), opts(f, dest))
	if err != nil || res.Downloaded != 1 || len(res.Rejected) != 1 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Error("wrote through the symlink")
	}
}

func TestAuthFailureIsAnAuthError(t *testing.T) {
	f := fakeserver.New(t, nil)
	o := opts(f, t.TempDir())
	o.Token = "wrong-token-value"
	_, err := Run(context.Background(), o)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if strings.Contains(err.Error(), "wrong-token-value") {
		t.Error("the token must not appear in errors")
	}
}

func TestServerErrorFrameIsReported(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("a")}})
	f.ErrorOn, f.ErrorCode = "delta_req", "PERMISSION_DENIED"
	_, err := Run(context.Background(), opts(f, t.TempDir()))
	if err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") {
		t.Fatalf("err = %v", err)
	}
	if errors.Is(err, ErrAuth) {
		t.Error("PERMISSION_DENIED is not a login problem")
	}
}

func TestUnreachableServerIsAConnectError(t *testing.T) {
	o := Options{WSURL: "ws://127.0.0.1:1/ws", Token: "t", Vault: "v", Dest: t.TempDir(), GOOS: "linux", Progress: &bytes.Buffer{}, Sleep: func(time.Duration) {}}
	_, err := Run(context.Background(), o)
	if !errors.Is(err, ErrConnect) {
		t.Fatalf("err = %v, want ErrConnect", err)
	}
}

func TestPullRecordsStateForMatchingFilesOnly(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{
		{Path: "new.md", Data: []byte("new")},
		{Path: "same.md", Data: []byte("same")},
		{Path: "diff.md", Data: []byte("server")},
	})
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "same.md"), []byte("same"), 0o644)
	os.WriteFile(filepath.Join(dest, "diff.md"), []byte("local"), 0o644)
	o := opts(f, dest)
	o.Owner = "bob"
	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Vault != "Obsidian" || st.Owner != "bob" {
		t.Errorf("state = %+v", st)
	}
	if st.Files["new.md"].Hash != fakeserver.Sum([]byte("new")) || st.Files["same.md"].Hash != fakeserver.Sum([]byte("same")) {
		t.Errorf("files = %+v", st.Files)
	}
	if _, ok := st.Files["diff.md"]; ok {
		t.Error("a file with different content must not be recorded as synced")
	}
}

var cipherLike = bytes.Repeat([]byte{0xff, 0xfe, 0x80, 0xc3, 0x01}, 20)

func encryptedVault(n int) []fakeserver.File {
	var fs []fakeserver.File
	for i := 0; i < n; i++ {
		fs = append(fs, fakeserver.File{Path: fmt.Sprintf("n%02d.md", i), Data: append([]byte{byte(i)}, cipherLike...)})
	}
	return fs
}

func TestEncryptedVaultIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	f := fakeserver.New(t, append(encryptedVault(12), fakeserver.File{Path: "img.png", Data: []byte{1, 2, 3}}))
	dest := filepath.Join(t.TempDir(), "vault")
	_, err := Run(context.Background(), opts(f, dest))
	if !errors.Is(err, ErrEncrypted) {
		t.Fatalf("err = %v, want ErrEncrypted", err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Errorf("something was written: %v", entries)
	}
	if len(f.Downloads) != 1 || len(f.Downloads[0]) > 5 {
		t.Errorf("only a small sample may be read, got %v", f.Downloads)
	}
}

func TestPlainVaultAndVaultsWithoutNotesPass(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{
		{Path: "a.md", Data: []byte("# a plain note that is longer than twenty-eight bytes")},
		{Path: "pic.png", Data: cipherLike}, // binary by nature: only notes count
	})
	if res, err := Run(context.Background(), opts(f, t.TempDir())); err != nil || res.Downloaded != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	g := fakeserver.New(t, []fakeserver.File{{Path: "pic.png", Data: cipherLike}})
	if res, err := Run(context.Background(), opts(g, t.TempDir())); err != nil || res.Downloaded != 1 {
		t.Fatalf("no-notes res = %+v, err = %v", res, err)
	}
}

func TestPullRecordsThatTheVaultIsPlain(t *testing.T) {
	f := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("# a plain note that is longer than twenty-eight bytes")}})
	dest := t.TempDir()
	if _, err := Run(context.Background(), opts(f, dest)); err != nil {
		t.Fatal(err)
	}
	if st, _ := state.Load(dest); st == nil || !st.Plain {
		t.Errorf("state = %+v", st)
	}
}
