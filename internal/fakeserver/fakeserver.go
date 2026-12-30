// Package fakeserver is an in-memory stand-in for the Pumice sync WebSocket server, for tests. It
// follows the real server's wire behaviour: a delta with no local files lists the live files as
// "needDownload", a tombstone deletes only a version the device had, pushes store the file.
package fakeserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

type File struct {
	Path    string
	Data    []byte
	MtimeMs int64
	Deleted bool
	// WireHash overrides the eof contentHash (to simulate corruption); "" means the real hash.
	WireHash string
	// FailTimes: how many download attempts of this file send a wrong hash before succeeding.
	FailTimes int
	// Chunks > 1 splits the data into several binary frames.
	Chunks int
}

func Sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type version struct {
	ID      int64
	Hash    string
	Data    []byte
	Deleted bool
	Mtime   int64
}

type Push struct {
	Path, Hash, BaseHash string
	Data                 []byte
}

type Server struct {
	t      *testing.T
	srv    *httptest.Server
	Token  string
	mu     sync.Mutex
	files  []*File
	Inits  []map[string]any
	Deltas []map[string]any
	// Downloads holds the path list of every download_req, in order.
	Downloads [][]string
	Pushes    []Push
	// VaultNames and SharedVaults answer the HTTP vault lists (default: one vault named V).
	VaultNames   []string
	SharedVaults []map[string]any
	// RejectPath is reported in every delta's rejectedPaths (a path the server can't store); it is
	// also dropped from needUpload, as the real server does.
	RejectPath string
	// FailPush rejects pushes of these paths.
	FailPush map[string]bool
	// ErrorOn makes the first request of this op reply with an error frame.
	ErrorOn   string
	ErrorCode string
	attempts  map[string]int
	// The change journal and per-path history the real server keeps.
	changeID   int64
	pathChange map[string]int64
	history    map[string][]version
	nextHist   int64
	// OnDelta runs after a delta_req was recorded and before it is answered, with the 1-based
	// number of the delta (it may change the server's files, like another device would).
	OnDelta func(n int)
}

func New(t *testing.T, files []File) *Server {
	s := &Server{t: t, Token: "secret-token", attempts: map[string]int{}, FailPush: map[string]bool{},
		pathChange: map[string]int64{}, history: map[string][]version{}}
	for i := range files {
		f := files[i]
		s.files = append(s.files, &f)
		s.record(&f)
	}
	up := websocket.Upgrader{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/admin/vaults":
			names := s.VaultNames
			if names == nil {
				names = []string{"V"}
			}
			json.NewEncoder(w).Encode(map[string]any{"vaults": names})
			return
		case "/api/vault/shared-with-me":
			shared := s.SharedVaults
			if shared == nil {
				shared = []map[string]any{}
			}
			json.NewEncoder(w).Encode(map[string]any{"vaults": shared})
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		s.serve(c)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// BreakDownload makes every download of path fail verification, until FixDownload.
func (s *Server) BreakDownload(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.find(path); f != nil {
		f.WireHash = strings.Repeat("e", 64)
	}
}

func (s *Server) FixDownload(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.find(path); f != nil {
		f.WireHash = ""
	}
}

// HTTPURL is the server address as a user would type it (the WebSocket is served at /ws).
func (s *Server) HTTPURL() string { return s.srv.URL }

func (s *Server) WSURL() string { return "ws" + strings.TrimPrefix(s.srv.URL, "http") + "/ws" }

// record notes a change of f in the journal and the path's history. Callers hold s.mu.
func (s *Server) record(f *File) {
	s.changeID++
	s.pathChange[f.Path] = s.changeID
	s.nextHist++
	s.history[f.Path] = append(s.history[f.Path], version{ID: s.nextHist, Hash: Sum(f.Data), Data: f.Data, Deleted: f.Deleted, Mtime: f.MtimeMs})
}

// Put creates or replaces a live file, as another device's upload would.
func (s *Server) Put(path string, data []byte, mtime int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.find(path)
	if f == nil {
		f = &File{Path: path}
		s.files = append(s.files, f)
	}
	f.Data, f.MtimeMs, f.Deleted = data, mtime, false
	s.record(f)
}

// Remove marks a file deleted, as another device's delete would. The deletion is stamped at the
// file's time plus one, so it counts as newer than the version it removes.
func (s *Server) Remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.find(path); f != nil {
		f.Deleted = true
		f.MtimeMs++
		s.record(f)
	}
}

// RemoveAt is Remove with an explicit deletion time.
func (s *Server) RemoveAt(path string, mtime int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.find(path); f != nil {
		f.Deleted = true
		f.MtimeMs = mtime
		s.record(f)
	}
}

// Cursor is the latest change id and its stamp, as a delta response reports them.
func (s *Server) Cursor() (int64, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeID, stampOf(s.changeID)
}

func stampOf(id int64) int64 { return id*1000 + 1 }

// Get returns the live content of a file.
func (s *Server) Get(path string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.find(path); f != nil && !f.Deleted {
		return f.Data, true
	}
	return nil, false
}

// Live lists the paths of the live files.
func (s *Server) Live() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, f := range s.files {
		if !f.Deleted {
			out = append(out, f.Path)
		}
	}
	return out
}

