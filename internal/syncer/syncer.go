// Package syncer reconciles a folder with a vault on the server, once, in both directions, by the
// same rules as the Pumice plugin for Obsidian: the server's Delta decides each path's direction,
// differing text files are merged three ways, and what can't be merged is kept as a
// ".sync-conflict-" copy. See docs/specs/sync.md.
package syncer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/search5/pumice-cli/internal/diff3"
	"github.com/search5/pumice-cli/internal/pathsafe"
	"github.com/search5/pumice-cli/internal/pull"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/wire"
)

var (
	ErrNoVault    = errors.New("이 폴더는 아직 저장소와 연결되지 않았습니다. --vault로 저장소 이름을 지정해 주세요")
	ErrMassDelete = errors.New("서버에서 지울 파일이 너무 많아 중단했습니다(폴더를 잘못 지정했거나 마운트가 빠졌을 수 있습니다). 확실하면 --allow-mass-delete를 붙여 주세요")
)

// Conflict is what to do with a file changed on both sides when it can't be merged.
type Conflict string

const (
	ServerWins Conflict = "server-wins"
	ClientWins Conflict = "client-wins"
)

const (
	configDir          = ".obsidian"
	bookmarksPath      = configDir + "/bookmarks.json"
	communityPlugins   = configDir + "/community-plugins.json"
	massDeleteMinCount = 20
	uploadRetries      = 2
	downloadGroupBytes = 20 << 20
	downloadGroupFiles = 50
)

// DefaultIgnore is the plugin's default exclude list.
var DefaultIgnore = []string{
	".obsidian/workspace", ".obsidian/workspace.json", ".obsidian/workspace-mobile.json",
	".obsidian/cache", ".obsidian/plugins/pumice", ".trash",
}

type Options struct {
	WSURL, Token, Vault, Owner, Dest string
	GOOS, Hostname, Username         string
	DeviceName                       string
	DryRun, AllowMassDelete          bool
	Conflict                         Conflict
	Ignore                           []string // added to DefaultIgnore
	Progress                         io.Writer
	Sleep                            func(time.Duration)
	Now                              func() time.Time
	// BeforeReplace is a test hook, called right before a download is applied to rel.
	BeforeReplace func(rel string)
}

type Result struct {
	Uploaded, Downloaded, Deleted, Merged int
	ConflictBackups, RestoredDeletions    int
	Skipped                               int
	Failed                                []string
	Rejected                              []pathsafe.Rejection
	Plan                                  []string
}

type local struct {
	hash    string
	size    int64
	mtimeMs int64
}

type syncer struct {
	o      Options
	st     *state.State
	c      *wire.Conn
	res    *Result
	locals map[string]local
	ignore []string
	// blockers are reasons the cursor must not advance (something was left undone).
	blockers int
}

func isOurTemp(name string) bool {
	return strings.HasPrefix(name, ".pumice-cli-") && strings.HasSuffix(name, ".tmp")
}

