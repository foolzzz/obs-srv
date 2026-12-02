// Command bench is a load-test tool for obs-srv. It drives a weighted mix of
// read operations against one instance and, optionally, an append/edit write
// load against a separate, disposable instance, then prints latency tables.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

type options struct {
	url, tokenFile           string
	duration                 time.Duration
	concurrency              int
	queries                  string
	mix                      string
	writeURL, writeTokenFile string
	writeConcurrency         int
	writeDuration            time.Duration
	writeSpace               string
	jsonOut                  string
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.url, "url", "", "base URL of the instance to read from")
	fs.StringVar(&o.tokenFile, "token-file", "", "file holding the bearer token for --url")
	fs.DurationVar(&o.duration, "duration", 30*time.Second, "read load duration (0 skips the read load; needs --write-url)")
	fs.IntVar(&o.concurrency, "concurrency", 8, "read workers")
	fs.StringVar(&o.queries, "queries", "", "file with one search query per line (default: words from note titles)")
	fs.StringVar(&o.mix, "mix", defaultMix, "read operation weights")
	fs.StringVar(&o.writeURL, "write-url", "", "base URL of a disposable instance to write to (enables the write load)")
	fs.StringVar(&o.writeTokenFile, "write-token-file", "", "token file for --write-url (default: --token-file)")
	fs.IntVar(&o.writeConcurrency, "write-concurrency", 4, "write workers")
	fs.DurationVar(&o.writeDuration, "write-duration", 30*time.Second, "write load duration")
	fs.StringVar(&o.writeSpace, "write-space", "codex-mem", "space whose notes the write load modifies")
	fs.StringVar(&o.jsonOut, "json", "", "also write the report as JSON to this file")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	return o, nil
}

// normalizeURL reduces a base URL to a comparable form.
func normalizeURL(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimRight(s, "/"))
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		host = "127.0.0.1"
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return strings.ToLower(u.Scheme) + "://" + host + ":" + port + strings.TrimRight(u.EscapedPath(), "/")
}

func validate(o options) error {
	if o.url == "" {
		return errors.New("--url is required")
	}
	if o.tokenFile == "" {
		return errors.New("--token-file is required")
	}
	if o.concurrency < 1 || o.writeConcurrency < 1 {
		return errors.New("concurrency values must be at least 1")
	}
	if o.duration < 0 || o.writeDuration <= 0 {
		return errors.New("durations must be positive (--duration may be 0 to skip the read load)")
	}
	if o.duration == 0 && o.writeURL == "" {
		return errors.New("--duration 0 skips the read load; combine it with --write-url")
	}
	if o.writeURL != "" && normalizeURL(o.writeURL) == normalizeURL(o.url) {
		return errors.New("--write-url must not equal --url: the write load modifies notes and needs its own disposable instance")
	}
	if _, err := parseMix(o.mix); err != nil {
		return err
	}
	return nil
}

func readToken(path string) (string, error) {
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read token file: %w", err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("token file %s is empty", path)
	}
	return tok, nil
}

func newClient(base, token string, conns int) *api.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = conns + 2
	tr.MaxIdleConns = conns + 2
	return &api.Client{BaseURL: base, Token: token, HTTP: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

// run executes the benchmark and returns the process exit code: 0 on success
// (including an interrupted run), 1 on operational failure, 2 on bad usage.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := parseFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := validate(o); err != nil {
		fmt.Fprintln(stderr, "bench:", err)
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "bench:", err); return 1 }

	tok, err := readToken(o.tokenFile)
	if err != nil {
		return fail(err)
	}
	seed := time.Now().UnixNano()
	rc := newClient(o.url, tok, o.concurrency)
	if _, err := rc.Status(ctx); err != nil {
		return fail(fmt.Errorf("status of %s: %w", o.url, err))
	}
	var rep Report
	if o.duration > 0 {
		cp, err := loadCorpus(ctx, rc, o.queries)
		if err != nil {
			return fail(err)
		}
		mix, _ := parseMix(o.mix) // validated above
		fmt.Fprintf(stderr, "read load: %d workers for %s over %d notes\n", o.concurrency, o.duration, len(cp.paths))
		rctx, cancel := context.WithTimeout(ctx, o.duration)
		pr := runReadLoad(rctx, rc, cp, mix, o.concurrency, seed)
		cancel()
		rep.Read = &pr
	}

	if o.writeURL != "" && ctx.Err() == nil {
		wtokFile := o.writeTokenFile
		if wtokFile == "" {
			wtokFile = o.tokenFile
		}
		wtok, err := readToken(wtokFile)
		if err != nil {
			return fail(err)
		}
		wc := newClient(o.writeURL, wtok, o.writeConcurrency*2)
		paths, err := listWritable(ctx, wc, o.writeSpace)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stderr, "write load: %d workers for %s over %d notes in space %s\n", o.writeConcurrency, o.writeDuration, len(paths), o.writeSpace)
		wctx, wcancel := context.WithTimeout(ctx, o.writeDuration)
		wpr := runWriteLoad(wctx, wc, paths, o.writeConcurrency, seed)
		wcancel()
		rep.Write = &wpr
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "bench: interrupted; reporting what was measured")
	}

	rep.Print(stdout)
	if o.jsonOut != "" {
		if err := writeJSON(o.jsonOut, rep); err != nil {
			return fail(fmt.Errorf("write json: %w", err))
		}
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
