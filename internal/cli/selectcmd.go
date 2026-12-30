package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/search5/pumice-cli/internal/api"
	"github.com/search5/pumice-cli/internal/prompt"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/syncer"
	"github.com/search5/pumice-cli/internal/target"
)

// targetStatus: 정상 / 폴더 없음 / 연결 끊김, judged from the folder itself.
func targetStatus(t target.Target) string {
	if fi, err := os.Stat(t.Path); err != nil || !fi.IsDir() {
		return "폴더 없음"
	}
	if st, err := state.Load(t.Path); err != nil || st.Vault != t.Vault || st.Owner != t.Owner {
		return "연결 끊김"
	}
	return "정상"
}

func cmdSelect(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{"show": kindBool, "clear": kindBool, "json": kindBool, "yes": kindBool, "local": kindString, "vault": kindString, "owner": kindString})
	if err != nil {
		return usageError(io, err.Error())
	}
	if len(p.pos) > 1 {
		return usageError(io, "select 명령에는 이름이나 폴더를 하나만 지정해 주세요.")
	}
	given := len(p.pos) > 0 || p.str["local"] != ""
	if p.bools["show"] && p.bools["clear"] {
		return usageError(io, "--show와 --clear는 함께 쓸 수 없습니다.")
	}
	if (p.bools["show"] || p.bools["clear"]) && given {
		return usageError(io, "--show와 --clear는 이름이나 폴더와 함께 쓸 수 없습니다.")
	}
	if (p.bools["show"] || p.bools["clear"]) && (p.str["vault"] != "" || p.str["owner"] != "") {
		return usageError(io, "--vault와 --owner는 --show, --clear와 함께 쓸 수 없습니다.")
	}
	if p.bools["json"] && !p.bools["show"] {
		return usageError(io, "--json은 --show와 함께 씁니다.")
	}

	cur, curErr := target.Load(env.ConfigPath)
	broken := curErr != nil && !errors.Is(curErr, target.ErrNone)

	switch {
	case p.bools["show"]:
		if broken {
			fmt.Fprintln(io.Stderr, curErr)
			return exitUsage
		}
		if curErr != nil {
			if p.bools["json"] {
				fmt.Fprintln(io.Stdout, `{"selected": false}`)
			} else {
				fmt.Fprintln(io.Stdout, "선택된 동기화 대상이 없습니다. `pumice-cli select`로 고르세요.")
			}
			return exitOK
		}
		status := targetStatus(cur)
		if p.bools["json"] {
			enc := json.NewEncoder(io.Stdout)
			enc.SetIndent("", "  ")
			enc.Encode(map[string]any{"selected": true, "path": cur.Path, "vault": cur.Vault, "owner": cur.Owner, "status": status})
			return exitOK
		}
		fmt.Fprintf(io.Stdout, "동기화 대상: %s (서버 %s) [%s]\n", cur.Path, cur.Vault, status)
		return exitOK
	case p.bools["clear"]:
		if err := target.Clear(env.ConfigPath); err != nil {
			fmt.Fprintln(io.Stderr, err)
			return exitUsage
		}
		fmt.Fprintln(io.Stdout, "동기화 대상 선택을 해제했습니다.")
		return exitOK
	}
	if broken {
		fmt.Fprintln(io.Stderr, curErr)
		return exitUsage
	}

	vs, notes := localVaults(env)
	for _, n := range notes {
		fmt.Fprintln(io.Stderr, n)
	}
	var chosen localVault
	pr := prompt.New(io.Stdin, io.Stderr)
	if !given {
		anyUsable := false
		for _, v := range vs {
			if v.Exists {
				anyUsable = true
			}
		}
		if len(vs) > 0 {
			printVaultTable(io.Stdout, vs, selectedPath(env))
		}
		if !anyUsable {
			fmt.Fprintln(io.Stderr, "고를 수 있는 저장소가 없습니다. 옵시디언에 등록된 저장소가 없거나 폴더가 모두 사라졌습니다. `pumice-cli clone`으로 저장소를 받아 주세요.")
			return exitUsage
		}
		if !env.Interactive {
			fmt.Fprintln(io.Stderr, "고를 저장소의 이름이나 번호를 지정해 주세요(터미널이 아니라 물어볼 수 없습니다).")
			return exitUsage
		}
		for try := 0; ; try++ {
			if try == 3 {
				fmt.Fprintln(io.Stderr, "올바른 번호를 입력하지 않아 중단했습니다.")
				return exitUsage
			}
			ans, err := pr.Ask("동기화할 저장소 번호(취소: 빈 입력)")
			if err != nil {
				fmt.Fprintln(io.Stderr, err)
				return exitOK
			}
			n, convErr := strconv.Atoi(strings.TrimSpace(ans))
			if convErr != nil || n < 1 || n > len(vs) {
				fmt.Fprintf(io.Stderr, "올바른 번호가 아닙니다(1~%d).\n", len(vs))
				continue
			}
			if v, why := selectable(vs[n-1]); why != "" {
				fmt.Fprintln(io.Stderr, why)
				continue
			} else {
				chosen = v
			}
			break
		}
	} else {
		sel := p.str["local"]
		if len(p.pos) == 1 {
			sel = p.pos[0]
		}
		v, err := resolveVault(vs, sel, true)
		if err != nil {
			fmt.Fprintln(io.Stderr, err)
			return exitUsage
		}
		var why string
		if chosen, why = selectable(v); why != "" {
			fmt.Fprintln(io.Stderr, why)
			return exitUsage
		}
	}

	linkCode := exitOK
	if !chosen.Linked {
		linked, code, done := linkExisting(ctx, io, env, pr, chosen, p.str["vault"], p.str["owner"], p.bools["yes"])
		if done {
			return code
		}
		chosen, linkCode = linked, code
	} else if p.str["vault"] != "" || p.str["owner"] != "" {
		return usageError(io, "--vault와 --owner는 서버 저장소와 연결되지 않은 폴더에만 쓸 수 있습니다.")
	}

	next := target.Target{Path: chosen.Path, Vault: chosen.ServerVault, Owner: chosen.ServerOwner}
	if curErr == nil {
		if canonicalPath(cur.Path) == chosen.Path {
			fmt.Fprintf(io.Stderr, "이미 동기화 대상으로 선택되어 있습니다: %s\n", chosen.Path)
			return exitOK
		}
		fmt.Fprintf(io.Stderr, "동기화 대상을 %s(서버 %s)에서 %s(서버 %s)로 바꿉니다.\n", cur.Path, cur.Vault, next.Path, next.Vault)
		if !p.bools["yes"] {
			if !env.Interactive {
				return usageError(io, "대상을 바꾸려면 확인이 필요합니다. 터미널이 아니므로 --yes를 붙여 주세요.")
			}
			ok, _ := pr.Confirm("바꿀까요?")
			if !ok {
				fmt.Fprintln(io.Stderr, "바꾸지 않았습니다.")
				return exitOK
			}
		}
	}
	if err := target.Save(env.ConfigPath, next); err != nil {
		fmt.Fprintf(io.Stderr, "선택을 저장할 수 없습니다: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(io.Stdout, "동기화 대상: %s (서버 %s)\n", next.Path, next.Vault)
	return linkCode
}

// selectable says why a vault can't be the sync target ("" when it can). A folder that isn't linked
// yet can be chosen: choosing it links it first.
func selectable(v localVault) (localVault, string) {
	if !v.Exists {
		return v, fmt.Sprintf("%s 폴더가 없어 고를 수 없습니다.", v.Path)
	}
	return v, ""
}

// linkExisting connects a folder this tool hasn't handled (one the plugin has been syncing, say) to a
// server vault by a first sync. done is true when the command should end with code: the user
// declined, or something failed. Otherwise the returned vault is linked and ready to be selected.
func linkExisting(ctx context.Context, io IO, env Env, pr *prompt.Prompter, v localVault, vault, owner string, yes bool) (localVault, int, bool) {
	c, code := loadConfig(io, env)
	if code >= 0 {
		return v, code, true
	}
	if vault == "" {
		if !env.Interactive {
			return v, usageError(io, "연결할 서버 저장소를 --vault로 지정해 주세요(터미널이 아니라 목록에서 고르게 할 수 없습니다)."), true
		}
		list, err := listServerVaults(ctx, c)
		if errors.Is(err, api.ErrUnauthorized) {
			return v, needLogin(io), true
		}
		if err != nil {
			fmt.Fprintln(io.Stderr, err)
			return v, exitConnect, true
		}
		if len(list) == 0 {
			fmt.Fprintln(io.Stderr, "서버에 연결할 수 있는 저장소가 없습니다.")
			return v, exitUsage, true
		}
		items := make([]string, len(list))
		for i, sv := range list {
			items[i] = sv.Name
			if sv.Owner != "" {
				items[i] += " (소유자: " + sv.Owner + ")"
			}
			if sv.Owner == "" && sv.Name == v.Name {
				items[i] += "  <- 폴더 이름과 같음"
			}
		}
		i, err := pr.Choose(fmt.Sprintf("%s 와 연결할 서버 저장소를 고르세요.", v.Path), items)
		if err != nil {
			return v, askFailed(io, err), true
		}
		vault, owner = list[i].Name, list[i].Owner
	}
	if path, ok := findDownloaded(env, vault, owner); ok {
		fmt.Fprintf(io.Stderr, "서버 저장소 %q은(는) 이미 %s 와 연결되어 있어 이 폴더와는 연결하지 않습니다. 그 폴더를 쓰려면 `pumice-cli select`로 고르세요.\n", vault, path)
		return v, exitUsage, true
	}
	if !yes && !env.Interactive {
		return v, usageError(io, "처음 연결하는 폴더는 확인이 필요합니다. 터미널이 아니므로 --yes를 붙여 주세요."), true
	}
	if fi, err := os.Stat(filepath.Join(v.Path, ".obsidian", "plugins", "pumice")); err == nil && fi.IsDir() {
		fmt.Fprintln(io.Stderr, "이 폴더를 Pumice 플러그인으로도 동기화하고 있다면 한쪽만 쓰는 편이 안전합니다.")
	}
	if code := syncOne(ctx, io, env, c, v.Path, syncSettings{vault: vault, owner: owner, yes: yes, conflict: syncer.ServerWins, pr: pr}); code != exitOK {
		if st, err := state.Load(v.Path); err != nil || st.Vault == "" { // nothing was linked
			return v, code, true
		}
		// linked, but some files failed: carry on and select it, then report the failure
		v.Linked, v.ServerVault, v.ServerOwner = true, vault, owner
		fmt.Fprintln(io.Stderr, "일부 파일을 맞추지 못했습니다. 다시 `pumice-cli sync`를 실행해 주세요.")
		return v, code, false
	}
	st, err := state.Load(v.Path)
	if err != nil || st.Vault == "" {
		fmt.Fprintln(io.Stderr, "연결하지 않았으므로 동기화 대상으로 선택하지 않았습니다.")
		return v, exitOK, true
	}
	v.Linked, v.ServerVault, v.ServerOwner = true, st.Vault, st.Owner
	return v, exitOK, false
}
