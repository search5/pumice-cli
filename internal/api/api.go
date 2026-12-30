// Package api talks to the Pumice server's HTTP endpoints (login, logout, vault lists).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

var ErrUnauthorized = errors.New("서버가 로그인 정보를 거절했습니다")

type Client struct {
	Base string
	HTTP *http.Client
}

func New(base string) *Client {
	return &Client{Base: base, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

type LoginResult struct {
	DeviceToken string `json:"device_token"`
	Username    string `json:"username"`
	Email       string `json:"email"`
	IsAdmin     bool   `json:"is_admin"`
}

type SharedVault struct {
	Owner    string
	VaultID  string
	Accepted bool
}

func (c *Client) do(ctx context.Context, method, path, token string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("서버에 연결할 수 없습니다: %w", scrub(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("서버 오류(%d): %s", resp.StatusCode, e.Error)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("서버 응답을 해석할 수 없습니다: %w", err)
		}
	}
	return nil
}

// scrub drops the URL from a transport error, which could carry credentials in odd setups.
func scrub(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) && ue.Unwrap() != nil {
		return ue.Unwrap()
	}
	return err
}

func (c *Client) Login(ctx context.Context, username, password, deviceName string) (LoginResult, error) {
	var res LoginResult
	err := c.do(ctx, http.MethodPost, "/user/login", "", map[string]string{"username": username, "password": password, "device_name": deviceName}, &res)
	if err == nil && res.DeviceToken == "" {
		return res, errors.New("서버 응답에 기기 토큰이 없습니다")
	}
	return res, err
}

func (c *Client) Logout(ctx context.Context, token string) error {
	return c.do(ctx, http.MethodPost, "/user/logout", token, map[string]string{}, nil)
}

func (c *Client) Vaults(ctx context.Context, token string) (own []string, shared []SharedVault, err error) {
	var a struct {
		Vaults []string `json:"vaults"`
	}
	if err = c.do(ctx, http.MethodGet, "/api/admin/vaults", token, nil, &a); err != nil {
		return nil, nil, err
	}
	var b struct {
		Vaults []struct {
			Owner    string `json:"ownerUsername"`
			VaultID  string `json:"vaultId"`
			Accepted bool   `json:"accepted"`
		} `json:"vaults"`
	}
	if err = c.do(ctx, http.MethodGet, "/api/vault/shared-with-me", token, nil, &b); err != nil {
		return nil, nil, err
	}
	for _, v := range b.Vaults {
		shared = append(shared, SharedVault{Owner: v.Owner, VaultID: v.VaultID, Accepted: v.Accepted})
	}
	return a.Vaults, shared, nil
}
