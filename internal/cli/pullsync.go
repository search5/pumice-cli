package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/search5/pumice-cli/internal/api"
	"github.com/search5/pumice-cli/internal/config"
	"github.com/search5/pumice-cli/internal/prompt"
	"github.com/search5/pumice-cli/internal/pull"
	"github.com/search5/pumice-cli/internal/serverurl"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/syncer"
	"github.com/search5/pumice-cli/internal/target"
)

// askFailed turns a prompt error into an exit code: cancelling is not a failure.
func askFailed(io IO, err error) int {
	fmt.Fprintln(io.Stderr, err)
	if errors.Is(err, prompt.ErrCancelled) {
		return exitOK
	}
	return exitUsage
}

type serverVault struct{ Name, Owner string }

func listServerVaults(ctx context.Context, c config.Config) ([]serverVault, error) {
	own, shared, err := api.New(c.Server).Vaults(ctx, c.DeviceToken)
	if err != nil {
		return nil, err
	}
	var out []serverVault
	for _, n := range own {
		out = append(out, serverVault{Name: n})
	}
	for _, s := range shared {
		if s.Accepted {
			out = append(out, serverVault{Name: s.VaultID, Owner: s.Owner})
		}
	}
	return out, nil
}

// findDownloaded returns the folder, among Obsidian's registered vaults, that already holds this
// server vault.
func findDownloaded(env Env, vault, owner string) (string, bool) {
	vs, _ := localVaults(env)
	for _, v := range vs {
		if v.Exists && v.Linked && v.ServerVault == vault && v.ServerOwner == owner {
			return v.Path, true
		}
	}
	return "", false
}

func alreadyDownloaded(io IO, vault, path string) int {
	fmt.Fprintf(io.Stderr, "서버 저장소 %q은(는) 이미 %s 에 받아 두었습니다.\n다시 받지 않습니다. 변경 내용을 맞추려면 `pumice-cli sync` 를 실행해 주세요.\n", vault, path)
	return exitUsage
}

