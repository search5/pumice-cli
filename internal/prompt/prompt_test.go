package prompt

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func newP(in string) (*Prompter, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return New(strings.NewReader(in), out), out
}

func TestChooseReturnsTheNumberedItem(t *testing.T) {
	p, out := newP("2\n")
	i, err := p.Choose("저장소를 고르세요", []string{"a", "b", "c"})
	if err != nil || i != 1 {
		t.Fatalf("i = %d, err = %v", i, err)
	}
	for _, want := range []string{"저장소를 고르세요", "1) a", "2) b", "3) c"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestChooseCancelOnEmptyQuitOrEOF(t *testing.T) {
	for _, in := range []string{"\n", "q\n", "Q\n", ""} {
		p, _ := newP(in)
		if _, err := p.Choose("t", []string{"a"}); !errors.Is(err, ErrCancelled) {
			t.Errorf("input %q: err = %v", in, err)
		}
	}
}

func TestChooseGivesUpAfterThreeBadAnswers(t *testing.T) {
	p, out := newP("x\n0\n9\n1\n")
	if _, err := p.Choose("t", []string{"a"}); !errors.Is(err, ErrTooManyTries) {
		t.Fatalf("err = %v", err)
	}
	if strings.Count(out.String(), "올바른 번호") != 3 {
		t.Errorf("output:\n%s", out)
	}
	p, _ = newP("x\n1\n")
	if i, err := p.Choose("t", []string{"a"}); err != nil || i != 0 {
		t.Errorf("a retry should work: %d %v", i, err)
	}
}

func TestConfirmAcceptsOnlyYes(t *testing.T) {
	for in, want := range map[string]bool{"y\n": true, "Y\n": true, "yes\n": true, "예\n": true, "n\n": false, "\n": false, "": false, "아니오\n": false} {
		p, _ := newP(in)
		got, err := p.Confirm("진행할까요?")
		if err != nil || got != want {
			t.Errorf("input %q: got %v, %v", in, got, err)
		}
	}
}

func TestAskReadsATrimmedLine(t *testing.T) {
	p, _ := newP("  ~/Notes  \n")
	got, err := p.Ask("경로")
	if err != nil || got != "~/Notes" {
		t.Errorf("got %q, %v", got, err)
	}
	p, _ = newP("\n")
	if _, err := p.Ask("경로"); !errors.Is(err, ErrCancelled) {
		t.Errorf("empty answer should cancel: %v", err)
	}
}

func TestSequentialQuestionsShareOneReader(t *testing.T) {
	p, _ := newP("2\n/tmp/x\ny\n")
	if i, _ := p.Choose("t", []string{"a", "b"}); i != 1 {
		t.Fatal(i)
	}
	if s, _ := p.Ask("p"); s != "/tmp/x" {
		t.Fatal(s)
	}
	if ok, _ := p.Confirm("c"); !ok {
		t.Fatal("confirm")
	}
}
