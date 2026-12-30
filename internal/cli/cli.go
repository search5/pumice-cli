// Package cli is pumice-cli's command layer. Everything the commands touch (input, output,
// config location, host name, operating system) comes in through IO and Env so tests can drive it.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/search5/pumice-cli/internal/api"
	"github.com/search5/pumice-cli/internal/config"
	"github.com/search5/pumice-cli/internal/pathsafe"
	"github.com/search5/pumice-cli/internal/pull"
	"github.com/search5/pumice-cli/internal/serverurl"
	"github.com/search5/pumice-cli/internal/state"
	"github.com/search5/pumice-cli/internal/syncer"
)

// Version is set at build time with -ldflags "-X github.com/search5/pumice-cli/internal/cli.Version=...".
var Version = "dev"

const (
	exitOK      = 0
	exitPartial = 1
	exitUsage   = 2
	exitAuth    = 3
	exitConnect = 4
	exitE2EE    = 5
)

type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

type Env struct {
	ConfigPath string
	Hostname   string
	GOOS       string
}

const usage = `사용법:
  pumice-cli login <서버 주소> [--username 이름] [--password-stdin] [--device-name 이름]
  pumice-cli sync [폴더] [--vault 이름] [--owner 아이디] [--dry-run] [--allow-mass-delete]
                  [--conflict server-wins|client-wins] [--ignore 경로]...
  pumice-cli logout
  pumice-cli vaults [--json]
  pumice-cli pull <저장소> [대상 폴더] [--owner 아이디] [--overwrite] [--include-hidden=false]
  pumice-cli version
`

func Run(args []string, io IO, env Env) int {
	if len(args) == 0 {
		fmt.Fprint(io.Stderr, usage)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "login":
		return cmdLogin(ctx, args[1:], io, env)
	case "sync":
		return cmdSync(ctx, args[1:], io, env)
	case "logout":
		return cmdLogout(ctx, io, env)
	case "vaults":
		return cmdVaults(ctx, args[1:], io, env)
	case "pull":
		return cmdPull(ctx, args[1:], io, env)
	case "version", "--version":
		fmt.Fprintf(io.Stdout, "pumice-cli %s\n", Version)
		return exitOK
	case "help", "--help", "-h":
		fmt.Fprint(io.Stdout, usage)
		return exitOK
	}
	fmt.Fprintf(io.Stderr, "알 수 없는 명령입니다: %s\n\n%s", args[0], usage)
	return exitUsage
}

func usageError(io IO, msg string) int {
	fmt.Fprintf(io.Stderr, "%s\n\n%s", msg, usage)
	return exitUsage
}

func needLogin(io IO) int {
	fmt.Fprintln(io.Stderr, "로그인이 필요합니다. 먼저 `pumice-cli login <서버 주소>`를 실행해 주세요.")
	return exitAuth
}

func loadConfig(io IO, env Env) (config.Config, int) {
	c, err := config.Load(env.ConfigPath)
	if errors.Is(err, config.ErrNotLoggedIn) {
		return c, needLogin(io)
	}
	if err != nil {
		fmt.Fprintln(io.Stderr, err)
		return c, exitUsage
	}
	return c, -1
}

