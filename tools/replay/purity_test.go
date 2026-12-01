package main

import "testing"

func TestCommandViolates(t *testing.T) {
	cases := []struct {
		name, cmd, mode string
		want            bool
	}{
		// obs mode: allowed
		{"plain obs-cli", "obs-cli read a.md", modeObs, false},
		{"absolute path to obs-cli", "/usr/local/bin/obs-cli ls", modeObs, false},
		{"env prefix", "OBS_URL=http://x obs-cli status", modeObs, false},
		{"env wrapper", "env -i FOO=1 obs-cli status", modeObs, false},
		{"chain with and", "obs-cli mv a.md b.md -m x && obs-cli backlinks b.md", modeObs, false},
		{"chain with semicolon and newline", "obs-cli ls; obs-cli tags\nobs-cli lint", modeObs, false},
		{"heredoc on stdin", "obs-cli apply /dev/stdin <<'EOF'\n{\"ops\":[]}\nEOF", modeObs, false},
		{"cat heredoc piped", "cat <<EOF | obs-cli write n.md --new -m x\n# T\nrm -rf /\nEOF", modeObs, false},
		{"heredoc with indented delimiter", "obs-cli write n.md --new <<-EOF\n\tbody\n\tEOF\nobs-cli ls", modeObs, false},
		{"echo piped", "echo '- item' | obs-cli append n.md --text - -m x", modeObs, false},
		{"printf piped", "printf '%s\\n' a b | obs-cli write n.md --new -m x", modeObs, false},
		{"quoted hash argument", "obs-cli append n.md --text '# Heading' -m 'a; b && c'", modeObs, false},
		{"quoted separators are not commands", "obs-cli search \"a && rm -rf x\"", modeObs, false},
		{"filter after pipe", "obs-cli ls | head -5 | grep foo", modeObs, false},
		{"stderr redirect", "obs-cli read a.md 2>&1 | wc -l", modeObs, false},
		{"redirect to file", "obs-cli read a.md > out.txt", modeObs, false},
		{"command substitution of obs-cli", "obs-cli write n.md --sha $(obs-cli sha a.md) -m x", modeObs, false},
		{"for loop of obs-cli", "for f in a b; do obs-cli read $f; done", modeObs, false},
		{"cat without operands", "cat > /tmp/body.md <<EOF\nhi\nEOF\nobs-cli write n.md --new --file /tmp/body.md -m x", modeObs, false},
		// obs mode: violations
		{"cat a file", "cat notes/a.md", modeObs, true},
		{"grep the vault", "grep -r foo .", modeObs, true},
		{"filter without pipe", "head -3 a.md", modeObs, true},
		{"git in obs mode", "git log", modeObs, true},
		{"violation after chain", "obs-cli ls && cat /x/a.md", modeObs, true},
		{"violation after pipe", "obs-cli ls | python3 -c 'print(1)'", modeObs, true},
		{"violation in subshell", "obs-cli write n.md --text \"$(cat /x/a.md)\" -m x", modeObs, true},
		{"violation in backticks", "obs-cli write n.md --text `cat /x/a.md` -m x", modeObs, true},
		{"violation in parenthesised group", "(cd /x && ls)", modeObs, true},
		{"env prefixed other program", "FOO=1 sed -i s/a/b/ a.md", modeObs, true},
		{"here-string does not hide the program", "cat <<< hi | obs-cli ls; ls /x", modeObs, true},
		{"command after heredoc body", "obs-cli apply - <<EOF\n{}\nEOF\nls /x", modeObs, true},
		{"cd is not plumbing", "cd /x && obs-cli ls", modeObs, true},
		// files mode
		{"git in files mode", "git add a.md && git commit -m x", modeFiles, false},
		{"rg and cat in files mode", "rg foo | head", modeFiles, false},
		{"obs-cli in files mode", "obs-cli read a.md", modeFiles, true},
		{"chained obs-cli in files mode", "git status && obs-cli ls", modeFiles, true},
		{"obs-cli in subshell in files mode", "echo $(obs-cli ls)", modeFiles, true},
		{"env-prefixed obs-cli in files mode", "X=1 obs-cli ls", modeFiles, true},
		{"mention in commit message is fine", "git commit -m 'notes about obs-cli'", modeFiles, false},
		{"obs-cli in heredoc body is data", "git commit -F - <<EOF\nuse obs-cli ls\nEOF", modeFiles, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := commandViolates(c.mode, c.cmd); got != c.want {
				t.Fatalf("commandViolates(%s, %q) = %v, want %v", c.mode, c.cmd, got, c.want)
			}
		})
	}
}

func TestPurityViolationsListsWholeCommandsOnce(t *testing.T) {
	got := PurityViolations(modeObs, []string{"obs-cli ls", "cat a.md && obs-cli ls", "git log"})
	if len(got) != 2 || got[0] != "cat a.md && obs-cli ls" {
		t.Fatalf("got %q", got)
	}
}