func (s *Server) find(path string) *File {
	for _, f := range s.files {
		if f.Path == path {
			return f
		}
	}
	return nil
}

func (s *Server) send(c *websocket.Conn, op string, payload any) {
	c.WriteJSON(map[string]any{"op": op, "payload": payload})
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }

func (s *Server) serve(c *websocket.Conn) {
	for {
		mt, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		if mt == websocket.BinaryMessage {
			continue // a push's content is read inside the push_req case
		}
		var env struct {
			Op      string          `json:"op"`
			Payload json.RawMessage `json:"payload"`
		}
		json.Unmarshal(data, &env)
		var p map[string]any
		json.Unmarshal(env.Payload, &p)
		s.mu.Lock()
		if s.ErrorOn == env.Op {
			s.ErrorOn = ""
			s.mu.Unlock()
			s.send(c, "error", map[string]any{"code": s.ErrorCode, "message": "denied for " + env.Op})
			continue
		}
		s.mu.Unlock()
		switch env.Op {
		case "init":
			s.mu.Lock()
			s.Inits = append(s.Inits, p)
			s.mu.Unlock()
			if p["token"] != s.Token {
				s.send(c, "error", map[string]any{"code": "UNAUTHENTICATED", "message": "bad token"})
				continue
			}
			s.send(c, "init_ok", map[string]any{"serverVersion": "0.3.1", "timestampMs": 1, "maxFileSizeBytes": 1 << 30})
			s.send(c, "ready", map[string]any{"latestChangeId": 7})
		case "delta_req":
			s.delta(c, p)
		case "push_req":
			s.push(c, p)
		case "history_req":
			s.historyReq(c, p)
		case "history_dl_req":
			s.historyDownload(c, p)
		case "download_req":
			s.download(c, p)
		case "ping":
			s.send(c, "pong", map[string]any{})
		}
	}
}

func meta(f *File) map[string]any {
	return map[string]any{"path": f.Path, "modifiedAtMs": f.MtimeMs, "sizeBytes": len(f.Data), "contentHash": Sum(f.Data), "isDeleted": f.Deleted}
}

func num(m map[string]any, k string) int64 { v, _ := m[k].(float64); return int64(v) }