func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func cmdLogin(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{"username": kindString, "password-stdin": kindBool, "device-name": kindString})
	if err != nil {
		return usageError(io, err.Error())
	}
	if len(p.pos) != 1 {
		return usageError(io, "서버 주소를 하나 지정해 주세요.")
	}
	ep, err := serverurl.Parse(p.pos[0])
	if err != nil {
		return usageError(io, err.Error())
	}
	in := bufio.NewReader(io.Stdin)
	username := p.str["username"]
	if username == "" {
		fmt.Fprint(io.Stderr, "아이디: ")
		if username, err = readLine(in); err != nil || username == "" {
			return usageError(io, "아이디를 입력해 주세요.")
		}
	}
	var password string
	if p.bools["password-stdin"] {
		if password, err = readLine(in); err != nil {
			return usageError(io, "표준 입력에서 비밀번호를 읽을 수 없습니다.")
		}
	} else if f, ok := io.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(io.Stderr, "비밀번호: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(io.Stderr)
		if err != nil {
			return usageError(io, "비밀번호를 읽을 수 없습니다.")
		}
		password = string(b)
	} else {
		return usageError(io, "터미널이 아니므로 --password-stdin으로 비밀번호를 전달해 주세요.")
	}
	device := p.str["device-name"]
	if device == "" {
		device = "pumice-cli@" + env.Hostname
	}
	res, err := api.New(ep.HTTP).Login(ctx, username, password, device)
	if errors.Is(err, api.ErrUnauthorized) {
		fmt.Fprintln(io.Stderr, "로그인에 실패했습니다. 아이디나 비밀번호를 확인해 주세요.")
		return exitAuth
	}
	if err != nil {
		fmt.Fprintln(io.Stderr, err)
		return exitConnect
	}
	name := res.Username
	if name == "" {
		name = username
	}
	if err := config.Save(env.ConfigPath, config.Config{Server: ep.HTTP, Username: name, DeviceToken: res.DeviceToken, DeviceName: device}); err != nil {
		fmt.Fprintf(io.Stderr, "설정을 저장할 수 없습니다: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(io.Stdout, "%s 서버에 %s 계정으로 로그인했습니다(기기 이름: %s).\n", ep.HTTP, name, device)
	return exitOK
}

func cmdLogout(ctx context.Context, io IO, env Env) int {
	c, err := config.Load(env.ConfigPath)
	if errors.Is(err, config.ErrNotLoggedIn) {
		fmt.Fprintln(io.Stdout, "로그인되어 있지 않습니다.")
		return exitOK
	}
	if err != nil {
		fmt.Fprintln(io.Stderr, err)
		return exitUsage
	}
	if err := api.New(c.Server).Logout(ctx, c.DeviceToken); err != nil {
		fmt.Fprintln(io.Stderr, "서버에서 토큰을 지우지 못했습니다. 서버에 이 기기의 토큰이 남아 있을 수 있으니 대시보드의 기기 목록에서 지워 주세요.")
	}
	if err := config.Delete(env.ConfigPath); err != nil {
		fmt.Fprintf(io.Stderr, "설정 파일을 지울 수 없습니다: %v\n", err)
		return exitUsage
	}
	fmt.Fprintln(io.Stdout, "로그아웃했습니다.")
	return exitOK
}

func cmdVaults(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{"json": kindBool})
	if err != nil || len(p.pos) != 0 {
		return usageError(io, "vaults 명령은 --json 옵션만 받습니다.")
	}
	c, code := loadConfig(io, env)
	if code >= 0 {
		return code
	}
	own, shared, err := api.New(c.Server).Vaults(ctx, c.DeviceToken)
	if errors.Is(err, api.ErrUnauthorized) {
		return needLogin(io)
	}
	if err != nil {
		fmt.Fprintln(io.Stderr, err)
		return exitConnect
	}
	if p.bools["json"] {
		type sv struct {
			Owner    string `json:"owner"`
			VaultID  string `json:"vaultId"`
			Accepted bool   `json:"accepted"`
		}
		out := struct {
			Own    []string `json:"own"`
			Shared []sv     `json:"shared"`
		}{Own: append([]string{}, own...), Shared: []sv{}}
		for _, s := range shared {
			out.Shared = append(out.Shared, sv{s.Owner, s.VaultID, s.Accepted})
		}
		enc := json.NewEncoder(io.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(out)
		return exitOK
	}
	for _, v := range own {
		fmt.Fprintln(io.Stdout, v)
	}
	for _, s := range shared {
		line := fmt.Sprintf("%s (소유자: %s)", s.VaultID, s.Owner)
		if !s.Accepted {
			line += " (초대 대기)"
		}
		fmt.Fprintln(io.Stdout, line)
	}
	return exitOK
}

func cmdPull(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{"owner": kindString, "overwrite": kindBool, "include-hidden": kindBool})
	if err != nil {
		return usageError(io, err.Error())
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return usageError(io, "pull 명령에는 저장소 이름과 선택적으로 대상 폴더를 지정해 주세요.")
	}
	vault := p.pos[0]
	dest := vault
	if len(p.pos) == 2 {
		dest = p.pos[1]
	} else if err := pathsafe.Check(vault, env.GOOS); err != nil {
		return usageError(io, fmt.Sprintf("저장소 이름을 폴더 이름으로 쓸 수 없으니 대상 폴더를 지정해 주세요: %v", err))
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
	includeHidden := true
	if v, ok := p.bools["include-hidden"]; ok {
		includeHidden = v
	}
	res, err := pull.Run(ctx, pull.Options{
		WSURL: ep.WS, Token: c.DeviceToken, Vault: vault, Owner: p.str["owner"], Dest: dest,
		Overwrite: p.bools["overwrite"], IncludeHidden: includeHidden, GOOS: env.GOOS,
		Username: c.Username, DeviceName: c.DeviceName, Progress: io.Stderr,
	})
	if errors.Is(err, pull.ErrAuth) {
		fmt.Fprintln(io.Stderr, "서버가 로그인 정보를 거절했습니다. `pumice-cli login`을 다시 실행해 주세요.")
		return exitAuth
	}
	if errors.Is(err, pull.ErrEncrypted) {
		fmt.Fprintln(io.Stderr, err)
		return exitE2EE
	}
	if errors.Is(err, pull.ErrConnect) {
		fmt.Fprintln(io.Stderr, err)
		return exitConnect
	}
	if err != nil {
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
	if len(res.Failed) > 0 || len(res.Rejected) > 0 {
		return exitPartial
	}
	return exitOK
}

func cmdSync(ctx context.Context, args []string, io IO, env Env) int {
	p, err := parseArgs(args, map[string]flagKind{
		"vault": kindString, "owner": kindString, "dry-run": kindBool, "allow-mass-delete": kindBool,
		"conflict": kindString, "ignore": kindList,
	})
	if err != nil {
		return usageError(io, err.Error())
	}
	if len(p.pos) > 1 {
		return usageError(io, "sync 명령에는 폴더를 하나만 지정해 주세요.")
	}
	conflict := syncer.ServerWins
	switch v := p.str["conflict"]; v {
	case "", "server-wins":
	case "client-wins":
		conflict = syncer.ClientWins
	default:
		return usageError(io, fmt.Sprintf("--conflict 값은 server-wins 또는 client-wins여야 합니다: %q", v))
	}
	dir := "."
	if len(p.pos) == 1 {
		dir = p.pos[0]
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
	res, err := syncer.Run(ctx, syncer.Options{
		WSURL: ep.WS, Token: c.DeviceToken, Vault: p.str["vault"], Owner: p.str["owner"], Dest: dir,
		GOOS: env.GOOS, Hostname: env.Hostname, Username: c.Username, DeviceName: c.DeviceName,
		DryRun: p.bools["dry-run"], AllowMassDelete: p.bools["allow-mass-delete"], Progress: io.Stderr,
		Conflict: conflict, Ignore: p.lists["ignore"],
	})
	switch {
	case errors.Is(err, syncer.ErrNoVault):
		return usageError(io, err.Error())
	case errors.Is(err, pull.ErrAuth):
		fmt.Fprintln(io.Stderr, "서버가 로그인 정보를 거절했습니다. `pumice-cli login`을 다시 실행해 주세요.")
		return exitAuth
	case errors.Is(err, pull.ErrEncrypted):
		fmt.Fprintln(io.Stderr, err)
		return exitE2EE
	case errors.Is(err, pull.ErrConnect):
		fmt.Fprintln(io.Stderr, err)
		return exitConnect
	case errors.Is(err, state.ErrLocked), errors.Is(err, syncer.ErrMassDelete):
		fmt.Fprintln(io.Stderr, err)
		return exitPartial
	case err != nil:
		fmt.Fprintln(io.Stderr, err)
		return exitPartial
	}
	for _, r := range res.Rejected {
		fmt.Fprintf(io.Stderr, "건너뜀: %s (%s)\n", r.Path, r.Reason)
	}
	if p.bools["dry-run"] {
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