func cmdPull(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{
		"owner": kindString, "overwrite": kindBool, "include-hidden": kindBool, "local": kindString, "no-register": kindBool, "no-select": kindBool,
	})
	if err != nil {
		return usageError(io, err.Error())
	}
	if len(p.pos) > 2 {
		return usageError(io, "clone 명령에는 저장소 이름과 선택적으로 대상 폴더를 지정해 주세요.")
	}
	if len(p.pos) == 2 && p.str["local"] != "" {
		return usageError(io, "대상 폴더와 --local은 함께 쓸 수 없습니다.")
	}
	if len(p.pos) == 0 && !env.Interactive {
		return usageError(io, "저장소 이름을 지정해 주세요(터미널이 아니라 목록에서 고르게 할 수 없습니다).")
	}
	c, code := loadConfig(io, env)
	if code >= 0 {
		return code
	}
	ep, err := serverurl.Parse(c.Server)
	if err != nil {
		fmt.Fprintf(io.Stderr, "설정 파일의 서버 주소가 올바르지 않습니다: %v\n", err)
		return exitUsage
	}
	pr := prompt.New(io.Stdin, io.Stderr)

	// 1. which server vault
	var vault string
	owner := p.str["owner"]
	if len(p.pos) >= 1 {
		vault = p.pos[0]
	} else {
		list, err := listServerVaults(ctx, c)
		if errors.Is(err, api.ErrUnauthorized) {
			return needLogin(io)
		}
		if err != nil {
			fmt.Fprintln(io.Stderr, err)
			return exitConnect
		}
		if len(list) == 0 {
			fmt.Fprintln(io.Stderr, "서버에 받을 수 있는 저장소가 없습니다.")
			return exitOK
		}
		items := make([]string, len(list))
		for i, v := range list {
			items[i] = v.Name
			if v.Owner != "" {
				items[i] += " (소유자: " + v.Owner + ")"
			}
		}
		i, err := pr.Choose("서버에서 받을 저장소를 고르세요.", items)
		if err != nil {
			return askFailed(io, err)
		}
		vault, owner = list[i].Name, list[i].Owner
	}

	// 2. never download the same server vault twice
	if path, ok := findDownloaded(env, vault, owner); ok {
		return alreadyDownloaded(io, vault, path)
	}

	// 3. which folder
	var dest string
	locals, notes := localVaults(env)
	for _, n := range notes {
		fmt.Fprintln(io.Stderr, n)
	}
	switch {
	case len(p.pos) == 2:
		dest = p.pos[1]
	case p.str["local"] != "":
		v, err := resolveLocal(locals, p.str["local"])
		if err != nil {
			fmt.Fprintln(io.Stderr, err)
			return exitUsage
		}
		dest = v.Path
	case !env.Interactive:
		return usageError(io, "대상 폴더나 --local을 지정해 주세요(터미널이 아니라 목록에서 고르게 할 수 없습니다).")
	default:
		var cands []localVault
		var items []string
		for _, v := range locals {
			if v.Exists && !v.Linked {
				cands = append(cands, v)
				items = append(items, fmt.Sprintf("%s  %s", v.Display, v.Path))
			}
		}
		items = append(items, "새 폴더에 받기(경로 입력)")
		i, err := pr.Choose("받을 폴더를 고르세요(옵시디언에 등록된 저장소).", items)
		if err != nil {
			return askFailed(io, err)
		}
		if i < len(cands) {
			dest = cands[i].Path
		} else if dest, err = pr.Ask("새 폴더 경로"); err != nil {
			return askFailed(io, err)
		}
	}
	if st, err := state.Load(dest); err == nil && st.Vault != "" {
		if st.Vault == vault && st.Owner == owner {
			return alreadyDownloaded(io, vault, dest)
		}
		fmt.Fprintf(io.Stderr, "%s 는 이미 다른 서버 저장소 %q와 연결된 폴더입니다. 다른 폴더를 지정해 주세요.\n", dest, st.Vault)
		return exitUsage
	}

	includeHidden := true
	if v, ok := p.bools["include-hidden"]; ok {
		includeHidden = v
	}
	res, err := pull.Run(ctx, pull.Options{
		WSURL: ep.WS, Token: c.DeviceToken, Vault: vault, Owner: owner, Dest: dest,
		Overwrite: p.bools["overwrite"], IncludeHidden: includeHidden, GOOS: env.GOOS,
		Username: c.Username, DeviceName: c.DeviceName, Progress: io.Stderr,
	})
	switch {
	case errors.Is(err, pull.ErrAuth):
		fmt.Fprintln(io.Stderr, "서버가 로그인 정보를 거절했습니다. `pumice-cli login`을 다시 실행해 주세요.")
		return exitAuth
	case errors.Is(err, pull.ErrEncrypted):
		fmt.Fprintln(io.Stderr, err)
		return exitE2EE
	case errors.Is(err, pull.ErrConnect):
		fmt.Fprintln(io.Stderr, err)
		return exitConnect
	case err != nil:
		fmt.Fprintln(io.Stderr, err)
		return exitPartial
	}
	for _, r := range res.Rejected {
		fmt.Fprintf(io.Stderr, "받지 않음: %s (%s)\n", r.Path, r.Reason)
	}
	for _, f := range res.Failed {
		fmt.Fprintf(io.Stderr, "실패: %s\n", f)
	}
	skipped := res.Same + res.Different + len(res.Rejected)
	fmt.Fprintf(io.Stdout, "받음 %d, 건너뜀 %d, 실패 %d\n", res.Downloaded, skipped, len(res.Failed))
	if !p.bools["no-register"] {
		registerFolder(io, env, dest, false)
	}
	if !p.bools["no-select"] {
		selectCloned(io, env, dest)
	}
	if len(res.Failed) > 0 || len(res.Rejected) > 0 {
		return exitPartial
	}
	return exitOK
}

// syncExit maps a sync error to an exit code; ok is false when err is nil.
func syncExit(io IO, err error) (int, bool) {
	switch {
	case err == nil:
		return 0, false
	case errors.Is(err, syncer.ErrNoVault):
		return usageError(io, err.Error()), true
	case errors.Is(err, pull.ErrAuth):
		fmt.Fprintln(io.Stderr, "서버가 로그인 정보를 거절했습니다. `pumice-cli login`을 다시 실행해 주세요.")
		return exitAuth, true
	case errors.Is(err, pull.ErrEncrypted):
		fmt.Fprintln(io.Stderr, err)
		return exitE2EE, true
	case errors.Is(err, pull.ErrConnect):
		fmt.Fprintln(io.Stderr, err)
		return exitConnect, true
	}
	fmt.Fprintln(io.Stderr, err)
	return exitPartial, true
}