func hasHiddenSegment(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func isPluginPath(rel string) bool {
	return strings.HasPrefix(rel, configDir+"/plugins/") || rel == communityPlugins
}

var textExts = map[string]bool{".md": true, ".json": true, ".css": true, ".js": true, ".base": true, ".canvas": true}

func isText(rel string) bool { return textExts[strings.ToLower(path.Ext(rel))] }

func (s *syncer) ignored(rel string) bool {
	for _, pat := range s.ignore {
		if rel == pat || strings.HasPrefix(rel, pat+"/") {
			return true
		}
	}
	return false
}

// disabled: sync leaves this path alone in both directions.
func (s *syncer) disabled(rel string) bool {
	switch {
	case rel == state.DirName || strings.HasPrefix(rel, state.DirName+"/"):
		return true
	case s.ignored(rel):
		return true
	case rel == bookmarksPath || isPluginPath(rel):
		return true // Obsidian itself keeps bookmarks and plugins in step: this tool leaves them alone
	}
	return false
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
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

func sumHex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (s *syncer) abs(rel string) string { return filepath.Join(s.o.Dest, filepath.FromSlash(rel)) }

func (s *syncer) logf(format string, a ...any) { fmt.Fprintf(s.o.Progress, format+"\n", a...) }

func (s *syncer) block() { s.blockers++ }

// scan lists the files sync looks at: everything outside dot folders (like the plugin's vault file
// list), plus bookmarks and plugin files when enabled, plus dot-folder files that were pulled.
func (s *syncer) scan() error {
	st := s.st
	hiddenPrefix := map[string]bool{}
	for k := range st.Files {
		parts := strings.Split(k, "/")
		for i := 1; i < len(parts); i++ {
			hiddenPrefix[strings.Join(parts[:i], "/")] = true
		}
	}
	newCache := map[string]state.CacheEntry{}
	err := filepath.WalkDir(s.o.Dest, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(s.o.Dest, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if rel == state.DirName || s.ignored(rel) {
				return filepath.SkipDir
			}
			if strings.HasPrefix(d.Name(), ".") && rel != configDir && !hiddenPrefix[rel] {
				return filepath.SkipDir
			}
			return nil
		}
		if isOurTemp(d.Name()) || s.disabled(rel) {
			return nil
		}
		if hasHiddenSegment(rel) {
			_, tracked := st.Files[rel]
			if !tracked {
				return nil
			}
		}
		if !d.Type().IsRegular() {
			s.res.Rejected = append(s.res.Rejected, pathsafe.Rejection{Path: rel, Reason: "일반 파일이 아니라(링크 등) 올리지 않음"})
			return nil
		}
		if err := pathsafe.Check(rel, s.o.GOOS); err != nil {
			s.res.Rejected = append(s.res.Rejected, pathsafe.Rejection{Path: rel, Reason: err.Error()})
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		l := local{size: fi.Size(), mtimeMs: fi.ModTime().UnixMilli()}
		if c, ok := st.Cache[rel]; ok && c.Size == l.size && c.MtimeMs == l.mtimeMs {
			l.hash = c.Hash
		} else if e, ok := st.Files[rel]; ok && e.ServerHash == "" && e.Size == l.size && e.MtimeMs == l.mtimeMs && e.Hash != "" {
			l.hash = e.Hash
		} else if l.hash, err = hashFile(p); err != nil {
			return err
		}
		s.locals[rel] = l
		newCache[rel] = state.CacheEntry{Hash: l.hash, Size: l.size, MtimeMs: l.mtimeMs}
		return nil
	})
	st.Cache = newCache
	return err
}

func (s *syncer) stamp() string {
	t := s.o.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	return strings.NewReplacer(":", "-", ".", "-").Replace(t)
}

// backupRel names a ".sync-conflict-" copy of rel next to it.
func (s *syncer) backupRel(rel string) string {
	ext := path.Ext(rel)
	return s.uniqueBackup(strings.TrimSuffix(rel, ext), ext)
}

func (s *syncer) uniqueBackup(stem, ext string) string {
	cand := stem + ".sync-conflict-" + s.stamp() + ext
	for n := 2; ; n++ {
		if _, err := os.Lstat(s.abs(cand)); errors.Is(err, os.ErrNotExist) {
			return cand
		}
		cand = fmt.Sprintf("%s.sync-conflict-%s-%d%s", stem, s.stamp(), n, ext)
	}
}

func removeEmptyParents(root, rel string) {
	root = filepath.Clean(root)
	dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(rel)))
	for dir != root && strings.HasPrefix(dir, root) {
		if err := os.Remove(dir); err != nil { // fails unless empty
			return
		}
		dir = filepath.Dir(dir)
	}
}

