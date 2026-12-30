// Package pull downloads a vault from the Pumice server into a folder. It only reads from the
// server: init, one delta_req with no local files, and download_req batches.
package pull

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/search5/pumice-cli/internal/pathsafe"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/wire"
)

const (
	defaultBatchSize = 50
	retryAttempts    = 2
)

// Re-exported so callers (and tests) can match on them with errors.Is.
var (
	ErrAuth    = wire.ErrAuth
	ErrConnect = wire.ErrConnect
)

type Options struct {
	WSURL         string
	Token         string
	Vault         string
	Owner         string
	Dest          string
	Overwrite     bool
	IncludeHidden bool
	GOOS          string
	Username      string
	DeviceName    string
	BatchSize     int
	Progress      io.Writer
	Sleep         func(time.Duration)
}

type Result struct {
	Downloaded int
	Same       int
	Different  int
	Rejected   []pathsafe.Rejection
	Failed     []string
}

func Run(ctx context.Context, o Options) (Result, error) {
	var res Result
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	c, err := wire.Dial(ctx, o.WSURL)
	if err != nil {
		return res, err
	}
	defer c.Close()

	if err := c.Init(wire.InitOptions{Token: o.Token, Vault: o.Vault, Owner: o.Owner, DeviceName: o.DeviceName, UserName: o.Username}); err != nil {
		return res, err
	}
	files, err := c.Snapshot(o.Vault)
	if err != nil {
		return res, err
	}
	st := &state.State{Vault: o.Vault, Owner: o.Owner, Files: map[string]state.Entry{}}
	if old, err := state.Load(o.Dest); err == nil && old.Vault == o.Vault && old.Owner == o.Owner {
		st = old
	}
	if !st.Plain {
		if err := CheckPlain(c, o.Vault, files); err != nil {
			return res, err
		}
		st.Plain = true
	}
	toFetch, err := plan(&res, st, files, o)
	if err != nil {
		return res, err
	}
	fmt.Fprintf(o.Progress, "서버 파일 %d개 중 %d개를 내려받습니다\n", len(files), len(toFetch))

	dl, err := DownloadAll(c, DownloadOpts{
		Dest: o.Dest, Vault: o.Vault, BatchSize: o.BatchSize, Progress: o.Progress, Sleep: o.Sleep,
		OnSaved: func(rel string, e state.Entry) { st.Files[rel] = e },
	}, toFetch)
	res.Downloaded, res.Failed = dl.Saved, dl.Failed
	if err != nil {
		return res, err
	}
	if err := st.Save(o.Dest); err != nil {
		return res, fmt.Errorf("상태 파일을 저장할 수 없습니다: %w", err)
	}
	return res, nil
}

func isHidden(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if strings.HasPrefix(seg, ".") && seg != "." && seg != ".." {
			return true
		}
	}
	return false
}

// plan decides, file by file, what to fetch; everything else is counted in res.
func plan(res *Result, st *state.State, files []wire.File, o Options) ([]string, error) {
	var live []wire.File
	for _, f := range files {
		if f.Deleted {
			continue
		}
		if !o.IncludeHidden && isHidden(f.Path) {
			continue
		}
		live = append(live, f)
	}
	var safe []wire.File
	for _, f := range live {
		if err := pathsafe.Check(f.Path, o.GOOS); err != nil {
			res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: f.Path, Reason: err.Error()})
			continue
		}
		safe = append(safe, f)
	}
	paths := make([]string, len(safe))
	for i, f := range safe {
		paths[i] = f.Path
	}
	okPaths, collided := pathsafe.FilterCaseCollisions(paths, o.GOOS)
	res.Rejected = append(res.Rejected, collided...)
	okSet := map[string]bool{}
	for _, p := range okPaths {
		okSet[p] = true
	}

	if err := os.MkdirAll(o.Dest, 0o755); err != nil {
		return nil, fmt.Errorf("대상 폴더를 만들 수 없습니다: %w", err)
	}
	var fetch []string
	for _, f := range safe {
		if !okSet[f.Path] {
			continue
		}
		if err := pathsafe.CheckSymlinks(o.Dest, f.Path); err != nil {
			res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: f.Path, Reason: err.Error()})
			continue
		}
		local := filepath.Join(o.Dest, filepath.FromSlash(f.Path))
		fi, err := os.Lstat(local)
		switch {
		case errors.Is(err, os.ErrNotExist):
			fetch = append(fetch, f.Path)
		case err != nil:
			res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: f.Path, Reason: err.Error()})
		case fi.IsDir() || fi.Mode()&os.ModeSymlink != 0:
			res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: f.Path, Reason: "같은 이름의 폴더나 링크가 있음"})
		default:
			sum, err := hashFile(local)
			switch {
			case err != nil:
				res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: f.Path, Reason: err.Error()})
			case sum == f.Hash:
				res.Same++
				st.Files[f.Path] = state.Entry{Hash: sum, Size: fi.Size(), MtimeMs: fi.ModTime().UnixMilli()}
			case o.Overwrite:
				fetch = append(fetch, f.Path)
			default:
				res.Different++
				fmt.Fprintf(o.Progress, "다른 내용이라 건너뜀: %s (덮어쓰려면 --overwrite)\n", f.Path)
			}
		}
	}
	return fetch, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type inflight struct {
	path  string
	tmp   *os.File
	buf   []byte
	hash  hash.Hash
	size  int64
	mtime int64
}

