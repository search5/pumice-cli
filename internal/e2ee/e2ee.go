// Package e2ee recognizes notes stored as end-to-end-encrypted blobs. The server keeps them as
// opaque bytes (12-byte IV, 16-byte tag, ciphertext) with no marker, so the only tell is that a
// note which should be UTF-8 text is not.
package e2ee

import "unicode/utf8"

// MinBlobLength is the smallest possible blob: IV (12) + tag (16).
const MinBlobLength = 28

// LooksEncrypted reports whether data, which should be a text note, is instead random-looking
// bytes: long enough to be a blob and either not valid UTF-8 or containing a NUL byte. Random
// bytes of this length are valid UTF-8 with negligible probability.
func LooksEncrypted(data []byte) bool {
	if len(data) < MinBlobLength {
		return false
	}
	if !utf8.Valid(data) {
		return true
	}
	for _, b := range data {
		if b == 0 {
			return true
		}
	}
	return false
}

// Encrypted decides from sampled note contents: more than half must look encrypted. With no
// sample there is nothing to tell, so the vault is treated as plain.
func Encrypted(samples [][]byte) bool {
	n := 0
	for _, s := range samples {
		if LooksEncrypted(s) {
			n++
		}
	}
	return len(samples) > 0 && n*2 > len(samples)
}
