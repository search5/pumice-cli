package diff3

import (
	"strings"
	"testing"
)

func lines(s ...string) string { return strings.Join(s, "\n") }

func TestEditsOnDifferentLinesMergeCleanly(t *testing.T) {
	base := lines("a", "b", "c", "d", "e")
	local := lines("a", "B-local", "c", "d", "e")
	remote := lines("a", "b", "c", "d", "E-remote")
	got, conflict, ok := Merge(local, base, remote)
	if !ok || conflict || got != lines("a", "B-local", "c", "d", "E-remote") {
		t.Fatalf("got %q conflict=%v ok=%v", got, conflict, ok)
	}
}

func TestSameLineEditedDifferentlyMarksAConflict(t *testing.T) {
	base := lines("a", "b", "c")
	local := lines("a", "mine", "c")
	remote := lines("a", "theirs", "c")
	got, conflict, ok := Merge(local, base, remote)
	want := lines("a", "<<<<<<< local", "mine", "=======", "theirs", ">>>>>>> remote", "c")
	if !ok || !conflict || got != want {
		t.Fatalf("got %q conflict=%v", got, conflict)
	}
}

func TestIdenticalEditsAreNotAConflict(t *testing.T) {
	base := lines("a", "b", "c")
	both := lines("a", "same", "c")
	got, conflict, ok := Merge(both, base, both)
	if !ok || conflict || got != both {
		t.Fatalf("got %q conflict=%v", got, conflict)
	}
}

func TestOneSideOnly(t *testing.T) {
	base := lines("a", "b", "c")
	edited := lines("a", "b2", "c", "d")
	if got, c, _ := Merge(edited, base, base); c || got != edited {
		t.Errorf("local only: %q %v", got, c)
	}
	if got, c, _ := Merge(base, base, edited); c || got != edited {
		t.Errorf("remote only: %q %v", got, c)
	}
}

func TestTrailingNewlineIsKept(t *testing.T) {
	base := "a\nb\nc\n"
	local := "a\nB\nc\n"
	remote := "a\nb\nc\nd\n"
	got, conflict, _ := Merge(local, base, remote)
	if conflict || got != "a\nB\nc\nd\n" {
		t.Fatalf("got %q conflict=%v", got, conflict)
	}
}

func TestAdjacentEditsConflict(t *testing.T) {
	base := lines("a", "b", "c", "d")
	local := lines("a", "B", "c", "d")
	remote := lines("a", "b", "C", "d")
	_, conflict, ok := Merge(local, base, remote)
	if !ok || !conflict {
		t.Fatalf("adjacent changes must conflict, conflict=%v", conflict)
	}
}

func TestEmptyBaseAndBothAdded(t *testing.T) {
	got, conflict, ok := Merge("x", "", "y")
	if !ok || !conflict || !strings.Contains(got, "<<<<<<< local") {
		t.Fatalf("got %q conflict=%v", got, conflict)
	}
	if got, c, _ := Merge("same", "", "same"); c || got != "same" {
		t.Errorf("same additions: %q %v", got, c)
	}
}

func TestInsertionsAndDeletionsAtDistinctPlaces(t *testing.T) {
	base := lines("1", "2", "3", "4", "5", "6")
	local := lines("0", "1", "2", "3", "4", "5", "6") // insert at top
	remote := lines("1", "2", "3", "4", "6")          // delete 5
	got, conflict, _ := Merge(local, base, remote)
	if conflict || got != lines("0", "1", "2", "3", "4", "6") {
		t.Fatalf("got %q conflict=%v", got, conflict)
	}
}

func TestTooLargeToMergeReportsNotOK(t *testing.T) {
	var b strings.Builder
	var l strings.Builder
	for i := 0; i < 9000; i++ {
		b.WriteString("base line ")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString("\n")
		l.WriteString("local line ")
		l.WriteString(strings.Repeat("y", i%5))
		l.WriteString("\n")
	}
	if _, _, ok := Merge(l.String(), b.String(), b.String()+"tail"); ok {
		t.Error("an input this large and different must not be attempted")
	}
}