type readyFile struct {
	path  string
	data  []byte
	mtime int64
	hash  string
}

func (f *inflight) discard() {
	if f != nil && f.tmp != nil {
		f.tmp.Close()
		os.Remove(f.tmp.Name())
	}
}

// Outcome is what a Handle reports for one downloaded file.
type Outcome int

const (
	Failed  Outcome = iota // the file could not be applied: it is retried
	Saved                  // applied
	Skipped                // deliberately not applied: not an error, not retried
)

// DownloadOpts configures DownloadAll.
type DownloadOpts struct {
	// Handle, if set, takes over what happens to a verified file: instead of being written under
	// Dest it is handed over (after the whole batch has arrived, so the handler may talk to the
	// server on the same connection).
	Handle    func(rel string, data []byte, mtimeMs int64, hash string) Outcome
	Dest      string
	Vault     string
	BatchSize int
	Progress  io.Writer
	Sleep     func(time.Duration)
	// Guard, if set, is asked just before a verified file replaces the one at rel. Returning false
	// leaves the existing file alone (the path is reported as skipped, not failed).
	Guard func(rel string) bool
	// OnSaved is called for every file that was verified and put in place.
	OnSaved func(rel string, e state.Entry)
}

type DownloadResult struct {
	Saved   int
	Failed  []string
	Skipped []string
}

// DownloadAll fetches paths in batches, retrying the failed ones in this same run. A non-nil error
// means the connection or the server gave up, not that a file was bad.
func DownloadAll(c *wire.Conn, o DownloadOpts, paths []string) (DownloadResult, error) {
	var res DownloadResult
	if o.BatchSize <= 0 {
		o.BatchSize = defaultBatchSize
	}
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	pending := paths
	for attempt := 0; len(pending) > 0 && attempt <= retryAttempts; attempt++ {
		if attempt > 0 {
			fmt.Fprintf(o.Progress, "실패한 %d개를 다시 시도합니다(%d/%d)\n", len(pending), attempt, retryAttempts)
			o.Sleep(time.Duration(attempt) * time.Second)
		}
		var failed []string
		for start := 0; start < len(pending); start += o.BatchSize {
			end := min(start+o.BatchSize, len(pending))
			ok, bad, skipped, err := downloadBatch(c, o, pending[start:end])
			res.Saved += ok
			res.Skipped = append(res.Skipped, skipped...)
			if err != nil {
				return res, err
			}
			failed = append(failed, bad...)
		}
		pending = failed
	}
	res.Failed = pending
	return res, nil
}

