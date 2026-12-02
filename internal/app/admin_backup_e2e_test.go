package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "safe.directory=*"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// tarEntries returns name -> content of a tar.gz.
func tarEntries(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[strings.TrimSuffix(h.Name, "/")] = string(b)
	}
}

func TestAdminWhoami(t *testing.T) {
	e := startAdmin(t)
	who, err := e.admin.Whoami(context.Background())
	if err != nil || who.Key != "root" || who.Expires == nil {
		t.Fatalf("whoami = %+v %v", who, err)
	}
	if d := time.Until(*who.Expires); d < 28*24*time.Hour || d > 31*24*time.Hour {
		t.Errorf("expires %v is not about 30 days away", who.Expires)
	}
	_, err = (&api.AdminClient{BaseURL: e.adminBase, Token: tok("both")}).Whoami(context.Background())
	wantCode(t, err, api.CodeUnauthorized)
	_, err = e.client(adminTok, "").Whoami(context.Background()) // the main API's whoami
	wantCode(t, err, api.CodeUnauthorized)
}

func TestAdminBackupAndArchiveOfOneSpace(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp) // the snapshots go here, so leftovers are this test's own
	e := startAdmin(t)
	ctx := context.Background()
	writeNote(t, e.client(tok("both"), "alpha"), "codex-mem/topic/a.md", "# A\n\nalpha-only-words\n")
	writeNote(t, e.client(tok("both"), "beta"), "codex-mem/topic/b.md", "# B\n\nbeta-only-words\n")
	// A file in a zone git does not track (inbox) written straight to disk.
	if err := os.MkdirAll(filepath.Join(e.root, "alpha", "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, "alpha", "inbox", "raw.md"), []byte("untracked-inbox-words"), 0o644); err != nil {
		t.Fatal(err)
	}

	var bundle bytes.Buffer
	n, err := e.admin.Backup(ctx, "alpha", &bundle)
	if err != nil || n == 0 || n != int64(bundle.Len()) {
		t.Fatalf("backup: %d bytes, %v", n, err)
	}
	bf := filepath.Join(t.TempDir(), "alpha.bundle")
	if err := os.WriteFile(bf, bundle.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "-q", bf, clone).CombinedOutput(); err != nil {
		t.Fatalf("the bundle does not clone: %v\n%s", err, out)
	}
	all := git(t, clone, "log", "-p", "--all", "--format=%s")
	if !strings.Contains(all, "add codex-mem/topic/a.md") || !strings.Contains(all, "alpha-only-words") {
		t.Errorf("the bundle lacks the space's own commit:\n%s", all)
	}
	if strings.Contains(all, "beta-only-words") || strings.Contains(all, "topic/b.md") {
		t.Errorf("the bundle holds another space's content:\n%s", all)
	}
	git(t, clone, "fsck")

	var tgz bytes.Buffer
	if _, err := e.admin.Archive(ctx, "alpha", &tgz); err != nil {
		t.Fatal(err)
	}
	files := tarEntries(t, tgz.Bytes())
	if !strings.Contains(files["codex-mem/topic/a.md"], "alpha-only-words") {
		t.Errorf("the archive lacks the tracked note: %v", keys(files))
	}
	if files["inbox/raw.md"] != "untracked-inbox-words" {
		t.Errorf("the archive lacks the untracked zone file: %v", keys(files))
	}
	if _, ok := files[".git/HEAD"]; !ok {
		t.Errorf("the archive lacks .git: %v", keys(files))
	}
	for name, body := range files {
		if strings.Contains(body, "beta-only-words") || strings.Contains(name, "topic/b.md") {
			t.Errorf("the archive holds another space's content: %s", name)
		}
	}

	// Unknown space, bad name, wrong credentials.
	_, err = e.admin.Backup(ctx, "ghost", io.Discard)
	wantCode(t, err, api.CodeNotFound)
	_, err = e.admin.Archive(ctx, "ghost", io.Discard)
	wantCode(t, err, api.CodeNotFound)
	_, err = e.admin.Backup(ctx, "Bad_Name", io.Discard)
	wantCode(t, err, api.CodeBadRequest)
	_, err = (&api.AdminClient{BaseURL: e.adminBase, Token: tok("both")}).Backup(ctx, "alpha", io.Discard)
	wantCode(t, err, api.CodeUnauthorized)
	resp, err := http.Get(e.adminBase + api.PathAdminBackup + "?space=alpha")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("backup without a key: %d", resp.StatusCode)
	}

	// Logged and counted, never in the config history, nothing secret in the log.
	m := fetch(t, e.metricsBase+api.PathMetrics)
	for _, want := range []string{`obs_admin_requests_total{op="backup",result="ok"} 1`, `obs_admin_requests_total{op="archive",result="ok"} 1`, `obs_admin_requests_total{op="backup",result="not_found"} 1`} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics lack %s:\n%s", want, grepLines(m, "obs_admin"))
		}
	}
	log := e.logs.String()
	if !strings.Contains(log, `"admin download"`) || strings.Contains(log, adminTok) || strings.Contains(log, auth.HashToken(adminTok)) || strings.Contains(log, "alpha-only-words") {
		t.Errorf("log: %s", log)
	}
	// Every successful backup and archive is audited (an admin credential can
	// read any space through them): one empty commit each, by the admin key,
	// with the source address; the failed calls above left nothing.
	audit, err := e.admin.Audit(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var reads []string
	for _, en := range audit.Entries {
		if strings.HasPrefix(en.Op, "space.backup") || strings.HasPrefix(en.Op, "space.archive") {
			reads = append(reads, en.Op+" "+en.Target+" by "+en.Admin+" from "+en.Source)
		}
	}
	if len(reads) != 2 {
		t.Errorf("audit lists %v, want one backup and one archive", reads)
	}
	for _, r := range reads {
		if !strings.HasSuffix(r, " alpha by root from 127.0.0.1") {
			t.Errorf("audit entry %q", r)
		}
	}
	if h := git(t, e.cfgDir, "log", "--format=%an|%s"); !strings.Contains(h, "root|space.backup alpha") || !strings.Contains(h, "root|space.archive alpha") {
		t.Errorf("history:\n%s", h)
	}
	// The handler removes the snapshot right after the last byte is sent,
	// which can be just after the client has returned.
	waitFor(t, 5*time.Second, "snapshot files removed", func() bool {
		left, _ := filepath.Glob(filepath.Join(tmp, "obs-srv-snapshot-*"))
		return len(left) == 0
	})
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Backups are taken while the space is being written: every bundle clones and
// verifies, every archive extracts, and the writers are not failed by it.
func TestAdminBackupWhileWriting(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	cl := e.client(tok("both"), "alpha")
	var stop atomic.Bool
	var wg sync.WaitGroup
	var writeErrs atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			empty := ""
			_, err := cl.Apply(ctx, api.ApplyRequest{Reason: "w", Ops: []api.Op{{Op: api.OpWrite, Path: "codex-mem/topic/n" + string(rune('a'+i%20)) + ".md", SHA256: &empty, Content: "---\nkind: topic\nsummary: s.\n---\nx\n"}}})
			if err != nil && !api.IsCode(err, api.CodeConflict) {
				writeErrs.Add(1)
			}
		}
	}()
	writeNote(t, cl, "codex-mem/topic/seed.md", "# seed\n")
	for i := 0; i < 5; i++ {
		var b, a bytes.Buffer
		if _, err := e.admin.Backup(ctx, "alpha", &b); err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
		if _, err := e.admin.Archive(ctx, "alpha", &a); err != nil {
			t.Fatalf("archive %d: %v", i, err)
		}
		bf := filepath.Join(t.TempDir(), "x.bundle")
		os.WriteFile(bf, b.Bytes(), 0o600)
		clone := filepath.Join(t.TempDir(), "c")
		if out, err := exec.Command("git", "clone", "-q", bf, clone).CombinedOutput(); err != nil {
			t.Fatalf("bundle %d does not clone: %v\n%s", i, err, out)
		}
		git(t, clone, "fsck")
		if files := tarEntries(t, a.Bytes()); files["codex-mem/topic/seed.md"] == "" {
			t.Fatalf("archive %d lacks the seed note", i)
		}
	}
	stop.Store(true)
	wg.Wait()
	if writeErrs.Load() > 0 {
		t.Errorf("%d writes failed while backups ran", writeErrs.Load())
	}
}

