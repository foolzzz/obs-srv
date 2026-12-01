package main

import (
	"path"
	"regexp"
	"strings"
)

// Purity audit: classify every Bash command an agent ran. In obs mode the
// only program allowed to touch the vault is obs-cli (plus shell plumbing that
// feeds it); in files mode obs-cli must not be used at all.

// plumbing programs allowed in obs mode: they only produce text for obs-cli.
var plumbing = map[string]bool{"echo": true, "printf": true, "true": true, ":": true, "export": true}

// filters are allowed in obs mode only when they consume a pipe (they post-process obs-cli output).
var filters = map[string]bool{"head": true, "tail": true, "wc": true, "sort": true, "uniq": true, "cut": true,
	"tr": true, "grep": true, "jq": true, "sed": true, "awk": true, "tee": true}

var reserved = map[string]bool{"then": true, "do": true, "else": true, "elif": true, "if": true, "while": true,
	"until": true, "!": true, "{": true, "}": true, "time": true}

var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// simpleCmd is one parsed simple command.
type simpleCmd struct {
	words    []string
	pipeFrom bool // fed by a pipe
}

// PurityViolations returns the commands (of the given Bash invocations) that
// break the mode's rules. Each offending command is reported once, whole.
func PurityViolations(mode string, commands []string) []string {
	var out []string
	for _, c := range commands {
		if commandViolates(mode, c) {
			if len(c) > 300 {
				c = c[:300] + "..."
			}
			out = append(out, c)
		}
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func commandViolates(mode, command string) bool {
	for _, sc := range parseShell(command) {
		prog, args := programOf(sc.words)
		if prog == "" {
			continue
		}
		isCLI := prog == "obs-cli"
		if mode == modeFiles {
			if isCLI {
				return true
			}
			continue
		}
		switch {
		case isCLI, plumbing[prog]:
		case prog == "cat" && !hasOperand(args):
		case filters[prog] && sc.pipeFrom:
		default:
			return true
		}
	}
	return false
}

// hasOperand reports whether args contain a non-flag word (a file operand).
func hasOperand(args []string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return true
		}
	}
	return false
}

// programOf skips assignments, reserved words and wrappers (env, command,
// exec, nohup) and returns the program basename and its arguments.
func programOf(words []string) (string, []string) {
	i := 0
	for i < len(words) {
		w := words[i]
		switch {
		case assignRe.MatchString(w), reserved[w]:
			i++
		case w == "env" || w == "command" || w == "exec" || w == "nohup" || w == "builtin":
			i++
			for i < len(words) && (strings.HasPrefix(words[i], "-") || assignRe.MatchString(words[i])) {
				i++
			}
		default:
			switch w {
			case "for", "case", "select", "done", "fi", "esac", "function":
				return "", nil // control-flow header or terminator, not a program
			}
			return path.Base(w), words[i+1:]
		}
	}
	return "", nil
}

