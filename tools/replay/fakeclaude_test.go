package main

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFakeClaude writes an executable shell script that stands in for the
// claude CLI: it records its arguments and working directory, optionally runs
// body, then prints the fixture stream.
func writeFakeClaude(t *testing.T, body string) (bin, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	fixture, err := filepath.Abs("testdata/stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// obs-cli in the fixture becomes git so that files-mode runs stay pure.
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argsFile + "'\npwd >> '" + argsFile + "'\n" + body + "\nsed 's/obs-cli /git /' '" + fixture + "'\n"
	bin = filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argsFile
}
