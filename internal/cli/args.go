package cli

import (
	"fmt"
	"strings"
)

type flagKind int

const (
	kindString flagKind = iota
	kindBool
	kindList // a string flag that may be repeated
)

// parsed holds the positional arguments and flag values of one subcommand. Flags may appear
// before, between or after the positionals, which the standard flag package doesn't allow.
type parsed struct {
	pos   []string
	str   map[string]string
	bools map[string]bool
	lists map[string][]string
}

func parseArgs(args []string, spec map[string]flagKind) (parsed, error) {
	p := parsed{str: map[string]string{}, bools: map[string]bool{}, lists: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "--") {
			p.pos = append(p.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		kind, known := spec[name]
		if !known {
			return p, fmt.Errorf("알 수 없는 옵션입니다: --%s", name)
		}
		switch kind {
		case kindBool:
			if !hasVal {
				p.bools[name] = true
				continue
			}
			switch strings.ToLower(val) {
			case "true", "1", "yes":
				p.bools[name] = true
			case "false", "0", "no":
				p.bools[name] = false
			default:
				return p, fmt.Errorf("--%s 값은 true 또는 false여야 합니다: %q", name, val)
			}
		case kindString, kindList:
			if !hasVal {
				if i+1 >= len(args) {
					return p, fmt.Errorf("--%s 옵션에 값이 필요합니다", name)
				}
				i++
				val = args[i]
			}
			if kind == kindList {
				p.lists[name] = append(p.lists[name], val)
			} else {
				p.str[name] = val
			}
		}
	}
	return p, nil
}
