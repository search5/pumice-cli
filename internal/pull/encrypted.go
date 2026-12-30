package pull

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/search5/pumice-cli/internal/e2ee"
	"github.com/search5/pumice-cli/internal/wire"
)

// ErrEncrypted: the vault's notes are end-to-end encrypted. This tool never stores ciphertext.
var ErrEncrypted = errors.New("종단간 암호화(E2EE) 저장소로 보여 내려받지 않았습니다. 이 도구는 암호문을 받지 않습니다. 옵시디언의 Pumice 플러그인으로 동기화해 주세요")

const sampleCount = 5

// CheckPlain reads a handful of the smallest notes into memory (nothing is written to disk) and
// returns ErrEncrypted if they look like ciphertext rather than text.
func CheckPlain(c *wire.Conn, vault string, files []wire.File) error {
	var notes []wire.File
	for _, f := range files {
		if !f.Deleted && strings.HasSuffix(strings.ToLower(f.Path), ".md") && f.Size >= e2ee.MinBlobLength {
			notes = append(notes, f)
		}
	}
	if len(notes) == 0 {
		return nil
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].Size < notes[j].Size })
	if len(notes) > sampleCount {
		notes = notes[:sampleCount]
	}
	paths := make([]string, len(notes))
	for i, f := range notes {
		paths[i] = f.Path
	}
	samples, err := readInMemory(c, vault, paths)
	if err != nil {
		return err
	}
	if e2ee.Encrypted(samples) {
		return ErrEncrypted
	}
	return nil
}

func readInMemory(c *wire.Conn, vault string, paths []string) ([][]byte, error) {
	if err := c.SendJSON("download_req", map[string]any{"vaultId": vault, "paths": paths}); err != nil {
		return nil, err
	}
	var out [][]byte
	var cur []byte
	open := false
	for {
		fr, err := c.Next()
		if err != nil {
			return nil, err
		}
		if fr.Binary {
			if open {
				cur = append(cur, fr.Data...)
			}
			continue
		}
		switch fr.Op {
		case "file_chunk_header":
			cur, open = nil, true
		case "file_chunk_eof":
			var e struct{ Path string }
			json.Unmarshal(fr.Payload, &e)
			if open {
				out = append(out, cur)
			}
			cur, open = nil, false
		case "stream_end":
			return out, nil
		}
	}
}