// delta follows the real server's Delta (service.py): the cursor is trusted only if its stamp
// matches; a tombstone deletes only a version the device had; the direction of a differing file is
// decided by modification time; a file re-created after a deletion is uploaded, not deleted.
func (s *Server) delta(c *websocket.Conn, p map[string]any) {
	s.mu.Lock()
	s.Deltas = append(s.Deltas, p)
	n, hook := len(s.Deltas), s.OnDelta
	s.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	synced := num(p, "syncedChangeId")
	if synced > 0 {
		stamp, has := p["syncedChangeStamp"].(float64)
		if synced > s.changeID || !has || int64(stamp) != stampOf(synced) {
			synced = 0
		}
	}
	clients := map[string]map[string]any{}
	local, _ := p["localFiles"].([]any)
	for _, x := range local {
		m := x.(map[string]any)
		clients[str(m, "path")] = m
	}
	paths := map[string]bool{}
	for k := range clients {
		paths[k] = true
	}
	for _, f := range s.files {
		paths[f.Path] = true
	}
	ordered := make([]string, 0, len(paths))
	for k := range paths {
		ordered = append(ordered, k)
	}
	sortStrings(ordered)

	need := []map[string]any{}
	upload := []string{}
	conflicts := []string{}
	var denied []string
	for _, path := range ordered {
		cm, sf := clients[path], s.find(path)
		switch {
		case cm != nil && sf == nil:
			if cm["isDeleted"] != true {
				upload = append(upload, path)
			}
		case cm == nil && sf != nil:
			if !sf.Deleted {
				need = append(need, meta(sf))
			}
		default:
			cDel, sDel := cm["isDeleted"] == true, sf.Deleted
			cTime, sTime := num(cm, "modifiedAtMs"), sf.MtimeMs
			sHash := Sum(sf.Data)
			switch {
			case cDel && sDel:
				// both sides agree it is gone
			case cDel && !sDel:
				base, lh := str(cm, "baseHash"), str(cm, "localHash")
				conditional := base != "" || lh != ""
				allowed := !conditional
				if conditional {
					allowed = sHash == base || sHash == lh
					if !allowed && synced > 0 {
						allowed = s.pathChange[path] <= synced
					}
				}
				if !allowed {
					denied = append(denied, path)
					continue
				}
				sf.Deleted = true
				sf.MtimeMs = cTime
				s.record(sf)
			case sDel && !cDel:
				saw := synced > 0 && s.pathChange[path] <= synced
				if saw || cTime >= sTime {
					upload = append(upload, path)
				} else {
					need = append(need, meta(sf))
				}
			default:
				if str(cm, "contentHash") != sHash {
					if cTime > sTime || cTime == sTime {
						upload = append(upload, path)
					} else {
						need = append(need, meta(sf))
					}
				}
			}
		}
	}
	for _, path := range denied {
		sf := s.find(path)
		need = append(need, meta(sf))
		cm := clients[path]
		sent := map[string]bool{str(cm, "baseHash"): true, str(cm, "localHash"): true}
		delete(sent, "")
		if !sf.Deleted {
			for _, v := range s.history[path] {
				if sent[v.Hash] {
					conflicts = append(conflicts, path)
					break
				}
			}
		}
	}
	rejected := []string{}
	if s.RejectPath != "" {
		kept := upload[:0]
		for _, u := range upload {
			if u == s.RejectPath {
				rejected = append(rejected, u)
			} else {
				kept = append(kept, u)
			}
		}
		upload = kept
	}
	resp := map[string]any{"needUpload": upload, "needDownload": need, "conflicts": conflicts, "rejectedPaths": rejected}
	if s.changeID > 0 {
		resp["latestChangeId"] = s.changeID
		resp["latestChangeStamp"] = stampOf(s.changeID)
	}
	s.send(c, "delta_res", resp)
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

func (s *Server) historyReq(c *websocket.Conn, p map[string]any) {
	path := str(p, "path")
	s.mu.Lock()
	var out []map[string]any
	for i := len(s.history[path]) - 1; i >= 0; i-- {
		v := s.history[path][i]
		out = append(out, map[string]any{"historyId": v.ID, "modifiedAtMs": v.Mtime, "sizeBytes": len(v.Data), "contentHash": v.Hash, "deleted": v.Deleted})
	}
	s.mu.Unlock()
	if out == nil {
		out = []map[string]any{}
	}
	s.send(c, "history_res", map[string]any{"versions": out})
}

func (s *Server) historyDownload(c *websocket.Conn, p map[string]any) {
	id := num(p, "historyId")
	s.mu.Lock()
	var found *version
	var path string
	for k, vs := range s.history {
		for i := range vs {
			if vs[i].ID == id {
				v := vs[i]
				found, path = &v, k
			}
		}
	}
	s.mu.Unlock()
	if found == nil {
		s.send(c, "error", map[string]any{"code": "NOT_FOUND", "message": "no such history version"})
		return
	}
	s.send(c, "file_chunk_header", map[string]any{"path": path, "modifiedAtMs": found.Mtime})
	c.WriteMessage(websocket.BinaryMessage, found.Data)
	s.send(c, "file_chunk_eof", map[string]any{"path": path, "contentHash": found.Hash})
	s.send(c, "stream_end", map[string]any{})
}

func (s *Server) push(c *websocket.Conn, p map[string]any) {
	path, hash := str(p, "path"), str(p, "contentHash")
	mtime, _ := p["modifiedAtMs"].(float64)
	s.mu.Lock()
	reject := s.FailPush[path]
	s.mu.Unlock()
	if reject {
		s.send(c, "push_ack", map[string]any{"ok": false, "needData": false, "error": "rejected by test"})
		s.send(c, "stream_end", map[string]any{})
		return
	}
	s.send(c, "push_res", map[string]any{"needData": true})
	mt, data, err := c.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage {
		return
	}
	ok, errText := true, ""
	if Sum(data) != hash {
		ok, errText = false, "hash mismatch"
	} else {
		s.mu.Lock()
		s.Pushes = append(s.Pushes, Push{Path: path, Hash: hash, BaseHash: str(p, "baseHash"), Data: data})
		f := s.find(path)
		if f == nil {
			f = &File{Path: path}
			s.files = append(s.files, f)
		}
		f.Data, f.MtimeMs, f.Deleted = data, int64(mtime), false
		s.record(f)
		s.mu.Unlock()
	}
	s.send(c, "push_ack", map[string]any{"ok": ok, "needData": true, "error": errText})
	s.send(c, "stream_end", map[string]any{})
}

func (s *Server) download(c *websocket.Conn, p map[string]any) {
	raw, _ := p["paths"].([]any)
	var paths []string
	for _, x := range raw {
		paths = append(paths, x.(string))
	}
	s.mu.Lock()
	s.Downloads = append(s.Downloads, paths)
	s.mu.Unlock()
	for _, path := range paths {
		s.mu.Lock()
		ff := s.find(path)
		var f File
		if ff != nil {
			f = *ff
		}
		s.mu.Unlock()
		if ff == nil {
			continue
		}
		s.send(c, "file_chunk_header", map[string]any{"path": f.Path, "modifiedAtMs": f.MtimeMs})
		n := f.Chunks
		if n < 1 {
			n = 1
		}
		size := max((len(f.Data)+n-1)/n, 1)
		for i := 0; i < len(f.Data); i += size {
			c.WriteMessage(websocket.BinaryMessage, f.Data[i:min(i+size, len(f.Data))])
		}
		hash := Sum(f.Data)
		s.mu.Lock()
		s.attempts[f.Path]++
		bad := s.attempts[f.Path] <= f.FailTimes
		s.mu.Unlock()
		if f.WireHash != "" {
			hash = f.WireHash
		} else if bad {
			hash = strings.Repeat("0", 64)
		}
		s.send(c, "file_chunk_eof", map[string]any{"path": f.Path, "contentHash": hash})
	}
	s.send(c, "stream_end", map[string]any{})
}
