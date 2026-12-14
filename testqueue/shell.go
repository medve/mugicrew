package testqueue

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const literalWord = `[a-zA-Z0-9_./=,:+%@-]`

var shellToken = regexp.MustCompile(`^(?:[ \t]+|&&|[;\n]|(?:[a-zA-Z_][a-zA-Z0-9_]*=)?(?:"` + literalWord + `*"|'` + literalWord + `*')|` + literalWord + `+)`)

func shellCommandText(argv []string) (script string, literalFlags bool) {
	if len(argv) < 3 || !slices.Contains([]string{"bash", "/bin/bash", "/usr/bin/bash", "sh", "/bin/sh", "/usr/bin/sh"}, argv[0]) {
		return "", false
	}
	flags, script := argv[1:len(argv)-1], argv[len(argv)-1]
	if len(script) > 4096 {
		return "", false
	}
	if slices.Equal(flags, []string{"-c"}) || slices.Equal(flags, []string{"-ec"}) ||
		(filepath.Base(argv[0]) == "bash" && slices.Equal(flags, []string{"-euo", "pipefail", "-c"})) {
		return script, true
	}
	if slices.Equal(flags, []string{"-lc"}) || slices.Equal(flags, []string{"-euc"}) {
		return script, false
	}
	return "", false
}

// Accept only a bounded list of literal arguments separated by serial shell
// operators. Expansions, redirections and other shell syntax stay opaque.
func literalShellCommands(argv []string) [][]string {
	script, ok := shellCommandText(argv)
	if !ok {
		return nil
	}
	var commands [][]string
	var args []string
	last := ""
	adjacent := false
	for len(script) > 0 {
		token := shellToken.FindString(script)
		if token == "" {
			return nil
		}
		script = script[len(token):]
		switch {
		case token == "&&" || token == ";" || token == "\n":
			if len(args) > 0 {
				commands = append(commands, args)
				if len(commands) > 8 {
					return nil
				}
				args, last = nil, token
			} else if token != "\n" {
				return nil
			}
			adjacent = false
		case token[0] == ' ' || token[0] == '\t':
			adjacent = false
		default:
			if adjacent {
				return nil
			}
			if i := strings.IndexAny(token, `"'`); i >= 0 {
				literal := token[i+1 : len(token)-1]
				// Quoting an entire assignment word suppresses its assignment semantics.
				if i == 0 && strings.Contains(literal, "=") {
					return nil
				}
				token = token[:i] + literal
			}
			args = append(args, token)
			adjacent = true
		}
	}
	if len(args) > 0 {
		commands = append(commands, args)
	} else if last == "&&" {
		return nil
	}
	if len(commands) > 8 {
		return nil
	}
	return commands
}

var opaqueShellLine = regexp.MustCompile(`(?m)^[ \t]*(?:exec[ \t]+)?((?:[a-zA-Z_][a-zA-Z0-9_]*=[^ \t\n;&|<>]+[ \t]+)*)(make|go|pg_prove|docker)([ \t]+[^\n;&|<>]*|$)`)

// Report hints from familiar command lines without treating the shell body as
// a plan. A line can be conditional or quoted, so these hints never determine
// which queue runs the command.
func opaqueShellHints(script string) []string {
	var hints []string
	for _, match := range opaqueShellLine.FindAllStringSubmatch(script, 8) {
		_, labels, _ := commandEnv(strings.Fields(match[1]), true)
		args := append([]string{match[2]}, strings.Fields(match[3])...)
		hint := directCommandSignature(args, labels)
		if !slices.Contains(hints, hint) {
			hints = append(hints, hint)
		}
	}
	return hints
}