// record notes that rel now matches the server's version hash (and is the merge base).
func (s *syncer) record(rel, hash, serverHash string) {
	e := state.Entry{Hash: hash, ServerHash: serverHash}
	if fi, err := os.Lstat(s.abs(rel)); err == nil {
		e.Size, e.MtimeMs = fi.Size(), fi.ModTime().UnixMilli()
		if h, err := hashFile(s.abs(rel)); err == nil {
			s.st.Cache[rel] = state.CacheEntry{Hash: h, Size: e.Size, MtimeMs: e.MtimeMs}
		}
	}
	s.st.Files[rel] = e
}

func Run(ctx context.Context, o Options) (Result, error) {
	var res Result
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Conflict == "" {
		o.Conflict = ServerWins
	}
	st, err := state.Load(o.Dest)
	switch {
	case errors.Is(err, state.ErrNoState):
		if o.Vault == "" {
			return res, ErrNoVault
		}
		st = &state.State{Vault: o.Vault, Owner: o.Owner, Files: map[string]state.Entry{}}
	case err != nil:
		return res, err
	default:
		if o.Vault != "" && o.Vault != st.Vault || o.Owner != "" && o.Owner != st.Owner {
			return res, fmt.Errorf("이 폴더는 저장소 %q(소유자 %q)와 연결되어 있습니다", st.Vault, st.Owner)
		}
	}
	if st.Cache == nil {
		st.Cache = map[string]state.CacheEntry{}
	}
	vault, owner := st.Vault, st.Owner

	unlock, err := state.Lock(o.Dest)
	if err != nil {
		return res, err
	}
	defer unlock()

	s := &syncer{o: o, st: st, res: &res, locals: map[string]local{}}
	s.ignore = append(append([]string{}, DefaultIgnore...), cleanPatterns(o.Ignore)...)

	if err := s.scan(); err != nil {
		return res, fmt.Errorf("로컬 폴더를 읽을 수 없습니다: %w", err)
	}

	// Tombstones: tracked files that are gone from disk.
	var tombPaths []string
	for rel, e := range st.Files {
		if s.disabled(rel) || (e.Hash == "" && e.ServerHash == "") {
			continue
		}
		if _, err := os.Lstat(s.abs(rel)); errors.Is(err, os.ErrNotExist) {
			tombPaths = append(tombPaths, rel)
		}
	}
	sort.Strings(tombPaths)
	massDelete := len(tombPaths) >= massDeleteMinCount && len(tombPaths)*2 > len(st.Files) && !o.AllowMassDelete
	if massDelete && !o.DryRun {
		return res, ErrMassDelete
	}

	c, err := wire.Dial(ctx, o.WSURL)
	if err != nil {
		return res, err
	}
	defer c.Close()
	s.c = c
	if err := c.Init(wire.InitOptions{Token: o.Token, Vault: vault, Owner: owner, DeviceName: o.DeviceName, UserName: o.Username}); err != nil {
		return res, err
	}
	if !st.Plain {
		files, err := c.Snapshot(vault)
		if err != nil {
			return res, err
		}
		if err := pull.CheckPlain(c, vault, files); err != nil {
			return res, err
		}
	}

	// The device's file list for the Delta.
	now := o.Now().UnixMilli()
	var list []wire.LocalMeta
	var localPaths []string
	for rel := range s.locals {
		localPaths = append(localPaths, rel)
	}
	sort.Strings(localPaths)
	for _, rel := range localPaths {
		l := s.locals[rel]
		list = append(list, wire.LocalMeta{Path: rel, Mtime: l.mtimeMs, Size: l.size, Hash: l.hash})
	}
	tomb := map[string]bool{}
	for _, rel := range tombPaths {
		tomb[rel] = true
		if o.DryRun {
			continue // the server executes tombstones at once: a dry run doesn't send them
		}
		e := st.Files[rel]
		base := e.ServerHash
		if base == "" {
			base = e.Hash
		}
		list = append(list, wire.LocalMeta{Path: rel, Mtime: now, Deleted: true, BaseHash: base, LocalHash: e.Hash})
	}
	var cursor *int64
	if st.SyncedChangeID != 0 {
		cursor = st.SyncedChangeStamp
	}
	dr, err := c.Delta(vault, list, st.SyncedChangeID, cursor)
	if err != nil {
		return res, err
	}

	// Sort the answer.
	for _, rel := range dr.Rejected {
		res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: rel, Reason: "서버가 저장할 수 없는 경로라고 알려 옴"})
	}
	touched := map[string]bool{} // paths the Delta mentions: not in sync, or not decided here
	for _, rel := range dr.Rejected {
		touched[rel] = true
	}
	for _, rel := range dr.Conflicts {
		if tomb[rel] {
			res.RestoredDeletions++
		}
	}
	downloads := map[string]wire.File{}
	var serverDeletes []string
	backFromTomb := map[string]bool{}
	for _, f := range dr.NeedDownload {
		touched[f.Path] = true
		if tomb[f.Path] {
			backFromTomb[f.Path] = true
		}
		if s.disabled(f.Path) {
			continue
		}
		if o.DryRun && tomb[f.Path] {
			continue // our own pending delete, listed because the tombstone wasn't sent
		}
		if f.Deleted {
			serverDeletes = append(serverDeletes, f.Path)
			continue
		}
		if err := pathsafe.Check(f.Path, o.GOOS); err != nil {
			res.Rejected = append(res.Rejected, pathsafe.Rejection{Path: f.Path, Reason: err.Error()})
			continue
		}
		downloads[f.Path] = f
	}
	var names []string
	for p := range downloads {
		names = append(names, p)
	}
	okNames, collided := pathsafe.FilterCaseCollisions(names, o.GOOS)
	res.Rejected = append(res.Rejected, collided...)
	for _, r := range collided {
		delete(downloads, r.Path)
	}
	_ = okNames

	var uploads []string
	for _, rel := range dr.NeedUpload {
		touched[rel] = true
		if s.disabled(rel) {
			continue
		}
		if _, ok := s.locals[rel]; ok {
			uploads = append(uploads, rel)
		}
	}
	sort.Strings(uploads)

	if o.DryRun {
		for _, rel := range uploads {
			res.Plan = append(res.Plan, "올리기: "+rel)
		}
		var dn []string
		for rel := range downloads {
			dn = append(dn, rel)
		}
		sort.Strings(dn)
		for _, rel := range dn {
			res.Plan = append(res.Plan, "받기: "+rel)
		}
		sort.Strings(serverDeletes)
		for _, rel := range serverDeletes {
			res.Plan = append(res.Plan, "로컬 삭제: "+rel)
		}
		for _, rel := range tombPaths {
			res.Plan = append(res.Plan, "서버 삭제: "+rel)
		}
		if massDelete {
			res.Plan = append(res.Plan, "삭제 보호: 서버에서 지울 파일이 너무 많아 실제 실행은 중단됩니다(--allow-mass-delete 필요)")
		}
		return res, nil
	}

	finish := func(err error) (Result, error) {
		if err == nil {
			st.Plain = true
			if s.blockers == 0 && dr.LatestChangeID != nil {
				st.SyncedChangeID = *dr.LatestChangeID
				st.SyncedChangeStamp = dr.LatestStamp
			}
		}
		if serr := st.Save(o.Dest); serr != nil && err == nil {
			err = fmt.Errorf("상태 파일을 저장할 수 없습니다: %w", serr)
		}
		return res, err
	}

	// Tombstones the server applied.
	for _, rel := range tombPaths {
		if backFromTomb[rel] {
			continue
		}
		delete(st.Files, rel)
		delete(st.Cache, rel)
		res.Deleted++
		s.logf("서버 삭제: %s", rel)
	}
	if len(dr.Conflicts) > 0 {
		s.logf("서버가 삭제를 거절해 서버 버전으로 되돌립니다: %s", strings.Join(dr.Conflicts, ", "))
	}

	// Deletions made on the server, applied here (deepest paths first).
	sort.Slice(serverDeletes, func(i, j int) bool { return len(serverDeletes[i]) > len(serverDeletes[j]) })
	for _, rel := range serverDeletes {
		s.applyServerDeletion(rel)
	}

	// Files in sync with the server become the merge base.
	for rel, l := range s.locals {
		if touched[rel] || downloads[rel].Path != "" || tomb[rel] {
			continue
		}
		if e := st.Files[rel]; e.Hash != l.hash || e.ServerHash != "" {
			st.Files[rel] = state.Entry{Hash: l.hash, Size: l.size, MtimeMs: l.mtimeMs}
		}
	}

	if err := s.upload(ctx, uploads); err != nil {
		return finish(err)
	}
	if err := s.download(downloads); err != nil {
		return finish(err)
	}
	return finish(nil)
}

