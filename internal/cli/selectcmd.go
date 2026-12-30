package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/search5/pumice-cli/internal/prompt"
	"github.com/search5/pumice-cli/internal/state"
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

func cmdSelect(args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{"show": kindBool, "clear": kindBool, "json": kindBool, "yes": kindBool, "local": kindString})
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
	if !given {
		anyLinked := false
		for _, v := range vs {
			if v.Exists && v.Linked {
				anyLinked = true
			}
		}
		if len(vs) > 0 {
			printVaultTable(io.Stdout, vs, selectedPath(env))
		}
		if !anyLinked {
			fmt.Fprintln(io.Stderr, "서버와 연결된 저장소가 없습니다. 먼저 `pumice-cli clone`으로 저장소를 받아 주세요.")
			return exitUsage
		}
		if !env.Interactive {
			fmt.Fprintln(io.Stderr, "고를 저장소의 이름이나 번호를 지정해 주세요(터미널이 아니라 물어볼 수 없습니다).")
			return exitUsage
		}
		pr := prompt.New(io.Stdin, io.Stderr)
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
			ok, _ := prompt.New(io.Stdin, io.Stderr).Confirm("바꿀까요?")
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
	return exitOK
}

// selectable says why a vault can't be the sync target ("" when it can).
func selectable(v localVault) (localVault, string) {
	switch {
	case !v.Exists:
		return v, fmt.Sprintf("%s 폴더가 없어 고를 수 없습니다.", v.Path)
	case !v.Linked:
		return v, fmt.Sprintf("%s 는 서버 저장소와 연결된 폴더가 아니라 고를 수 없습니다. 먼저 `pumice-cli clone`으로 받아 주세요.", v.Path)
	}
	return v, ""
}
