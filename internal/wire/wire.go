// Package wire speaks the Pumice sync WebSocket protocol: one request at a time, JSON control
// frames and raw binary frames for file content.
package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gorilla/websocket"
)

// ErrAuth: the server refused the token. ErrConnect: no connection could be made.
var (
	ErrAuth    = errors.New("서버가 로그인 정보를 거절했습니다")
	ErrConnect = errors.New("서버에 연결할 수 없습니다")
)

// idleTimeout is how long the server may stay silent mid-request. It restarts on every frame, so
// a big download is fine as long as bytes keep arriving (the plugin uses the same 60 s).
const idleTimeout = 60 * time.Second

type Frame struct {
	Op      string
	Payload json.RawMessage
	Data    []byte // set for binary frames
	Binary  bool
}

// serverError is an `error` op from the server.
type ServerError struct{ Code, Message string }

func (e *ServerError) Error() string { return fmt.Sprintf("서버 오류 %s: %s", e.Code, e.Message) }

type Conn struct{ c *websocket.Conn }

func Dial(ctx context.Context, url string) (*Conn, error) {
	d := websocket.Dialer{HandshakeTimeout: 20 * time.Second}
	c, _, err := d.DialContext(ctx, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConnect, err)
	}
	return &Conn{c: c}, nil
}

func (c *Conn) Close() { c.c.Close() }

func (c *Conn) SendJSON(op string, payload any) error {
	c.c.SetWriteDeadline(time.Now().Add(idleTimeout))
	return c.c.WriteJSON(map[string]any{"op": op, "payload": payload})
}

