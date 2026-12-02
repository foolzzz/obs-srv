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
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

type config struct {
	ObsURL        string
	TokenFile     string
	Vault         string
	Bin           string
	Queries       string
	SyntaxQueries string // Obsidian search syntax queries, see searchsyntax.go
	Spaces        []string
	Out           string

	// Rename check (optional): both sides must be separate copies of the vault.
	RenameCheck   int
	CopyVault     string
	CopyURL       string
	CopyTokenFile string

	// Copy checks (optional): see copychecks.go. Empty CopyChecks means all.
	CopyChecks    []string
	KeepFixtures  bool
	WordcountSamp int // notes to word-count; 0 = all
}

func main() {
	var cfg config
	var spaces, checks string
	flag.StringVar(&cfg.ObsURL, "obs-url", "", "obs-srv base URL, e.g. http://127.0.0.1:8080")
	flag.StringVar(&cfg.TokenFile, "obs-token-file", "", "file holding the obs-srv bearer token")
	flag.StringVar(&cfg.Vault, "obsidian-vault", "", "Obsidian vault name (as given to vault=)")
	flag.StringVar(&cfg.Bin, "obsidian-bin", "obsidian", "Obsidian CLI binary")
	flag.StringVar(&cfg.Queries, "queries", "", "file with one search query per line (optional)")
	flag.StringVar(&cfg.SyntaxQueries, "obsidian-queries", "", "file with one Obsidian search syntax query per line, # starts a comment (optional); compares the note sets of Obsidian and obs-srv mode obsidian")
	flag.StringVar(&spaces, "spaces", "codex-mem,mine", "comma-separated spaces (top-level folders) to compare")
	flag.StringVar(&cfg.Out, "out", "", "output directory (default local/compare/<timestamp>)")
	flag.IntVar(&cfg.RenameCheck, "rename-check", 0, "rename N notes with at least two backlinks on separate vault copies and compare the rewritten links (0 = off)")
	flag.StringVar(&cfg.CopyVault, "obsidian-copy-vault", "", "copy checks: Obsidian vault name of the copy (must differ from --obsidian-vault)")
	flag.StringVar(&cfg.CopyURL, "copy-obs-url", "", "copy checks: obs-srv base URL serving the copy (must differ from --obs-url)")
	flag.StringVar(&cfg.CopyTokenFile, "copy-token-file", "", "copy checks: file holding the bearer token of the copy's obs-srv")
	flag.StringVar(&checks, "copy-checks", "", "copy checks to run on the copies, comma-separated (default all: "+strings.Join(copyCheckNames, ",")+"); rename also needs --rename-check")
	flag.BoolVar(&cfg.KeepFixtures, "keep-fixtures", false, "copy checks: keep the compare-fixtures folder on both copies")
	flag.IntVar(&cfg.WordcountSamp, "wordcount-sample", 120, "notes to compare word counts for, spread evenly over the sorted notes (0 = all)")
	flag.Parse()
	cfg.Spaces = splitList(spaces)
	cfg.CopyChecks = splitList(checks)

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
	var copyClient CopyAPI
	if copyModeOn(cfg) {
		copyToken, err := readToken(cfg.CopyTokenFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "compare:", err)
			os.Exit(1)
		}
		copyClient = &api.Client{BaseURL: cfg.CopyURL, Token: copyToken, HTTP: &apiHTTP}
	}
	if err := run(ctx, cfg, execRunner{Timeout: callTimeout}, client, copyClient, os.Stdout); err != nil {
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
	case len(cfg.Spaces) == 0:
		return errors.New("--spaces must name at least one space")
	case cfg.RenameCheck < 0:
		return errors.New("--rename-check must not be negative")
	case cfg.WordcountSamp < 0:
		return errors.New("--wordcount-sample must not be negative")
	}
	return checkRenameConfig(cfg)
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
// cp is only used when copy checks are on (see copyModeOn).
func run(ctx context.Context, cfg config, r Runner, srv SrvAPI, cp CopyAPI, stdout io.Writer) error {
	if err := checkRenameConfig(cfg); err != nil {
		return err
	}
	if copyModeOn(cfg) && cp == nil {
		return errors.New("copy checks need a client for the copy")
	}
	var queries []string
	if cfg.Queries != "" {
		var err error
		if queries, err = readQueries(cfg.Queries); err != nil {
			return err
		}
	}
	var syntaxQueries []string
	if cfg.SyntaxQueries != "" {
		var err error
		if syntaxQueries, err = readSyntaxQueries(cfg.SyntaxQueries); err != nil {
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
	c := newComparer(obs, exp, cfg.Spaces)
	c.compareExtras(ctx, collectObsExtra(ctx, r, cfg.Bin, cfg.Vault), collectSrvExtra(ctx, srv), srv)
	for _, q := range queries {
		c.res.Search = append(c.res.Search, searchQuery(ctx, c, r, srv, cfg, q))
	}
	if len(syntaxQueries) > 0 {
		spaces := exp.Spaces
		if len(spaces) == 0 {
			spaces = cfg.Spaces
		}
		c.searchSyntaxMain(ctx, r, srv, cfg, spaces, syntaxQueries)
	}
	if err := c.compareReadB2(ctx, cfg, r, srv); err != nil {
		return err
	}
	if copyModeOn(cfg) {
		if err := c.copyChecks(ctx, cfg, r, cp); err != nil {
			return err
		}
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
	out, err := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "search", "query="+q, "limit="+strconv.Itoa(obsSearchLimit), "format=json")
	if err != nil {
		return QueryResult{Query: q, Coverage: -1, Recall: -1, Error: err.Error()}
	}
	all := parseSearchOutput(out)
	var obsPaths []string
	for _, p := range all {
		if c.scope(p) == scopeMain {
			obsPaths = append(obsPaths, p)
		}
	}
	resp, err := srv.Search(ctx, api.SearchRequest{Query: q, Limit: recallMax, Spaces: cfg.Spaces})
	if err != nil {
		return QueryResult{Query: q, Coverage: -1, Recall: -1, Error: err.Error()}
	}
	var srvPaths []string
	for _, h := range resp.Hits {
		srvPaths = append(srvPaths, h.Path)
	}
	// The ordering table compares the top 30 of each side; recall uses all of
	// obs-srv's hits.
	qr := c.compareSearch(q, obsPaths, srvPaths[:min(len(srvPaths), searchCap)])
	c.addRecall(&qr, obsPaths, srvPaths, resp.Total, len(all) >= obsSearchLimit)
	return qr
}

var apiHTTP = http.Client{Timeout: 2 * time.Minute}