// parseShell splits a command line into simple commands. It understands
// quotes, heredocs, redirections, pipes, && || ; & newlines, parentheses and
// $(...) / backtick substitutions (parsed recursively). It is an auditor, not
// a shell: on odd input it errs towards producing more commands.
func parseShell(src string) []simpleCmd {
	var cmds []simpleCmd
	var words []string
	var cur strings.Builder
	inWord := false
	curPiped := false // the command being read is fed by a pipe
	type heredoc struct {
		delim string
		strip bool
	}
	var pending []heredoc
	skipRedirTarget := false

	flushWord := func() {
		if !inWord {
			return
		}
		w := cur.String()
		cur.Reset()
		inWord = false
		if skipRedirTarget {
			skipRedirTarget = false
			return
		}
		words = append(words, w)
	}
	endCmd := func(pipe bool) {
		flushWord()
		skipRedirTarget = false
		if len(words) > 0 {
			cmds = append(cmds, simpleCmd{words: words, pipeFrom: curPiped})
		}
		words = nil
		curPiped = pipe
	}

	rs := []rune(src)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs):
			inWord = true
			i++
			cur.WriteRune(rs[i])
		case r == '\'':
			inWord = true
			for i++; i < len(rs) && rs[i] != '\''; i++ {
				cur.WriteRune(rs[i])
			}
		case r == '"':
			inWord = true
			for i++; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' && i+1 < len(rs) {
					i++
				} else if rs[i] == '$' && i+1 < len(rs) && rs[i+1] == '(' {
					body, end := matchParen(rs, i+1)
					cmds = append(cmds, parseShell(body)...)
					i = end
					continue
				} else if rs[i] == '`' {
					body, end := matchTick(rs, i)
					cmds = append(cmds, parseShell(body)...)
					i = end
					continue
				}
				cur.WriteRune(rs[i])
			}
		case r == '$' && i+1 < len(rs) && rs[i+1] == '(':
			inWord = true
			body, end := matchParen(rs, i+1)
			cmds = append(cmds, parseShell(body)...)
			i = end
		case r == '`':
			inWord = true
			body, end := matchTick(rs, i)
			cmds = append(cmds, parseShell(body)...)
			i = end
		case r == '<' && i+1 < len(rs) && rs[i+1] == '<' && !(i+2 < len(rs) && rs[i+2] == '<'):
			// heredoc: read the delimiter word, bodies are skipped at the next newline
			flushWord()
			j := i + 2
			strip := false
			if j < len(rs) && rs[j] == '-' {
				strip = true
				j++
			}
			for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
				j++
			}
			var d strings.Builder
			for j < len(rs) && !strings.ContainsRune(" \t\n;|&<>()", rs[j]) {
				if rs[j] != '\'' && rs[j] != '"' && rs[j] != '\\' {
					d.WriteRune(rs[j])
				}
				j++
			}
			pending = append(pending, heredoc{d.String(), strip})
			i = j - 1
		case r == '\n':
			endCmd(false)
			for _, h := range pending {
				i = skipHeredoc(rs, i+1, h.delim, h.strip)
			}
			pending = nil
		case r == ' ' || r == '\t':
			flushWord()
		case r == '#' && !inWord:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			i-- // let the newline be handled
		case r == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				i++
				endCmd(false)
			} else {
				if i+1 < len(rs) && rs[i+1] == '&' {
					i++
				}
				endCmd(true)
			}
		case r == '&':
			switch {
			case i+1 < len(rs) && rs[i+1] == '&':
				i++
				endCmd(false)
			case i+1 < len(rs) && rs[i+1] == '>': // &> and &>>
				flushWord()
				i++
				if i+1 < len(rs) && rs[i+1] == '>' {
					i++
				}
				skipRedirTarget = true
			default:
				endCmd(false)
			}
		case r == ';' || r == '(' || r == ')':
			endCmd(false)
		case r == '>' || r == '<':
			// redirection: drop a preceding fd number, then the target word
			if inWord && isDigits(cur.String()) {
				cur.Reset()
				inWord = false
			} else {
				flushWord()
			}
			for i+1 < len(rs) && (rs[i+1] == r || rs[i+1] == '|') {
				i++
			}
			if i+1 < len(rs) && rs[i+1] == '&' && r != '&' { // >&2, <&0, >&-: no target word
				i++
				for i+1 < len(rs) && (rs[i+1] >= '0' && rs[i+1] <= '9' || rs[i+1] == '-') {
					i++
				}
			} else {
				skipRedirTarget = true
			}
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	endCmd(false)
	return cmds
}

// matchParen returns the text inside the parentheses opening at rs[open] and the index of the closing one.
func matchParen(rs []rune, open int) (string, int) {
	depth := 0
	for i := open; i < len(rs); i++ {
		switch rs[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return string(rs[open+1 : i]), i
			}
		}
	}
	return string(rs[open+1:]), len(rs) - 1
}

func matchTick(rs []rune, open int) (string, int) {
	for i := open + 1; i < len(rs); i++ {
		if rs[i] == '`' {
			return string(rs[open+1 : i]), i
		}
	}
	return string(rs[open+1:]), len(rs) - 1
}

// skipHeredoc consumes lines from start until the delimiter line; it returns
// the index of the newline ending the delimiter line (or len(rs)-1).
func skipHeredoc(rs []rune, start int, delim string, strip bool) int {
	i := start
	for i < len(rs) {
		j := i
		for j < len(rs) && rs[j] != '\n' {
			j++
		}
		line := string(rs[i:j])
		if strip {
			line = strings.TrimLeft(line, "\t")
		}
		if line == delim {
			return j
		}
		i = j + 1
	}
	return len(rs) - 1
}
