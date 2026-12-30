package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/search5/pumice-cli/internal/obsidian"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/target"
)

// localVault is an Obsidian vault on this computer and what pumice-cli knows about its link.
type stdWriter interface{ Write([]byte) (int, error) }

type localVault struct {
	obsidian.Vault
	Linked      bool
	ServerVault string
	ServerOwner string
}

func (e Env) getenv(k string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(k)
}

func (e Env) obsidianRunning() bool {
	if e.ObsidianRunning == nil {
		return true
	}
	return e.ObsidianRunning()
}

func (e Env) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

func (e Env) obsidianDirs() []string {
	if e.Home == "" && e.getenv(obsidian.EnvConfig) == "" {
		return nil
	}
	return obsidian.ConfigDirs(e.GOOS, e.Home, e.getenv)
}

func localVaults(env Env) ([]localVault, []string) {
	vs, notes := obsidian.List(env.obsidianDirs())
	out := make([]localVault, len(vs))
	for i, v := range vs {
		out[i] = localVault{Vault: v}
		if v.Exists {
			if st, err := state.Load(v.Path); err == nil && st.Vault != "" {
				out[i].Linked, out[i].ServerVault, out[i].ServerOwner = true, st.Vault, st.Owner
			}
		}
	}
	return out, notes
}

func (v localVault) describe() string {
	switch {
	case !v.Exists:
		return "(폴더 없음)"
	case !v.Linked:
		return "(연결 안 됨)"
	case v.ServerOwner != "":
		return fmt.Sprintf("서버 %s (소유자: %s)", v.ServerVault, v.ServerOwner)
	}
	return "서버 " + v.ServerVault
}

// resolveLocal finds the vault a --local value names: a number from `folders`, a path or a name.
func resolveLocal(vs []localVault, sel string) (localVault, error) {
	return resolveVault(vs, sel, false)
}

// resolveVault is resolveLocal that can also match the server vault's name.
func resolveVault(vs []localVault, sel string, matchServer bool) (localVault, error) {
	if n, err := strconv.Atoi(sel); err == nil && n >= 1 && n <= len(vs) {
		return checkExists(vs[n-1])
	}
	if abs, err := filepath.Abs(sel); err == nil && (strings.ContainsRune(sel, filepath.Separator) || strings.Contains(sel, "/")) {
		want := canonicalPath(abs)
		for _, v := range vs {
			if v.Path == want {
				return checkExists(v)
			}
		}
		if matchServer {
			if fi, err := os.Stat(abs); err == nil && fi.IsDir() { // a linked folder Obsidian doesn't know
				lv := localVault{Vault: obsidian.Vault{Name: filepath.Base(want), Display: filepath.Base(want), Path: want, Exists: true}}
				if st, err := state.Load(want); err == nil && st.Vault != "" {
					lv.Linked, lv.ServerVault, lv.ServerOwner = true, st.Vault, st.Owner
				}
				return lv, nil
			}
		}
	}
	var hits []localVault
	for _, v := range vs {
		if v.Name == sel || v.Display == sel || (matchServer && v.Linked && v.ServerVault == sel) {
			hits = append(hits, v)
		}
	}
	switch len(hits) {
	case 0:
		return localVault{}, fmt.Errorf("이 컴퓨터의 옵시디언 저장소 중에서 %q을(를) 찾을 수 없습니다(`pumice-cli folders`로 확인해 주세요)", sel)
	case 1:
		return checkExists(hits[0])
	}
	var paths []string
	for _, v := range hits {
		paths = append(paths, v.Path)
	}
	return localVault{}, fmt.Errorf("%q이(가) 여러 저장소와 맞아 모호합니다. 번호나 경로로 지정해 주세요: %s", sel, strings.Join(paths, ", "))
}

func checkExists(v localVault) (localVault, error) {
	if !v.Exists {
		return v, fmt.Errorf("%s 폴더가 없습니다", v.Path)
	}
	return v, nil
}

func canonicalPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

