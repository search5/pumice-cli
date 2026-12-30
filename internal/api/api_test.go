package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoginSendsCredentialsAndReturnsToken(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/login" || r.Method != "POST" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		json.NewEncoder(w).Encode(map[string]any{"device_token": "tok123", "username": "alice", "is_admin": false})
	}))
	defer srv.Close()

	res, err := New(srv.URL).Login(context.Background(), "alice", "pw", "pumice-cli@pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.DeviceToken != "tok123" || res.Username != "alice" {
		t.Errorf("res = %+v", res)
	}
	if got["username"] != "alice" || got["password"] != "pw" || got["device_name"] != "pumice-cli@pc" {
		t.Errorf("sent = %v", got)
	}
}

func TestLoginRejectedIs401Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"Invalid email or password"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL).Login(context.Background(), "a", "b", "d")
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestServerErrorTextIsShown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte(`{"error":"Internal server error"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL).Login(context.Background(), "a", "b", "d")
	if err == nil || !strings.Contains(err.Error(), "Internal server error") {
		t.Fatalf("err = %v", err)
	}
}

func TestVaultsUsesBearerTokenAndCombinesLists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/admin/vaults":
			json.NewEncoder(w).Encode(map[string]any{"vaults": []string{"Obsidian", "wiki"}})
		case "/api/vault/shared-with-me":
			json.NewEncoder(w).Encode(map[string]any{"vaults": []map[string]any{{"ownerUsername": "bob", "vaultId": "team", "accepted": false, "createdAtMs": 1}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	own, shared, err := New(srv.URL).Vaults(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 2 || own[0] != "Obsidian" {
		t.Errorf("own = %v", own)
	}
	if len(shared) != 1 || shared[0].Owner != "bob" || shared[0].VaultID != "team" || shared[0].Accepted {
		t.Errorf("shared = %+v", shared)
	}
	if _, _, err := New(srv.URL).Vaults(context.Background(), "wrong"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("bad token err = %v, want ErrUnauthorized", err)
	}
}

func TestLogoutSendsToken(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/user/logout" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	if err := New(srv.URL).Logout(context.Background(), "tok"); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tok" {
		t.Errorf("auth = %q", auth)
	}
}