type syncSettings struct {
	vault, owner           string
	dryRun, allowMass, yes bool
	conflict               syncer.Conflict
	ignore                 []string
	// pr, when set, is the prompter in use: a second one on the same input would lose what the
	// first already read ahead.
	pr *prompt.Prompter
}

func cmdSync(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{
		"vault": kindString, "owner": kindString, "dry-run": kindBool, "allow-mass-delete": kindBool,
		"conflict": kindString, "ignore": kindList, "local": kindString, "all": kindBool, "yes": kindBool,
	})
	if err != nil {
		return usageError(io, err.Error())
	}
	if len(p.pos) > 1 {
		return usageError(io, "sync 명령에는 폴더를 하나만 지정해 주세요.")
	}
	if p.bools["all"] {
		return usageError(io, "--all은 지원하지 않습니다. 한 번에 하나만 맞춥니다. 저장소를 바꾸려면 `pumice-cli select`를 쓰세요.")
	}
	if len(p.pos) == 1 && p.str["local"] != "" {
		return usageError(io, "폴더와 --local은 함께 쓸 수 없습니다.")
	}
	set := syncSettings{
		vault: p.str["vault"], owner: p.str["owner"], dryRun: p.bools["dry-run"], allowMass: p.bools["allow-mass-delete"],
		yes: p.bools["yes"], conflict: syncer.ServerWins, ignore: p.lists["ignore"],
	}
	switch v := p.str["conflict"]; v {
	case "", "server-wins":
	case "client-wins":
		set.conflict = syncer.ClientWins
	default:
		return usageError(io, fmt.Sprintf("--conflict 값은 server-wins 또는 client-wins여야 합니다: %q", v))
	}
	c, code := loadConfig(io, env)
	if code >= 0 {
		return code
	}
	if _, err := serverurl.Parse(c.Server); err != nil {
		fmt.Fprintf(io.Stderr, "설정 파일의 서버 주소가 올바르지 않습니다: %v\n", err)
		return exitUsage
	}

	dir := ""
	switch {
	case len(p.pos) == 1:
		dir = p.pos[0]
	case p.str["local"] != "":
		locals, notes := localVaults(env)
		for _, n := range notes {
			fmt.Fprintln(io.Stderr, n)
		}
		v, err := resolveLocal(locals, p.str["local"])
		if err != nil {
			fmt.Fprintln(io.Stderr, err)
			return exitUsage
		}
		dir = v.Path
	case set.vault != "":
		dir = "."
	default:
		t, err := target.Load(env.ConfigPath)
		if errors.Is(err, target.ErrNone) {
			fmt.Fprintln(io.Stderr, "동기화할 저장소가 선택되어 있지 않습니다. `pumice-cli select`로 고르거나 폴더를 지정해 주세요.")
			return exitUsage
		}
		if err != nil {
			fmt.Fprintln(io.Stderr, err)
			return exitUsage
		}
		if st, err := state.Load(t.Path); err != nil || st.Vault != t.Vault || st.Owner != t.Owner {
			fmt.Fprintf(io.Stderr, "선택된 폴더 %s 가 없거나 더는 서버 저장소 %q와 연결되어 있지 않습니다. `pumice-cli select`로 다시 골라 주세요.\n", t.Path, t.Vault)
			return exitUsage
		}
		dir = t.Path
		fmt.Fprintf(io.Stderr, "동기화할 저장소: %s (서버 %s)\n", dir, t.Vault)
	}
	return syncOne(ctx, io, env, c, dir, set)
}

