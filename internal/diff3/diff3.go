// Package diff3 merges two edited versions of a text against their common base, line by line
// (the diff3 method git uses): edits to different lines are combined, edits to the same lines
// become a conflict region marked git-style. Mirrors what the Pumice plugin does with node-diff3.
package diff3

import "strings"

// maxCells bounds the diff table: beyond it the merge is not attempted (the caller falls back).
const maxCells = 25_000_000

type hunk struct{ bs, be, xs, xe int } // base[bs:be] became x[xs:xe]

// diff returns the hunks that turn base into x.
func diff(base, x []string) ([]hunk, bool) {
	pre := 0
	for pre < len(base) && pre < len(x) && base[pre] == x[pre] {
		pre++
	}
	suf := 0
	for suf < len(base)-pre && suf < len(x)-pre && base[len(base)-1-suf] == x[len(x)-1-suf] {
		suf++
	}
	b, y := base[pre:len(base)-suf], x[pre:len(x)-suf]
	n, m := len(b), len(y)
	if n == 0 && m == 0 {
		return nil, true
	}
	if n*m > maxCells {
		return nil, false
	}
	// lcs[i][j]: length of the LCS of b[i:] and y[j:]
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if b[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var hunks []hunk
	i, j := 0, 0
	startI, startJ := -1, -1
	flush := func() {
		if startI >= 0 {
			hunks = append(hunks, hunk{pre + startI, pre + i, pre + startJ, pre + j})
			startI, startJ = -1, -1
		}
	}
	for i < n || j < m {
		if i < n && j < m && b[i] == y[j] {
			flush()
			i++
			j++
			continue
		}
		if startI < 0 {
			startI, startJ = i, j
		}
		if j >= m || (i < n && lcs[i+1][j] >= lcs[i][j+1]) {
			i++
		} else {
			j++
		}
	}
	flush()
	return hunks, true
}

func apply(base []string, x []string, hs []hunk, from, to int) []string {
	var out []string
	cur := from
	for _, h := range hs {
		out = append(out, base[cur:h.bs]...)
		out = append(out, x[h.xs:h.xe]...)
		cur = h.be
	}
	return append(out, base[cur:to]...)
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// MergeLines merges local and remote against base. conflict reports whether any region was marked;
// ok is false when the input was too large to diff (nothing was merged).
func MergeLines(local, base, remote []string) (result []string, conflict, ok bool) {
	ha, okA := diff(base, local)
	hb, okB := diff(base, remote)
	if !okA || !okB {
		return nil, false, false
	}
	pos := 0
	i, j := 0, 0
	for i < len(ha) || j < len(hb) {
		// the next hunk, whichever side starts first
		fromA := j >= len(hb) || (i < len(ha) && ha[i].bs <= hb[j].bs)
		var start, end int
		if fromA {
			start, end = ha[i].bs, ha[i].be
		} else {
			start, end = hb[j].bs, hb[j].be
		}
		gi, gj := i, j
		// Collect every hunk, from either side, that touches the group (touching counts, as in git).
		ga, gb := []hunk{}, []hunk{}
		if fromA {
			ga = append(ga, ha[gi])
			gi++
		} else {
			gb = append(gb, hb[gj])
			gj++
		}
		for {
			progressed := false
			for gi < len(ha) && ha[gi].bs <= end {
				ga = append(ga, ha[gi])
				if ha[gi].be > end {
					end = ha[gi].be
				}
				gi++
				progressed = true
			}
			for gj < len(hb) && hb[gj].bs <= end {
				gb = append(gb, hb[gj])
				if hb[gj].be > end {
					end = hb[gj].be
				}
				gj++
				progressed = true
			}
			if !progressed {
				break
			}
		}
		result = append(result, base[pos:start]...)
		switch {
		case len(gb) == 0:
			result = append(result, apply(base, local, ga, start, end)...)
		case len(ga) == 0:
			result = append(result, apply(base, remote, gb, start, end)...)
		default:
			a := apply(base, local, ga, start, end)
			b := apply(base, remote, gb, start, end)
			if equal(a, b) {
				result = append(result, a...)
			} else {
				conflict = true
				result = append(result, "<<<<<<< local")
				result = append(result, a...)
				result = append(result, "=======")
				result = append(result, b...)
				result = append(result, ">>>>>>> remote")
			}
		}
		pos = end
		i, j = gi, gj
	}
	result = append(result, base[pos:]...)
	return result, conflict, true
}

// Merge is MergeLines on text split at "\n" (so a trailing newline is kept).
func Merge(local, base, remote string) (merged string, conflict, ok bool) {
	res, conflict, ok := MergeLines(strings.Split(local, "\n"), strings.Split(base, "\n"), strings.Split(remote, "\n"))
	if !ok {
		return "", false, false
	}
	return strings.Join(res, "\n"), conflict, true
}
