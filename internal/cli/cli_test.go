package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/search5/pumice-cli/internal/config"
	"github.com/search5/pumice-cli/internal/fakeserver"
)

type env struct {
	cfg    string
	out    *bytes.Buffer
	errOut *bytes.Buffer
}

func run(t *testing.T, stdin string, cfg string, args ...string) (int, env) {
	t.Helper()
	e := env{cfg: cfg, out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}
	code := Run(args, IO{Stdin: strings.NewReader(stdin), Stdout: e.out, Stderr: e.errOut}, Env{ConfigPath: cfg, Hostname: "pc", GOOS: "linux"})
	return code, e
}

func fakeHTTP(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/login":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if b["username"] != "alice" || b["password"] != "right" {
				w.WriteHeader(401)
				w.Write([]byte(`{"error":"Invalid email or password"}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"device_token": "tok-abc", "username": "alice"})
		case "/user/logout":
			w.Write([]byte(`{"ok":true}`))
		case "/api/admin/vaults":
			if r.Header.Get("Authorization") != "Bearer tok-abc" {
				w.WriteHeader(401)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"vaults": []string{"Obsidian", "wiki"}})
		case "/api/vault/shared-with-me":
			json.NewEncoder(w).Encode(map[string]any{"vaults": []map[string]any{
				{"ownerUsername": "bob", "vaultId": "team", "accepted": true},
				{"ownerUsername": "carol", "vaultId": "ideas", "accepted": false},
			}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLoginStoresTokenNotPassword(t *testing.T) {
	srv := fakeHTTP(t)
	cfgPath := filepath.Join(t.TempDir(), "c.json")
	code, e := run(t, "right\n", cfgPath, "login", srv.URL, "--username", "alice", "--password-stdin")
	if code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, e.errOut)
	}
	c, err := config.Load(cfgPath)
	if err != nil || c.DeviceToken != "tok-abc" || c.Username != "alice" || c.Server != srv.URL || c.DeviceName != "pumice-cli@pc" {
		t.Fatalf("config = %+v, %v", c, err)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "right") {
		t.Error("password stored on disk")
	}
	if strings.Contains(e.out.String()+e.errOut.String(), "tok-abc") {
		t.Error("token printed")
	}
}

func TestWrongPasswordKeepsConfigAndExits3(t *testing.T) {
	srv := fakeHTTP(t)
	cfgPath := filepath.Join(t.TempDir(), "c.json")
	config.Save(cfgPath, config.Config{Server: "https://old", DeviceToken: "old-token"})
	code, e := run(t, "nope\n", cfgPath, "login", srv.URL, "--username", "alice", "--password-stdin")
	if code != 3 {
		t.Fatalf("code = %d", code)
	}
	c, _ := config.Load(cfgPath)
	if c.DeviceToken != "old-token" {
		t.Error("config changed on a failed login")
	}
	if !strings.Contains(e.errOut.String(), "비밀번호") {
		t.Errorf("stderr = %s", e.errOut)
	}
}

func TestVaultsListsOwnAndShared(t *testing.T) {
	srv := fakeHTTP(t)
	cfgPath := filepath.Join(t.TempDir(), "c.json")
	config.Save(cfgPath, config.Config{Server: srv.URL, DeviceToken: "tok-abc"})
	code, e := run(t, "", cfgPath, "vaults")
	if code != 0 {
		t.Fatalf("code = %d, %s", code, e.errOut)
	}
	lines := strings.Split(strings.TrimSpace(e.out.String()), "\n")
	want := []string{"Obsidian", "wiki", "team (소유자: bob)", "ideas (소유자: carol) (초대 대기)"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Errorf("lines = %q", lines)
	}

	code, e = run(t, "", cfgPath, "vaults", "--json")
	var parsed struct {
		Own    []string `json:"own"`
		Shared []struct {
			Owner    string `json:"owner"`
			VaultID  string `json:"vaultId"`
			Accepted bool   `json:"accepted"`
		} `json:"shared"`
	}
	if err := json.Unmarshal(e.out.Bytes(), &parsed); err != nil || len(parsed.Own) != 2 || len(parsed.Shared) != 2 || parsed.Shared[1].Accepted {
		t.Errorf("json = %s, %v", e.out, err)
	}
}

func TestNotLoggedInExits3WithHint(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "none.json")
	for _, args := range [][]string{{"vaults"}, {"pull", "Obsidian"}} {
		code, e := run(t, "", cfgPath, args...)
		if code != 3 || !strings.Contains(e.errOut.String(), "pumice-cli login") {
			t.Errorf("%v: code = %d, stderr = %s", args, code, e.errOut)
		}
	}
}

func TestLogoutDeletesConfigEvenIfServerIsGone(t *testing.T) {
	srv := fakeHTTP(t)
	cfgPath := filepath.Join(t.TempDir(), "c.json")
	config.Save(cfgPath, config.Config{Server: srv.URL, DeviceToken: "tok-abc"})
	srv.Close()
	code, e := run(t, "", cfgPath, "logout")
	if code != 0 {
		t.Fatalf("code = %d", code)
	}
	if _, err := os.Stat(cfgPath); err == nil {
		t.Error("config not deleted")
	}
	if !strings.Contains(e.errOut.String(), "서버") {
		t.Errorf("should warn that the server-side token may remain: %s", e.errOut)
	}
}

func TestLogoutWhenNotLoggedInIsFine(t *testing.T) {
	code, _ := run(t, "", filepath.Join(t.TempDir(), "none.json"), "logout")
	if code != 0 {
		t.Errorf("code = %d", code)
	}
}

func TestUsageErrorsExit2(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "c.json")
	config.Save(cfgPath, config.Config{Server: "https://h", DeviceToken: "t"})
	for _, args := range [][]string{{}, {"nope"}, {"pull"}, {"login"}, {"pull", "a", "b", "c"}} {
		code, _ := run(t, "", cfgPath, args...)
		if code != 2 {
			t.Errorf("%v: code = %d, want 2", args, code)
		}
	}
}

func TestVersionPrintsVersion(t *testing.T) {
	code, e := run(t, "", filepath.Join(t.TempDir(), "x.json"), "version")
	if code != 0 || !strings.Contains(e.out.String(), "pumice-cli") {
		t.Errorf("code = %d, out = %s", code, e.out)
	}
}

func loggedIn(t *testing.T, srv *fakeserver.Server) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "c.json")
	config.Save(cfgPath, config.Config{Server: srv.HTTPURL(), Username: "alice", DeviceToken: srv.Token, DeviceName: "pumice-cli@pc"})
	return cfgPath
}

func TestPullThenSyncThroughTheCommandLine(t *testing.T) {
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("# a plain note that is longer than twenty-eight bytes")}})
	cfg := loggedIn(t, srv)
	dir := filepath.Join(t.TempDir(), "vault")
	if code, e := run(t, "", cfg, "pull", "V", dir); code != 0 {
		t.Fatalf("pull code = %d, %s", code, e.errOut)
	}
	os.WriteFile(filepath.Join(dir, "new.md"), []byte("from the cli"), 0o644)
	code, e := run(t, "", cfg, "sync", dir)
	if code != 0 {
		t.Fatalf("sync code = %d, %s", code, e.errOut)
	}
	if !strings.Contains(e.out.String(), "올림 1, 받음 0") {
		t.Errorf("stdout = %q", e.out)
	}
	if b, ok := srv.Get("new.md"); !ok || string(b) != "from the cli" {
		t.Error("the new file did not reach the server")
	}
}

func TestSyncDryRunPrintsThePlan(t *testing.T) {
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("# a plain note that is longer than twenty-eight bytes")}})
	cfg := loggedIn(t, srv)
	dir := filepath.Join(t.TempDir(), "vault")
	run(t, "", cfg, "pull", "V", dir)
	os.WriteFile(filepath.Join(dir, "new.md"), []byte("x"), 0o644)
	code, e := run(t, "", cfg, "sync", dir, "--dry-run")
	if code != 0 || !strings.Contains(e.out.String(), "올리기: new.md") || len(srv.Pushes) != 0 {
		t.Fatalf("code = %d, stdout = %q, pushes = %d", code, e.out, len(srv.Pushes))
	}
}

func TestSyncNeedsAVaultForAFolderWithoutState(t *testing.T) {
	srv := fakeserver.New(t, nil)
	code, e := run(t, "", loggedIn(t, srv), "sync", t.TempDir())
	if code != 2 || !strings.Contains(e.errOut.String(), "--vault") {
		t.Errorf("code = %d, stderr = %s", code, e.errOut)
	}
}

func TestEncryptedVaultExitsWith5ForPullAndSync(t *testing.T) {
	enc := bytes.Repeat([]byte{0xff, 0xfe, 0x80, 0xc3, 0x01}, 20)
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: append([]byte{1}, enc...)}, {Path: "b.md", Data: append([]byte{2}, enc...)}})
	cfg := loggedIn(t, srv)
	dir := filepath.Join(t.TempDir(), "v")
	if code, e := run(t, "", cfg, "pull", "V", dir); code != 5 || !strings.Contains(e.errOut.String(), "암호화") {
		t.Errorf("pull: code = %d, stderr = %s", code, e.errOut)
	}
	if code, _ := run(t, "", cfg, "sync", t.TempDir(), "--vault", "V"); code != 5 {
		t.Errorf("sync: code = %d", code)
	}
}

func TestSyncLockedFolderExits1(t *testing.T) {
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("# a plain note that is longer than twenty-eight bytes")}})
	cfg := loggedIn(t, srv)
	dir := filepath.Join(t.TempDir(), "vault")
	run(t, "", cfg, "pull", "V", dir)
	os.WriteFile(filepath.Join(dir, ".pumice-cli", "lock"), []byte("1"), 0o644)
	if code, _ := run(t, "", cfg, "sync", dir); code != 1 {
		t.Errorf("code = %d", code)
	}
}

func TestSyncOptionsAreValidatedAndApplied(t *testing.T) {
	srv := fakeserver.New(t, []fakeserver.File{{Path: "a.md", Data: []byte("# a plain note that is longer than twenty-eight bytes")}})
	cfg := loggedIn(t, srv)
	dir := filepath.Join(t.TempDir(), "vault")
	run(t, "", cfg, "pull", "V", dir)
	if code, e := run(t, "", cfg, "sync", dir, "--conflict", "both"); code != 2 || !strings.Contains(e.errOut.String(), "--conflict") {
		t.Errorf("bad --conflict: code = %d, stderr = %s", code, e.errOut)
	}
	os.MkdirAll(filepath.Join(dir, "private"), 0o755)
	os.WriteFile(filepath.Join(dir, "private", "x.md"), []byte("secret"), 0o644)
	os.WriteFile(filepath.Join(dir, "ok.md"), []byte("fine"), 0o644)
	if code, e := run(t, "", cfg, "sync", dir, "--ignore", "private", "--conflict=client-wins"); code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, e.errOut)
	}
	if _, ok := srv.Get("private/x.md"); ok {
		t.Error("an ignored folder was uploaded")
	}
	if _, ok := srv.Get("ok.md"); !ok {
		t.Error("ok.md was not uploaded")
	}
}