// syncOne synchronises one folder. A folder that isn't linked yet is shown a summary first, because
// its local files are about to be uploaded to the named server vault.
func syncOne(ctx context.Context, io IO, env Env, c config.Config, dir string, set syncSettings) int {
	ep, _ := serverurl.Parse(c.Server)
	opts := syncer.Options{
		WSURL: ep.WS, Token: c.DeviceToken, Vault: set.vault, Owner: set.owner, Dest: dir,
		GOOS: env.GOOS, Hostname: env.Hostname, Username: c.Username, DeviceName: c.DeviceName,
		DryRun: set.dryRun, AllowMassDelete: set.allowMass, Progress: io.Stderr,
		Conflict: set.conflict, Ignore: set.ignore,
	}
	if _, err := state.Load(dir); errors.Is(err, state.ErrNoState) && set.vault != "" && !set.dryRun {
		preview := opts
		preview.DryRun = true
		res, err := syncer.Run(ctx, preview)
		if code, failed := syncExit(io, err); failed {
			return code
		}
		up, down := 0, 0
		for _, line := range res.Plan {
			switch {
			case strings.HasPrefix(line, "올리기:"):
				up++
			case strings.HasPrefix(line, "받기:"):
				down++
			}
		}
		fmt.Fprintf(io.Stderr, "서버 저장소 %q와 폴더 %s 를 처음 맞춥니다. 올릴 파일 %d개, 받을 파일 %d개입니다.\n", set.vault, dir, up, down)
		if !set.yes {
			if !env.Interactive {
				return usageError(io, "처음 맞추는 폴더는 확인이 필요합니다. 터미널이 아니므로 --yes를 붙여 주세요.")
			}
			pr := set.pr
			if pr == nil {
				pr = prompt.New(io.Stdin, io.Stderr)
			}
			ok, _ := pr.Confirm("진행할까요?")
			if !ok {
				fmt.Fprintln(io.Stderr, "취소했습니다. 아무것도 바꾸지 않았습니다.")
				return exitOK
			}
		}
	}
	res, err := syncer.Run(ctx, opts)
	if code, failed := syncExit(io, err); failed {
		return code
	}
	for _, r := range res.Rejected {
		fmt.Fprintf(io.Stderr, "건너뜀: %s (%s)\n", r.Path, r.Reason)
	}
	if set.dryRun {
		for _, line := range res.Plan {
			fmt.Fprintln(io.Stdout, line)
		}
		fmt.Fprintf(io.Stdout, "(--dry-run) 계획 %d건, 아무것도 바꾸지 않았습니다\n", len(res.Plan))
		return exitOK
	}
	for _, f := range res.Failed {
		fmt.Fprintf(io.Stderr, "실패: %s\n", f)
	}
	fmt.Fprintf(io.Stdout, "올림 %d, 받음 %d, 삭제 %d, 병합 %d, 충돌 백업 %d, 삭제 되살림 %d, 건너뜀 %d, 실패 %d\n",
		res.Uploaded, res.Downloaded, res.Deleted, res.Merged, res.ConflictBackups, res.RestoredDeletions,
		res.Skipped, len(res.Failed))
	if len(res.Failed) > 0 {
		return exitPartial
	}
	return exitOK
}

// selectCloned makes a freshly cloned folder the sync target and says so, naming the folder it replaces.
func selectCloned(io IO, env Env, dir string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	abs = canonicalPath(abs)
	st, err := state.Load(abs)
	if err != nil || st.Vault == "" {
		return
	}
	prev, perr := target.Load(env.ConfigPath)
	if perr != nil && !errors.Is(perr, target.ErrNone) {
		fmt.Fprintf(io.Stderr, "동기화 대상을 바꾸지 못했습니다: %v\n", perr)
		return
	}
	if err := target.Save(env.ConfigPath, target.Target{Path: abs, Vault: st.Vault, Owner: st.Owner}); err != nil {
		fmt.Fprintf(io.Stderr, "동기화 대상을 저장하지 못했습니다: %v\n", err)
		return
	}
	fmt.Fprintf(io.Stdout, "동기화 대상: %s (서버 %s)\n", abs, st.Vault)
	if perr == nil && canonicalPath(prev.Path) != abs {
		fmt.Fprintf(io.Stdout, "동기화 대상을 %s에서 %s로 바꿨습니다. 다른 저장소를 맞추려면 `pumice-cli select`를 실행해 주세요.\n", prev.Path, abs)
	}
}