// OBS_ADMIN_ALLOW_PUBLISHED lets the admin listener sit on a non-loopback
// address (a container behind a published loopback port): it serves, the Host
// check still allows loopback names on any port, and a warning is logged.
func TestAdminAllowPublishedListener(t *testing.T) {
	e := startAdminWith(t, "0.0.0.0:0", true)
	if _, err := e.admin.Spaces(context.Background()); err != nil {
		t.Fatalf("the admin listener on 0.0.0.0 does not serve: %v", err)
	}
	if log := e.logs.String(); !strings.Contains(log, "OBS_ADMIN_ALLOW_PUBLISHED") || !strings.Contains(log, `"level":"WARN"`) || !strings.Contains(log, "host loopback") {
		t.Errorf("no startup warning:\n%s", log)
	}
	get := func(host string) int {
		req, _ := http.NewRequest("GET", e.adminBase+api.PathAdminSpaces, nil)
		req.Header.Set("Authorization", "Bearer "+adminTok)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for host, want := range map[string]int{"127.0.0.1:6066": 200, "localhost:6066": 200, "[::1]:12345": 200, "localhost": 200, "admin.example.com:6066": 403, "10.0.0.5:6066": 403, "0.0.0.0:6066": 403} {
		if got := get(host); got != want {
			t.Errorf("Host %q: %d, want %d", host, got, want)
		}
	}
}

// Without the switch a non-loopback admin address is refused at startup.
func TestAdminNonLoopbackRefusedWithoutTheSwitch(t *testing.T) {
	cfg := &config.Config{VaultDir: t.TempDir(), AdminListen: "0.0.0.0:6066", ScanInterval: time.Second, ExternalQuiet: time.Second}
	err := Run(context.Background(), cfg, "e2e")
	if err == nil || !strings.Contains(err.Error(), "OBS_ADMIN_ALLOW_PUBLISHED") {
		t.Fatalf("err = %v", err)
	}
}

// If the audit record cannot be written, the call fails before any data is
// sent and nothing is left behind.
func TestAdminBackupFailsWhenTheAuditCannotBeWritten(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	e := startAdmin(t)
	ctx := context.Background()
	writeNote(t, e.client(tok("both"), "alpha"), "codex-mem/topic/a.md", "# A\n")
	if _, err := e.admin.SpaceUpdate(ctx, api.AdminSpaceRequest{Name: "alpha", Description: "Alpha notes"}); err != nil { // creates the history
		t.Fatal(err)
	}
	headBefore := git(t, e.cfgDir, "rev-parse", "HEAD")
	lock := filepath.Join(e.cfgDir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	n, err := e.admin.Backup(ctx, "alpha", &buf)
	wantCode(t, err, api.CodeInternal)
	if n != 0 || buf.Len() != 0 {
		t.Errorf("%d bytes were sent although the audit failed", n)
	}
	_, err = e.admin.Archive(ctx, "alpha", &buf)
	wantCode(t, err, api.CodeInternal)
	os.Remove(lock)
	waitFor(t, 5*time.Second, "snapshot files removed", func() bool {
		left, _ := filepath.Glob(filepath.Join(tmp, "obs-srv-snapshot-*"))
		return len(left) == 0
	})
	if got := git(t, e.cfgDir, "rev-parse", "HEAD"); got != headBefore {
		t.Error("a failed call left a commit")
	}
	// And it works once the history can be written again.
	if _, err := e.admin.Backup(ctx, "alpha", io.Discard); err != nil {
		t.Fatalf("backup after the lock is gone: %v", err)
	}
	if h := git(t, e.cfgDir, "log", "--format=%s", "-1"); !strings.HasPrefix(h, "space.backup alpha") {
		t.Errorf("last commit %q", h)
	}
}