// next reads the next frame the caller cares about. Pushes, ready and pong frames are not
// answers to anything this tool asked, so they are skipped.
func (c *Conn) Next() (Frame, error) {
	for {
		c.c.SetReadDeadline(time.Now().Add(idleTimeout))
		mt, data, err := c.c.ReadMessage()
		if err != nil {
			return Frame{}, fmt.Errorf("%w: %v", ErrConnect, err)
		}
		if mt == websocket.BinaryMessage {
			return Frame{Data: data, Binary: true}, nil
		}
		var env struct {
			Op      string          `json:"op"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			return Frame{}, fmt.Errorf("서버가 해석할 수 없는 메시지를 보냈습니다: %w", err)
		}
		switch env.Op {
		case "push", "ready", "pong":
			continue
		case "error":
			var p struct{ Code, Message string }
			json.Unmarshal(env.Payload, &p)
			if p.Code == "UNAUTHENTICATED" {
				return Frame{}, fmt.Errorf("%w (%s)", ErrAuth, p.Message)
			}
			return Frame{}, &ServerError{Code: p.Code, Message: p.Message}
		}
		return Frame{Op: env.Op, Payload: env.Payload}, nil
	}
}

// request sends one op and returns the single answer frame.
func (c *Conn) Request(op string, payload any) (Frame, error) {
	if err := c.SendJSON(op, payload); err != nil {
		return Frame{}, fmt.Errorf("%w: %v", ErrConnect, err)
	}
	return c.Next()
}

// File is one entry of the server's file list.
type File struct {
	Path    string `json:"path"`
	Size    int64  `json:"sizeBytes"`
	Hash    string `json:"contentHash"`
	Deleted bool   `json:"isDeleted"`
	Mtime   int64  `json:"modifiedAtMs"`
}

type InitOptions struct {
	Token, Vault, Owner, DeviceName, UserName string
}

const clientVersion = "pumice-cli"

func (c *Conn) Init(o InitOptions) error {
	_, err := c.Request("init", map[string]any{
		"token": o.Token, "vaultId": o.Vault, "vaultOwner": o.Owner,
		"deviceName": o.DeviceName, "userName": o.UserName,
		"clientVersion": clientVersion, "lastKnownChangeId": 0,
	})
	return err
}

// Snapshot returns every file the server holds for the vault, deleted entries included: a delta
// that names no local files lists the whole vault as "needDownload".
func (c *Conn) Snapshot(vault string) ([]File, error) {
	f, err := c.Request("delta_req", map[string]any{"vaultId": vault, "localFiles": []any{}})
	if err != nil {
		return nil, err
	}
	var d struct {
		NeedDownload []File `json:"needDownload"`
	}
	if err := json.Unmarshal(f.Payload, &d); err != nil {
		return nil, fmt.Errorf("서버의 파일 목록을 해석할 수 없습니다: %w", err)
	}
	return d.NeedDownload, nil
}

// LocalMeta is one entry of the device's file list in a delta request. A deleted file (a
// tombstone) names the versions the device had: BaseHash (its merge base, or a server version it
// saw but did not adopt) and LocalHash (the deleted version itself).
type LocalMeta struct {
	Path      string
	Mtime     int64
	Size      int64
	Hash      string
	Deleted   bool
	BaseHash  string
	LocalHash string
}

// DeltaResult is the server's answer to a delta request.
type DeltaResult struct {
	NeedUpload     []string
	NeedDownload   []File
	Conflicts      []string // tombstones the server refused because it holds a newer version
	Rejected       []string // paths the server can't store
	LatestChangeID *int64
	LatestStamp    *int64
}

// Delta sends the device's whole file list (and the cursor of the last sync) and returns what the
// server wants uploaded and downloaded. The server also applies the tombstones in the list.
func (c *Conn) Delta(vault string, local []LocalMeta, syncedID int64, syncedStamp *int64) (DeltaResult, error) {
	files := make([]map[string]any, 0, len(local))
	for _, m := range local {
		e := map[string]any{"path": m.Path, "modifiedAtMs": m.Mtime, "sizeBytes": m.Size, "contentHash": m.Hash, "isDeleted": m.Deleted}
		if m.BaseHash != "" {
			e["baseHash"] = m.BaseHash
		}
		if m.LocalHash != "" {
			e["localHash"] = m.LocalHash
		}
		files = append(files, e)
	}
	payload := map[string]any{"vaultId": vault, "localFiles": files}
	if syncedID != 0 {
		payload["syncedChangeId"] = syncedID
		if syncedStamp != nil {
			payload["syncedChangeStamp"] = *syncedStamp
		}
	}
	f, err := c.Request("delta_req", payload)
	if err != nil {
		return DeltaResult{}, err
	}
	var d struct {
		NeedUpload     []string `json:"needUpload"`
		NeedDownload   []File   `json:"needDownload"`
		Conflicts      []string `json:"conflicts"`
		RejectedPaths  []string `json:"rejectedPaths"`
		LatestChangeID *int64   `json:"latestChangeId"`
		LatestStamp    *int64   `json:"latestChangeStamp"`
	}
	if err := json.Unmarshal(f.Payload, &d); err != nil {
		return DeltaResult{}, fmt.Errorf("서버의 응답을 해석할 수 없습니다: %w", err)
	}
	return DeltaResult{d.NeedUpload, d.NeedDownload, d.Conflicts, d.RejectedPaths, d.LatestChangeID, d.LatestStamp}, nil
}

// HistoryVersion is one saved version of a file on the server.
type HistoryVersion struct {
	ID      int64  `json:"historyId"`
	Hash    string `json:"contentHash"`
	Deleted bool   `json:"deleted"`
	Mtime   int64  `json:"modifiedAtMs"`
}

func (c *Conn) History(vault, path string) ([]HistoryVersion, error) {
	f, err := c.Request("history_req", map[string]any{"vaultId": vault, "path": path})
	if err != nil {
		return nil, err
	}
	var d struct {
		Versions []HistoryVersion `json:"versions"`
	}
	if err := json.Unmarshal(f.Payload, &d); err != nil {
		return nil, fmt.Errorf("서버의 기록을 해석할 수 없습니다: %w", err)
	}
	return d.Versions, nil
}

// HistoryDownload fetches the content of one saved version.
func (c *Conn) HistoryDownload(vault string, id int64, path string) ([]byte, error) {
	if err := c.SendJSON("history_dl_req", map[string]any{"vaultId": vault, "historyId": id, "path": path}); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConnect, err)
	}
	var data []byte
	for {
		fr, err := c.Next()
		if err != nil {
			return nil, err
		}
		if fr.Binary {
			data = append(data, fr.Data...)
		} else if fr.Op == "stream_end" {
			return data, nil
		}
	}
}

type PushFile struct {
	Path     string
	Hash     string
	Size     int64
	Mtime    int64
	BaseHash string // only for the server-merged config files; "" leaves it out
	Data     []byte
}

// Push uploads one file. A nil error means the server accepted it.
func (c *Conn) Push(vault string, f PushFile) error {
	p := map[string]any{"vaultId": vault, "path": f.Path, "contentHash": f.Hash, "sizeBytes": f.Size, "modifiedAtMs": f.Mtime}
	if f.BaseHash != "" {
		p["baseHash"] = f.BaseHash
	}
	if err := c.SendJSON("push_req", p); err != nil {
		return fmt.Errorf("%w: %v", ErrConnect, err)
	}
	var ackErr error
	acked := false
	for {
		fr, err := c.Next()
		if err != nil {
			return err
		}
		switch fr.Op {
		case "push_res":
			var r struct {
				NeedData bool `json:"needData"`
			}
			json.Unmarshal(fr.Payload, &r)
			if r.NeedData {
				c.c.SetWriteDeadline(time.Now().Add(idleTimeout))
				if err := c.c.WriteMessage(websocket.BinaryMessage, f.Data); err != nil {
					return fmt.Errorf("%w: %v", ErrConnect, err)
				}
			}
		case "push_ack":
			var a struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			json.Unmarshal(fr.Payload, &a)
			acked = true
			if !a.OK {
				ackErr = fmt.Errorf("서버가 올리기를 거절했습니다: %s", a.Error)
			}
		case "stream_end":
			if !acked {
				return errors.New("서버가 올리기 확인을 보내지 않았습니다")
			}
			return ackErr
		}
	}
}
