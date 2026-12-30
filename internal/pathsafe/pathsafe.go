// Package pathsafe decides whether a path the server sent may be written under the destination
// folder. The server's paths are not trusted.
package pathsafe

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Rejection struct {
	Path   string
	Reason string
}

var windowsReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true}

func isReservedName(base string) bool {
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	up := strings.ToUpper(base)
	if windowsReserved[up] {
		return true
	}
	if len(up) == 4 && (strings.HasPrefix(up, "COM") || strings.HasPrefix(up, "LPT")) && up[3] >= '1' && up[3] <= '9' {
		return true
	}
	return false
}

// Check reports why rel (a slash-separated path from the server) must not be written, or nil.
// goos selects the operating system's file name rules ("windows" is the strict one).
func Check(rel, goos string) error {
	if rel == "" {
		return errors.New("빈 경로")
	}
	if strings.ContainsRune(rel, 0) {
		return errors.New("널 문자가 들어 있는 경로")
	}
	if strings.ContainsRune(rel, '\\') {
		return errors.New("백슬래시가 들어 있는 경로")
	}
	if strings.HasPrefix(rel, "/") {
		return errors.New("절대 경로")
	}
	if len(rel) >= 2 && rel[1] == ':' && (len(rel) == 2 || rel[2] == '/') && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) {
		return errors.New("드라이브 문자가 들어 있는 경로")
	}
	parts := strings.Split(rel, "/")
	depth := 0
	for _, p := range parts {
		switch p {
		case "", ".":
			continue
		case "..":
			return errors.New("상위 폴더(..)를 가리키는 경로")
		}
		depth++
	}
	if depth == 0 {
		return errors.New("빈 경로")
	}
	if goos == "windows" {
		for _, p := range parts {
			if p == "" || p == "." {
				continue
			}
			if strings.ContainsAny(p, "<>:\"|?*") {
				return errors.New("윈도우 파일 이름 규칙에 맞지 않음(사용할 수 없는 문자)")
			}
			for _, r := range p {
				if r < 0x20 {
					return errors.New("윈도우 파일 이름 규칙에 맞지 않음(제어 문자)")
				}
			}
			if strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") {
				return errors.New("윈도우 파일 이름 규칙에 맞지 않음(끝이 점이나 공백)")
			}
			if isReservedName(p) {
				return errors.New("윈도우 파일 이름 규칙에 맞지 않음(예약된 이름)")
			}
		}
	}
	return nil
}

// FilterCaseCollisions drops, on case-insensitive systems (windows, darwin), every path that
// differs only by letter case from one that came earlier.
func FilterCaseCollisions(paths []string, goos string) (ok []string, rejected []Rejection) {
	if goos != "windows" && goos != "darwin" {
		return append([]string(nil), paths...), nil
	}
	seen := map[string]string{}
	for _, p := range paths {
		key := strings.ToLower(p)
		if first, dup := seen[key]; dup && first != p {
			rejected = append(rejected, Rejection{Path: p, Reason: fmt.Sprintf("대소문자만 다른 이름과 충돌(%s)", first)})
			continue
		}
		seen[key] = p
		ok = append(ok, p)
	}
	return ok, rejected
}

// CheckSymlinks fails when a folder component of rel that already exists under root is a
// symbolic link, so a write can't be steered outside root.
func CheckSymlinks(root, rel string) error {
	cur := root
	parts := strings.Split(rel, "/")
	for _, p := range parts[:len(parts)-1] {
		if p == "" || p == "." {
			continue
		}
		cur = filepath.Join(cur, p)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("심볼릭 링크 때문에 건너뜀")
		}
	}
	return nil
}
