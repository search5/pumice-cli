# pumice-cli

Pumice 서버에 로그인해서 서버에 있는 저장소(vault)를 폴더로 내려받고(`clone`), 필요할 때 한 번씩 서버와
양방향으로 맞추는(`sync`) 명령줄 도구입니다. 윈도우, 맥, 리눅스(amd64, arm64)에서 실행 파일 하나로
동작합니다.

`sync`는 상주하지 않고 실행할 때마다 한 번 맞추고 끝납니다(주기 실행은 cron이나 작업 스케줄러에 맡기십시오).
노트 읽기와 쓰기는 옵시디언이나 obsidian-cli가 맡고, 실시간 동기화는 옵시디언의
[Pumice 플러그인](https://github.com/search5/pumice)이 맡습니다.

## 설치

[Releases](https://github.com/search5/pumice-cli/releases)에서 운영체제에 맞는 파일을 받아 압축을 풀고,
`pumice-cli`(윈도우는 `pumice-cli.exe`)를 `PATH`에 있는 폴더에 두십시오. 직접 빌드하려면 Go 1.24 이상에서
`go build ./cmd/pumice-cli`를 실행합니다.

## 사용법

```
pumice-cli login <서버 주소> [--username 이름] [--password-stdin] [--device-name 이름]
pumice-cli vaults [--json]
pumice-cli folders [--json]
pumice-cli clone [<저장소>] [대상 폴더] [--owner 아이디] [--local 이름|번호|경로] [--overwrite]
                 [--include-hidden=false] [--no-register] [--no-select]
pumice-cli select [이름|폴더|번호] [--vault 저장소 [--owner 아이디]] [--yes] [--show [--json]] [--clear]
pumice-cli register <폴더>
pumice-cli sync [폴더] [--local 이름|번호|경로] [--yes] [--vault 이름] [--owner 아이디] [--dry-run] [--allow-mass-delete]
                [--conflict server-wins|client-wins] [--ignore 경로]...
pumice-cli logout
pumice-cli version
```

```
$ pumice-cli login https://pumice.example.com --username alice
$ pumice-cli vaults
Obsidian
wiki
team (소유자: bob)
$ pumice-cli clone Obsidian ~/Documents/Obsidian
받음 1250, 건너뜀 0, 실패 0
```

- **이 컴퓨터의 옵시디언 저장소**: 옵시디언이 등록해 둔 저장소 목록(`obsidian.json`)을 읽어 위치를 압니다.
  `pumice-cli folders`로 이름, 서버 저장소와의 연결 여부, 경로를 봅니다(로그인 없이 됩니다). 설정 폴더는
  리눅스 `~/.config/obsidian`(플랫팩, 스냅 포함), 맥 `~/Library/Application Support/obsidian`, 윈도우
  `%APPDATA%\obsidian`이며 환경 변수 `PUMICE_OBSIDIAN_CONFIG`로 바꿀 수 있습니다.
- **동기화할 저장소는 한 번에 하나**: `pumice-cli select`가 이 컴퓨터의 옵시디언 저장소를 모두 보여 주고(이름을
  주면 바로) 맞출 저장소를 하나 고릅니다. 이후 인자 없는 `sync`는 어느 폴더에서 실행해도 그 저장소를 맞춥니다.
  다른 저장소로 바꿀 때는 `select`로 다시 고릅니다(확인을 받습니다). `select --show`로 현재 선택을 보고
  `--clear`로 해제합니다. `clone`은 처음 받은 폴더를 바로 선택합니다(`--no-select`로 끔). 폴더나 `--local`을
  준 `sync`는 그 한 번만 그 폴더를 맞추고 선택은 바꾸지 않습니다. 표준 입력이 터미널이 아니면(cron, 스크립트) 절대
  묻지 않고 빠진 인자를 알리며 종료 코드 2로 끝납니다. `pull`은 `clone`의 옛 이름으로 계속 쓸 수 있습니다.
- **플러그인으로 쓰던 기존 폴더 연결**: `pumice-cli select`에서 "(연결 안 됨)"인 폴더를 고르면 서버 저장소 목록에서
  연결할 저장소를 고르게 하고, 첫 동기화(올릴 파일과 받을 파일 수를 보여 주고 확인)를 한 뒤 그 폴더를 동기화
  대상으로 선택합니다. 스크립트에서는 `select <이름> --vault <저장소> --yes`로 합니다. 같은 서버 저장소를 이미
  받은 다른 폴더가 있으면 연결하지 않습니다. 같은 폴더를 Pumice 플러그인도 맞추고 있다면 한쪽만 쓰는 편이
  안전합니다.
- **같은 저장소는 한 번만 받습니다**: 같은 서버 저장소를 이미 받은 폴더가 옵시디언에 등록되어 있으면 `clone`은
  받지 않고 `sync`를 안내합니다.
- **옵시디언에 자동 등록**: 처음 받으면 옵시디언의 저장소 목록에 새 폴더를 등록합니다(원본은
  `obsidian.json.pumice-bak`으로 백업하고 다른 내용은 그대로 둡니다). 옵시디언이 실행 중이면 파일이 덮어써질 수
  있어 등록하지 않고, 종료한 뒤 `pumice-cli register <폴더>`를 실행하라고 안내합니다. `--no-register`로 끕니다.
- **처음 맞추는 폴더**: 서버 저장소와 연결되지 않은 폴더를 `sync --vault`로 처음 맞출 때는 올릴 파일과 받을 파일
  수를 보여 주고 확인을 받습니다(`--yes`로 생략).
- **로그인**: 비밀번호는 저장하지 않고, 서버가 발급한 기기 토큰만 설정 파일(`os.UserConfigDir` 아래
  `pumice-cli/config.json`, 권한 600)에 저장합니다. 환경 변수 `PUMICE_CLI_CONFIG`로 위치를 바꿀 수 있습니다.
  스크립트에서는 `--password-stdin`으로 비밀번호를 전달합니다.
- **pull**: 같은 폴더에 다시 실행하면 내용이 같은 파일은 건너뛰어서 중단된 내려받기를 이어갈 수 있습니다.
  내용이 다른 파일은 그대로 두고, `--overwrite`를 주면 서버 내용으로 덮어씁니다. 파일마다 sha256을
  검증하고, 임시 파일에 쓴 뒤 이름을 바꾸므로 중간에 끊겨도 깨진 파일이 남지 않습니다.
- **`.obsidian` 폴더**: 기본으로 함께 받습니다. 그래야 처음 연 옵시디언에 설정과 플러그인이 들어 있습니다.
  `--include-hidden=false`로 끌 수 있습니다.
- **윈도우**: `?`나 `:` 같은 문자가 들어 있는 이름(예: `질문?.md`)은 윈도우에서 만들 수 없어서 건너뛰고 이유를
  알립니다. 대소문자만 다른 이름은 윈도우와 맥에서 하나만 받습니다.
- **sync**: 옵시디언 Pumice 플러그인과 같은 규칙으로 맞춥니다. 올림, 받음, 삭제의 방향은 서버가 정하고(양쪽이
  다르면 수정 시각이 새로운 쪽), 서버가 지운 파일은 `.pumice-cli/trash/`로 옮깁니다(서버가 보지 못한
  로컬 수정이 있으면 먼저 `이름.sync-conflict-<시각>.md` 사본으로 보존). 양쪽이 모두 고친 텍스트 파일(`.md`,
  `.json`, `.css`, `.js`, `.base`, `.canvas`)은 서버 기록의 공통 기준 버전으로 줄 단위 3자 병합을 하고, 같은 줄을
  양쪽이 고쳤으면 `<<<<<<< local`, `=======`, `>>>>>>> remote` 표시를 남기며 병합 전 로컬 버전을 사본으로
  보존합니다. 병합할 수 없는 파일은 `--conflict server-wins`(기본)이면 로컬을 사본으로 보존하고 서버 버전을
  받으며, `client-wins`이면 로컬을 유지하고 서버 버전을 사본으로 저장합니다. 점으로 시작하는 폴더는 훑지
  않습니다. 북마크와 플러그인 파일은 옵시디언이 직접 맞추므로 `sync`가 건드리지 않습니다(`clone`이 처음
  한 번 받을 뿐입니다). 플러그인과
  같은 제외 목록(`.obsidian/workspace*`, `.obsidian/cache`, `.obsidian/plugins/pumice`, `.trash`)에
  `--ignore`로 경로를 더할 수 있습니다. 서버에서 지울 파일이 비정상적으로 많으면(20개 이상이고 절반 초과) 중단하며,
  `--dry-run`으로 계획만 볼 수 있습니다. `.pumice-cli/`(상태 파일)는 동기화하지 않습니다. 자세한 규칙과
  플러그인과 다른 점은 `docs/specs/sync.md`에 있습니다.
- **종단간 암호화(E2EE)**: 암호화된 저장소는 **내려받지 않습니다.** 파일을 받기 전에 작은 노트 몇 개를
  메모리로만 읽어 암호문으로 보이면 아무것도 저장하지 않고 종료 코드 5로 끝납니다. 이 도구는 복호화도
  하지 않으므로 그런 저장소는 옵시디언의 Pumice 플러그인으로 동기화해 주십시오.

처음 받은 폴더를 옵시디언에서 연 뒤에는 플러그인의 서버 로그인을 한 번 해야 합니다. 플러그인의 접속 토큰은
옵시디언의 비밀 저장소에 있어서 내려받은 파일에 들어 있지 않습니다.

종료 코드: 0 성공, 1 일부 실패(또는 안전하지 않아 받지 않은 경로 있음), 2 사용법이나 설정 문제,
3 로그인 필요나 인증 실패, 4 연결 실패, 5 암호화된 저장소.

## 개발

```
go test ./...
```

명세는 `docs/specs/pull.md`와 `docs/specs/sync.md`에 있습니다. 릴리즈는 `X.Y.Z` 형식의 태그를 푸시하면 GitHub Actions가 여섯 개
플랫폼용 파일과 `checksums.txt`를 올립니다.
