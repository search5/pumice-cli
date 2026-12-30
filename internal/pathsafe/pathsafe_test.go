package pathsafe

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCheckRejectsUnsafePathsOnEveryOS(t *testing.T) {
	bad := []string{"", "/etc/passwd", "../x.md", "a/../../b", "a/./b/../../../c", `C:\x`, "C:/x", `a\b.md`, "a\x00b.md", "a//b.md/.."}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, p := range bad {
			if err := Check(p, goos); err == nil {
				t.Errorf("Check(%q, %s) should be rejected", p, goos)
			}
		}
	}
}

func TestCheckAllowsOrdinaryPaths(t *testing.T) {
	ok := []string{"a.md", "폴더/노트.md", ".obsidian/plugins/pumice/main.js", "a b/c d.md", "..hidden/x.md", "a/b.c.d"}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, p := range ok {
			if err := Check(p, goos); err != nil {
				t.Errorf("Check(%q, %s) = %v, want allowed", p, goos, err)
			}
		}
	}
}

func TestWindowsOnlyRules(t *testing.T) {
	names := []string{"고해성사란 무엇인가?.md", "a<b.md", "a:b.md", `a"b.md`, "a|b.md", "a*b.md", "CON.md", "con", "aux.txt", "COM1.md", "LPT9", "dir/NUL.md", "trailingdot.", "trailingspace ", "x/y./z.md", "ctl\x01.md"}
	for _, p := range names {
		if err := Check(p, "windows"); err == nil {
			t.Errorf("Check(%q, windows) should be rejected", p)
		}
		if err := Check(p, "linux"); err != nil && p != "ctl\x01.md" {
			t.Errorf("Check(%q, linux) = %v, want allowed", p, err)
		}
	}
	if err := Check("COM10.md", "windows"); err != nil {
		t.Errorf("COM10 is not reserved: %v", err)
	}
}

func TestSplitByCaseCollision(t *testing.T) {
	paths := []string{"Note.md", "note.md", "other.md"}
	ok, rejected := FilterCaseCollisions(paths, "darwin")
	if len(ok) != 2 || ok[0] != "Note.md" || ok[1] != "other.md" || len(rejected) != 1 || rejected[0].Path != "note.md" {
		t.Fatalf("darwin: ok=%v rejected=%v", ok, rejected)
	}
	ok, rejected = FilterCaseCollisions(paths, "windows")
	if len(ok) != 2 || len(rejected) != 1 {
		t.Fatalf("windows: ok=%v rejected=%v", ok, rejected)
	}
	ok, rejected = FilterCaseCollisions(paths, "linux")
	if len(ok) != 3 || len(rejected) != 0 {
		t.Fatalf("linux: ok=%v rejected=%v", ok, rejected)
	}
}

func TestCheckSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "real"), 0o755)
	if err := CheckSymlinks(root, "link/x.md"); err == nil {
		t.Error("a write through a symlinked folder must be rejected")
	}
	if err := CheckSymlinks(root, "real/x.md"); err != nil {
		t.Errorf("ordinary folder rejected: %v", err)
	}
	if err := CheckSymlinks(root, "new/deeper/x.md"); err != nil {
		t.Errorf("folders that don't exist yet are fine: %v", err)
	}
}