func cleanPatterns(in []string) []string {
	var out []string
	for _, p := range in {
		p = strings.Trim(filepath.ToSlash(strings.TrimSpace(p)), "/")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *syncer) applyServerDeletion(rel string) {
	fi, err := os.Lstat(s.abs(rel))
	if errors.Is(err, os.ErrNotExist) {
		delete(s.st.Files, rel)
		return
	}
	if err != nil || !fi.Mode().IsRegular() {
		s.res.Failed = append(s.res.Failed, rel)
		s.block()
		return
	}
	cur, err := hashFile(s.abs(rel))
	if err != nil {
		s.res.Failed = append(s.res.Failed, rel)
		s.block()
		return
	}
	if l, ok := s.locals[rel]; ok && l.hash != cur {
		s.logf("삭제하기 전에 로컬 파일이 바뀌어 건너뜀: %s", rel)
		s.res.Skipped++
		s.block()
		return
	}
	e := s.st.Files[rel]
	if e.Hash != "" && cur != e.Hash && cur != e.ServerHash {
		var backup string
		ext := path.Ext(rel)
		if strings.HasPrefix(rel, configDir+"/") {
			backup = s.uniqueBackup(strings.ReplaceAll(strings.TrimSuffix(rel, ext), "/", " - "), ext)
		} else {
			backup = s.backupRel(rel)
		}
		if data, err := os.ReadFile(s.abs(rel)); err == nil {
			if err := pull.WriteFile(s.o.Dest, backup, data, 0); err != nil {
				s.logf("백업을 만들 수 없어 삭제하지 않음: %s: %v", rel, err)
				s.res.Failed = append(s.res.Failed, rel)
				s.block()
				return
			}
			s.res.ConflictBackups++
			s.logf("서버가 지운 파일에 서버가 보지 못한 수정이 있어 %s에 보존했습니다", backup)
		}
	}
	dest := filepath.Join(s.o.Dest, state.DirName, "trash", s.stamp(), filepath.FromSlash(rel))
	if err = os.MkdirAll(filepath.Dir(dest), 0o755); err == nil {
		err = os.Rename(s.abs(rel), dest)
	}
	if err != nil {
		s.logf("삭제하지 못함: %s: %v", rel, err)
		s.res.Failed = append(s.res.Failed, rel)
		s.block()
		return
	}
	removeEmptyParents(s.o.Dest, rel)
	delete(s.st.Files, rel)
	delete(s.st.Cache, rel)
	s.res.Deleted++
	s.logf("로컬 삭제: %s", rel)
}

func (s *syncer) upload(ctx context.Context, uploads []string) error {
	for _, rel := range uploads {
		if err := ctx.Err(); err != nil {
			return err
		}
		l := s.locals[rel]
		data, err := os.ReadFile(s.abs(rel))
		if err != nil {
			s.logf("올릴 파일을 읽을 수 없어 건너뜀: %s: %v", rel, err)
			s.res.Skipped++
			s.block()
			continue
		}
		h := sumHex(data)
		if h != l.hash {
			s.logf("올리는 사이 로컬 파일이 바뀌어 건너뜀: %s", rel)
			s.res.Skipped++
			s.block()
			continue
		}
		pf := wire.PushFile{Path: rel, Hash: h, Size: int64(len(data)), Mtime: l.mtimeMs, Data: data}
		var perr error
		for attempt := 0; attempt <= uploadRetries; attempt++ {
			if attempt > 0 {
				s.o.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
			}
			if perr = s.c.Push(s.st.Vault, pf); perr == nil || errors.Is(perr, wire.ErrConnect) || errors.Is(perr, wire.ErrAuth) {
				break
			}
		}
		if errors.Is(perr, wire.ErrConnect) || errors.Is(perr, wire.ErrAuth) {
			return perr
		}
		if perr != nil {
			s.logf("올리기 실패: %s: %v", rel, perr)
			s.res.Failed = append(s.res.Failed, rel)
			s.block()
			continue
		}
		s.st.Files[rel] = state.Entry{Hash: h, Size: int64(len(data)), MtimeMs: l.mtimeMs}
		s.st.Cache[rel] = state.CacheEntry{Hash: h, Size: int64(len(data)), MtimeMs: l.mtimeMs}
		s.res.Uploaded++
		s.logf("올림: %s", rel)
	}
	return nil
}

func (s *syncer) download(downloads map[string]wire.File) error {
	var paths []string
	for p := range downloads {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	// Groups bounded in files and bytes, as the plugin batches its downloads.
	var groups [][]string
	var cur []string
	var bytes int64
	for _, p := range paths {
		if len(cur) > 0 && (len(cur) >= downloadGroupFiles || bytes+downloads[p].Size > downloadGroupBytes) {
			groups = append(groups, cur)
			cur, bytes = nil, 0
		}
		cur = append(cur, p)
		bytes += downloads[p].Size
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	for _, g := range groups {
		dl, err := pull.DownloadAll(s.c, pull.DownloadOpts{
			Dest: s.o.Dest, Vault: s.st.Vault, Progress: s.o.Progress, Sleep: s.o.Sleep, BatchSize: downloadGroupFiles,
			Handle: s.apply,
		}, g)
		s.res.Skipped += len(dl.Skipped)
		for _, f := range dl.Failed {
			s.res.Failed = append(s.res.Failed, f)
			s.logf("Download of %s failed after retries", f)
			s.block()
		}
		if len(dl.Skipped) > 0 {
			s.block()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// apply puts a downloaded, hash-verified version of rel in place, by the plugin's rules.
func (s *syncer) apply(rel string, data []byte, mtime int64, hash string) pull.Outcome {
	if err := pathsafe.CheckSymlinks(s.o.Dest, rel); err != nil {
		s.logf("Download of %s failed: %v", rel, err)
		return pull.Failed
	}
	if s.o.BeforeReplace != nil {
		s.o.BeforeReplace(rel)
	}
	exists := false
	cur := ""
	if fi, err := os.Lstat(s.abs(rel)); err == nil {
		if !fi.Mode().IsRegular() {
			s.logf("Download of %s failed: 같은 이름의 일반 파일이 아닌 것이 있습니다", rel)
			return pull.Failed
		}
		exists = true
		h, err := hashFile(s.abs(rel))
		if err != nil {
			s.logf("Download of %s failed: %v", rel, err)
			return pull.Failed
		}
		cur = h
	}
	expect, known := "", !hasHiddenSegment(rel)
	if l, ok := s.locals[rel]; ok {
		expect, known = l.hash, true
	}
	if known && cur != expect {
		s.logf("받기 직전에 로컬 파일이 바뀌어 건너뜀: %s", rel)
		return pull.Skipped
	}

	e := s.st.Files[rel]
	adopt := func() pull.Outcome {
		if err := pull.WriteFile(s.o.Dest, rel, data, mtime); err != nil {
			s.logf("Download of %s failed: %v", rel, err)
			return pull.Failed
		}
		s.record(rel, hash, "")
		s.res.Downloaded++
		s.logf("받음: %s", rel)
		return pull.Saved
	}
	switch {
	case !exists:
		return adopt()
	case cur == hash:
		s.record(rel, hash, "")
		return pull.Saved
	case e.Hash != "" && cur == e.Hash:
		return adopt() // no edit the server hasn't seen
	}
	return s.resolve(rel, cur, data, mtime, hash, e, adopt)
}

// resolve handles a file changed on both sides.
func (s *syncer) resolve(rel, curHash string, remote []byte, mtime int64, hash string, e state.Entry, adopt func() pull.Outcome) pull.Outcome {
	localData, err := os.ReadFile(s.abs(rel))
	if err != nil {
		s.logf("Download of %s failed: %v", rel, err)
		return pull.Failed
	}
	nowMs := s.o.Now().UnixMilli()
	if isText(rel) && e.Hash != "" && utf8.Valid(localData) && utf8.Valid(remote) {
		if base := s.fetchBase(rel, e.Hash); base != nil && utf8.Valid(base) {
			if merged, conflict, ok := diff3.Merge(string(localData), string(base), string(remote)); ok {
				switch {
				case !conflict && merged == string(remote):
					return adopt()
				case !conflict:
					if err := pull.WriteFile(s.o.Dest, rel, []byte(merged), nowMs); err != nil {
						s.logf("Download of %s failed: %v", rel, err)
						return pull.Failed
					}
					s.record(rel, e.Hash, hash)
					s.res.Merged++
					s.logf("병합: %s (다음 sync에서 올라갑니다)", rel)
					return pull.Saved
				default:
					backup := s.backupRel(rel)
					if err := pull.WriteFile(s.o.Dest, backup, localData, nowMs); err != nil {
						s.logf("백업을 만들 수 없어 병합하지 않음: %s: %v", rel, err)
						return pull.Failed
					}
					if err := pull.WriteFile(s.o.Dest, rel, []byte(merged), nowMs); err != nil {
						s.logf("Download of %s failed: %v", rel, err)
						return pull.Failed
					}
					s.record(rel, e.Hash, hash)
					s.res.ConflictBackups++
					s.logf("충돌: %s 에 충돌 표시를 남겼고 병합 전 로컬 버전은 %s에 보존했습니다", rel, backup)
					return pull.Saved
				}
			}
		}
	}
	if s.o.Conflict == ClientWins {
		backup := s.backupRel(rel)
		if err := pull.WriteFile(s.o.Dest, backup, remote, mtime); err != nil {
			s.logf("Download of %s failed: %v", rel, err)
			return pull.Failed
		}
		t := time.UnixMilli(nowMs)
		os.Chtimes(s.abs(rel), t, t) // newer than the server's copy, so the next sync uploads it
		s.record(rel, e.Hash, hash)
		s.res.ConflictBackups++
		s.logf("충돌: %s 은(는) 로컬 버전을 유지하고 서버 버전은 %s에 보존했습니다", rel, backup)
		return pull.Saved
	}
	backup := s.backupRel(rel)
	if err := pull.WriteFile(s.o.Dest, backup, localData, nowMs); err != nil {
		s.logf("백업을 만들 수 없어 덮어쓰지 않음: %s: %v", rel, err)
		return pull.Failed
	}
	s.res.ConflictBackups++
	s.logf("충돌: %s 은(는) 서버 버전으로 바꾸고 로컬 버전은 %s에 보존했습니다", rel, backup)
	return adopt()
}

// fetchBase returns the content of the version of rel whose hash is base, from the server's history.
func (s *syncer) fetchBase(rel, base string) []byte {
	versions, err := s.c.History(s.st.Vault, rel)
	if err != nil {
		return nil
	}
	for _, v := range versions {
		if v.Hash == base && !v.Deleted {
			data, err := s.c.HistoryDownload(s.st.Vault, v.ID, rel)
			if err != nil || sumHex(data) != base {
				return nil
			}
			return data
		}
	}
	return nil
}
