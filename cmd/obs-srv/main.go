// Command obs-srv serves a Markdown vault over REST and MCP.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	_ "time/tzdata" // the container image has no zoneinfo; embed it for config.timezone

	"github.com/foolzzz/obs-srv/internal/app"
	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
)

// version is injected with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	if err := run(cmd, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "obs-srv:", err)
		os.Exit(1)
	}
}

func run(cmd string, stdin io.Reader, stdout io.Writer) error {
	switch cmd {
	case "serve":
		return serve()
	case "gen-token":
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		tok := base64.RawURLEncoding.EncodeToString(b[:])
		fmt.Fprintf(stdout, "token:  %s\nsha256: %s\n", tok, auth.HashToken(tok))
		return nil
	case "hash-token":
		raw, err := io.ReadAll(io.LimitReader(stdin, 4096))
		if err != nil {
			return err
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return fmt.Errorf("hash-token: no token on stdin")
		}
		fmt.Fprintln(stdout, auth.HashToken(tok))
		return nil
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	default:
		return fmt.Errorf("unknown command %q (want serve, gen-token, hash-token or version)", cmd)
	}
}

func serve() error {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return app.Run(ctx, cfg, version)
}