func downloadBatch(c *wire.Conn, o DownloadOpts, paths []string) (saved int, failed, skipped []string, err error) {
	if err := c.SendJSON("download_req", map[string]any{"vaultId": o.Vault, "paths": paths}); err != nil {
		return 0, paths, nil, fmt.Errorf("%w: %v", wire.ErrConnect, err)
	}
	wanted := map[string]bool{}
	for _, p := range paths {
		wanted[p] = true
	}
	done := map[string]bool{}
	var cur *inflight
	var ready []readyFile
	defer func() { cur.discard() }()

	for {
		fr, err := c.Next()
		if err != nil {
			return saved, nil, skipped, err
		}
		if fr.Binary {
			if cur != nil {
				if o.Handle != nil {
					cur.buf = append(cur.buf, fr.Data...)
				} else if _, err := cur.tmp.Write(fr.Data); err != nil {
					cur.discard()
					cur = nil
					continue
				}
				cur.hash.Write(fr.Data)
				cur.size += int64(len(fr.Data))
			}
			continue
		}
		switch fr.Op {
		case "file_chunk_header":
			var h struct {
				Path  string `json:"path"`
				Mtime int64  `json:"modifiedAtMs"`
			}
			json.Unmarshal(fr.Payload, &h)
			cur.discard()
			cur = nil
			if !wanted[h.Path] {
				continue
			}
			if o.Handle != nil {
				cur = &inflight{path: h.Path, hash: sha256.New(), mtime: h.Mtime}
				continue
			}
			tmp, err := newTemp(o.Dest, h.Path)
			if err != nil {
				fmt.Fprintf(o.Progress, "임시 파일을 만들 수 없음: %s: %v\n", h.Path, err)
				continue
			}
			cur = &inflight{path: h.Path, tmp: tmp, hash: sha256.New(), mtime: h.Mtime}
		case "file_chunk_eof":
			var e struct {
				Path string `json:"path"`
				Hash string `json:"contentHash"`
			}
			json.Unmarshal(fr.Payload, &e)
			if cur == nil || cur.path != e.Path {
				continue
			}
			f := cur
			cur = nil
			if o.Handle != nil {
				got := hex.EncodeToString(f.hash.Sum(nil))
				if got != e.Hash {
					fmt.Fprintf(o.Progress, "Download of %s failed: received content hash %s does not match the server's %s\n", f.path, short(got), short(e.Hash))
					continue
				}
				ready = append(ready, readyFile{f.path, f.buf, f.mtime, got})
				continue
			}
			entry, status := finish(o, f, e.Hash)
			switch status {
			case saveOK:
				saved++
				done[f.path] = true
				if o.OnSaved != nil {
					o.OnSaved(f.path, entry)
				}
				fmt.Fprintf(o.Progress, "받음: %s\n", f.path)
			case saveSkipped:
				done[f.path] = true
				skipped = append(skipped, f.path)
			}
		case "stream_end":
			for _, r := range ready {
				switch o.Handle(r.path, r.data, r.mtime, r.hash) {
				case Saved:
					saved++
					done[r.path] = true
				case Skipped:
					done[r.path] = true
					skipped = append(skipped, r.path)
				}
			}
			for _, p := range paths {
				if !done[p] {
					failed = append(failed, p)
				}
			}
			return saved, failed, skipped, nil
		}
	}
}

func newTemp(dest, rel string) (*os.File, error) {
	dir := filepath.Dir(filepath.Join(dest, filepath.FromSlash(rel)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, ".pumice-cli-*.tmp")
}

type saveStatus int

const (
	saveFailed saveStatus = iota
	saveOK
	saveSkipped
)

// finish verifies the received bytes and moves the temporary file into place.
func finish(o DownloadOpts, f *inflight, wantHash string) (state.Entry, saveStatus) {
	name := f.tmp.Name()
	if err := f.tmp.Close(); err != nil {
		os.Remove(name)
		return state.Entry{}, saveFailed
	}
	got := hex.EncodeToString(f.hash.Sum(nil))
	if got != wantHash {
		fmt.Fprintf(o.Progress, "내용 검증 실패: %s (받은 해시 %s, 서버 해시 %s)\n", f.path, short(got), short(wantHash))
		os.Remove(name)
		return state.Entry{}, saveFailed
	}
	if o.Guard != nil && !o.Guard(f.path) {
		fmt.Fprintf(o.Progress, "받는 사이 로컬 파일이 바뀌어 건너뜀: %s\n", f.path)
		os.Remove(name)
		return state.Entry{}, saveSkipped
	}
	if f.mtime > 0 {
		t := time.UnixMilli(f.mtime)
		os.Chtimes(name, t, t)
	}
	if err := os.Chmod(name, 0o644); err != nil && os.PathSeparator != '\\' {
		os.Remove(name)
		return state.Entry{}, saveFailed
	}
	target := filepath.Join(o.Dest, filepath.FromSlash(f.path))
	if err := os.Rename(name, target); err != nil {
		fmt.Fprintf(o.Progress, "저장 실패: %s: %v\n", f.path, err)
		os.Remove(name)
		return state.Entry{}, saveFailed
	}
	entry := state.Entry{Hash: got, Size: f.size, MtimeMs: f.mtime}
	if fi, err := os.Stat(target); err == nil {
		entry.MtimeMs = fi.ModTime().UnixMilli()
	}
	return entry, saveOK
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// WriteFile puts data at rel under dest through a temporary file, so a crash never leaves a half
// written file, and stamps it with mtimeMs (when positive).
func WriteFile(dest, rel string, data []byte, mtimeMs int64) error {
	tmp, err := newTemp(dest, rel)
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if mtimeMs > 0 {
		t := time.UnixMilli(mtimeMs)
		os.Chtimes(name, t, t)
	}
	if err := os.Chmod(name, 0o644); err != nil && os.PathSeparator != '\\' {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, filepath.Join(dest, filepath.FromSlash(rel))); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
