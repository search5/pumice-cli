package e2ee

import (
	"bytes"
	"testing"
)

var cipherLike = bytes.Repeat([]byte{0xff, 0xfe, 0x80, 0x00, 0xc3}, 20)

func TestLooksEncrypted(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"plain markdown", []byte("# 제목\n\n본문이 충분히 길어서 스물여덟 바이트를 넘습니다. hello world"), false},
		{"high-entropy bytes", cipherLike, true},
		{"too short to be a blob", []byte{0xff, 0xfe, 0x80}, false},
		{"valid utf-8 with nul-free text exactly 28 bytes", bytes.Repeat([]byte("a"), 28), false},
		{"contains NUL", append([]byte("text text text text text text text "), 0x00), true},
		{"empty", nil, false},
	}
	for _, c := range cases {
		if got := LooksEncrypted(c.data); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMajorityDecidesAndNoSamplesMeansUnknown(t *testing.T) {
	plain := []byte("plain text long enough to be a real note, more than 28 bytes")
	if Encrypted([][]byte{cipherLike, cipherLike, plain}) != true {
		t.Error("2 of 3 encrypted-looking should count as encrypted")
	}
	if Encrypted([][]byte{cipherLike, plain, plain}) != false {
		t.Error("1 of 3 should not")
	}
	if Encrypted([][]byte{cipherLike, plain}) != false {
		t.Error("exactly half is not a majority")
	}
	if Encrypted(nil) != false {
		t.Error("no samples: cannot tell, so not encrypted")
	}
}
