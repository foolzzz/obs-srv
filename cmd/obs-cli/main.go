// Command obs-cli is the command-line client for obs-srv.
package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/signal"

	"golang.org/x/term"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	e := &env{
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
		getenv: os.Getenv,
		isTTY: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
		},
		readSecret: func() (string, error) {
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			return string(b), err
		},
	}
	os.Exit(run(ctx, e, os.Args[1:]))
}

// env carries everything run needs from the process, so tests can run the
// CLI in-process.
type env struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	getenv func(string) string
	// isTTY reports whether stdin and stdout are both terminals; nil means no.
	isTTY func() bool
	// readSecret reads one line from the terminal without echo.
	readSecret func() (string, error)
	in         *bufio.Reader // shared line reader over stdin, see line
}
