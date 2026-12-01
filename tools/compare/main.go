// Command compare checks obs-srv against Obsidian on the same vault: it
// exports link, tag and property data from the Obsidian CLI and from obs-srv,
// compares them and writes report.md and diff.json under local/.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

type config struct {
	ObsURL    string
	TokenFile string
	Vault     string
	Bin       string
	Queries   string
	Zones     []string
	Out       string
}

func main() {
	var cfg config
	var zones string
	flag.StringVar(&cfg.ObsURL, "obs-url", "", "obs-srv base URL, e.g. http://127.0.0.1:8080")
	flag.StringVar(&cfg.TokenFile, "obs-token-file", "", "file holding the obs-srv bearer token")
	flag.StringVar(&cfg.Vault, "obsidian-vault", "", "Obsidian vault name (as given to vault=)")
	flag.StringVar(&cfg.Bin, "obsidian-bin", "obsidian", "Obsidian CLI binary")
	flag.StringVar(&cfg.Queries, "queries", "", "file with one search query per line (optional)")
	flag.StringVar(&zones, "zones", "codex-mem,mine", "comma-separated zones (top-level folders) to compare")
	flag.StringVar(&cfg.Out, "out", "", "output directory (default local/compare/<timestamp>)")
	flag.Parse()
	cfg.Zones = splitList(zones)

	if err := validate(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(2)
	}
	token, err := readToken(cfg.TokenFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(1)
	}
	if cfg.Out == "" {
		cfg.Out = filepath.Join("local", "compare", time.Now().Format("20060102-150405"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	client := &api.Client{BaseURL: cfg.ObsURL, Token: token, HTTP: &apiHTTP}
	if err := run(ctx, cfg, execRunner{}, client, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(1)
	}
}

func validate(cfg config) error {
	switch {
	case cfg.ObsURL == "":
		return errors.New("--obs-url is required")
	case cfg.TokenFile == "":
		return errors.New("--obs-token-file is required")
	case cfg.Vault == "":
		return errors.New("--obsidian-vault is required")
	case len(cfg.Zones) == 0:
		return errors.New("--zones must name at least one zone")
	}
	return nil
}

func readToken(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read token file: %w", err)
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", errors.New("token file is empty")
	}
	return t, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func readQueries(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open queries: %w", err)
	}
	defer f.Close()
	var qs []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if q := strings.TrimSpace(sc.Text()); q != "" {
			qs = append(qs, q)
		}
	}
	return qs, sc.Err()
}

// run performs the export, comparison and report. Differences are not errors.
func run(ctx context.Context, cfg config, r Runner, srv SrvAPI, stdout io.Writer) error {
	var queries []string
	if cfg.Queries != "" {
		var err error
		if queries, err = readQueries(cfg.Queries); err != nil {
			return err
		}
	}
	obs, err := exportObsidian(ctx, r, cfg.Bin, cfg.Vault)
	if err != nil {
		return err
	}
	exp, err := exportSrv(ctx, srv)
	if err != nil {
		return err
	}
	c := newComparer(obs, exp, cfg.Zones)
	for _, q := range queries {
		c.res.Search = append(c.res.Search, searchQuery(ctx, c, r, srv, cfg, q))
	}
	c.finish()
	res := c.res

	if err := writeOutputs(cfg.Out, res); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	fmt.Fprint(stdout, summaryTable(res))
	fmt.Fprintf(stdout, "\nreport: %s\n", filepath.Join(cfg.Out, "report.md"))
	return nil
}

func searchQuery(ctx context.Context, c *comparer, r Runner, srv SrvAPI, cfg config, q string) QueryResult {
	out, err := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "search", "query="+q, "limit=50")
	if err != nil {
		return QueryResult{Query: q, Coverage: -1, Error: err.Error()}
	}
	var obsPaths []string
	for _, p := range parseSearchOutput(out) {
		if c.scope(p) == scopeMain {
			obsPaths = append(obsPaths, p)
		}
	}
	resp, err := srv.Search(ctx, api.SearchRequest{Query: q, Limit: 30, Zones: cfg.Zones})
	if err != nil {
		return QueryResult{Query: q, Coverage: -1, Error: err.Error()}
	}
	var srvPaths []string
	for _, h := range resp.Hits {
		srvPaths = append(srvPaths, h.Path)
	}
	return c.compareSearch(q, obsPaths, srvPaths)
}

var apiHTTP = http.Client{Timeout: 2 * time.Minute}