func cmdFolders(args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{"json": kindBool})
	if err != nil || len(p.pos) != 0 {
		return usageError(io, "folders 명령은 --json 옵션만 받습니다.")
	}
	vs, notes := localVaults(env)
	for _, n := range notes {
		fmt.Fprintln(io.Stderr, n)
	}
	sel := selectedPath(env)
	if p.bools["json"] {
		type row struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Path        string `json:"path"`
			Exists      bool   `json:"exists"`
			Linked      bool   `json:"linked"`
			ServerVault string `json:"serverVault"`
			ServerOwner string `json:"serverOwner"`
			Selected    bool   `json:"selected"`
		}
		rows := make([]row, 0, len(vs))
		for _, v := range vs {
			rows = append(rows, row{v.ID, v.Display, v.Path, v.Exists, v.Linked, v.ServerVault, v.ServerOwner, sel != "" && v.Path == sel})
		}
		enc := json.NewEncoder(io.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(rows)
		return exitOK
	}
	if len(vs) == 0 {
		if len(notes) == 0 {
			fmt.Fprintln(io.Stderr, "이 컴퓨터에서 옵시디언에 등록된 저장소를 찾지 못했습니다.")
		}
		return exitOK
	}
	printVaultTable(io.Stdout, vs, sel)
	return exitOK
}

// selectedPath is the folder `select` chose, or "" when there is none (or the file is unreadable).
func selectedPath(env Env) string {
	t, err := target.Load(env.ConfigPath)
	if err != nil {
		return ""
	}
	return canonicalPath(t.Path)
}

func printVaultTable(w stdWriter, vs []localVault, sel string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "번호\t이름\t연결\t경로")
	for i, v := range vs {
		mark := ""
		if sel != "" && v.Path == sel {
			mark = " *"
		}
		fmt.Fprintf(tw, "%d%s\t%s\t%s\t%s\n", i+1, mark, v.Display, v.describe(), v.Path)
	}
	tw.Flush()
}

// registerFolder registers dir in Obsidian's vault list and says what happened. It returns the exit
// code the outcome calls for (registration trouble never fails a download that succeeded).
func registerFolder(io IO, env Env, dir string, strict bool) int {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	res, err := obsidian.Register(env.obsidianDirs(), abs, env.now(), env.obsidianRunning)
	switch {
	case err == nil && res.Already:
		fmt.Fprintf(io.Stdout, "이미 옵시디언에 등록되어 있습니다: %s\n", abs)
		return exitOK
	case err == nil:
		fmt.Fprintf(io.Stdout, "옵시디언의 저장소 목록에 등록했습니다: %s\n", abs)
		return exitOK
	case errors.Is(err, obsidian.ErrRunning):
		fmt.Fprintf(io.Stderr, "옵시디언이 실행 중이라 저장소 목록에 등록하지 않았습니다.\n옵시디언을 완전히 종료한 뒤 `pumice-cli register %s` 를 실행해 주세요.\n", abs)
	case errors.Is(err, obsidian.ErrNoConfig):
		fmt.Fprintln(io.Stderr, "옵시디언 설정 파일을 찾지 못해 저장소 목록에 등록하지 않았습니다(옵시디언이 설치되어 있지 않을 수 있습니다).")
	default:
		fmt.Fprintf(io.Stderr, "옵시디언의 저장소 목록에 등록하지 못했습니다: %v\n", err)
	}
	if strict {
		return exitPartial
	}
	return exitOK
}

func cmdRegister(args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{})
	if err != nil || len(p.pos) != 1 {
		return usageError(io, "register 명령에는 폴더를 하나 지정해 주세요.")
	}
	if st, err := state.Load(p.pos[0]); err != nil || st.Vault == "" {
		fmt.Fprintf(io.Stderr, "%s 는 서버 저장소와 연결된 폴더가 아닙니다. 먼저 `pumice-cli pull` 로 받아 주세요.\n", p.pos[0])
		return exitUsage
	}
	return registerFolder(io, env, p.pos[0], true)
}
