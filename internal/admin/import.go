package admin

import (
	"archive/tar"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Limits caps what one import may extract.
type Limits struct {
	MaxBytes int64 // total extracted file bytes
	MaxFiles int   // files and directories
}

const (
	defaultMaxBytes = 2 << 30
	defaultMaxFiles = 200_000
	maxPathLen      = 4096
)

func (l Limits) withDefaults() Limits {
	if l.MaxBytes <= 0 {
		l.MaxBytes = defaultMaxBytes
	}
	if l.MaxFiles <= 0 {
		l.MaxFiles = defaultMaxFiles
	}
	return l
}

// VaultIsEmpty reports whether a vault directory is a vault nobody has put
// anything in: no entry besides the .git directory and the .gitignore the
// server writes into a new repository, and a history of at most the server's
// own initial commit (which holds no file but that .gitignore). A missing
// directory is empty.
func VaultIsEmpty(ctx context.Context, dir string) (bool, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	hasGit := false
	for _, e := range ents {
		switch e.Name() {
		case ".git":
			hasGit = true
		case ".gitignore":
		default:
			return false, nil
		}
	}
	if !hasGit {
		return true, nil
	}
	// Empty means: no commit at all, or only the server's own initial one. A
	// vault whose notes were deleted still has them in its history, so more
	// than one commit is content. Any git error counts as not empty: what
	// cannot be inspected is not assumed to be empty.
	g := gitx.New(dir)
	out, err := g.Run(ctx, "rev-list", "--count", "--all")
	if err != nil {
		return false, nil
	}
	switch strings.TrimSpace(out) {
	case "0":
		return true, nil
	case "1":
		files, err := g.Run(ctx, "ls-tree", "-r", "--name-only", "HEAD")
		if err != nil {
			return false, nil
		}
		for _, name := range strings.Fields(files) {
			if name != ".gitignore" {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

// ExtractStats is what an import extracted.
type ExtractStats struct {
	Files int // regular files
	Bytes int64
}

const maxPathDepth = 64

// ExtractTarGz unpacks a gzip-compressed tar stream of a vault directory into
// dst (an existing, empty directory), with strict checks: only regular files
// and directories; no absolute paths and no ".." components; no links of any
// kind, so nothing can point outside dst; no duplicate paths; no .git
// component anywhere but at the very top (a nested repository is a way to make
// git run a program named in its config); paths at most maxPathDepth deep; and
// caps on the number of entries (the directories the extraction creates count)
// and on the total extracted bytes. Modes are normalised (owner read/write, no
// setuid, no group or other write). After the extraction a top-level .git
// directory is made safe: see sanitizeGit.
func ExtractTarGz(r io.Reader, dst string, lim Limits) (ExtractStats, error) {
	lim = lim.withDefaults()
	var st ExtractStats
	gz, err := gzip.NewReader(&bodyReader{r: r})
	if err != nil {
		return st, uploadErr(err, "the upload is not a gzip stream")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	entries := 0
	seenDirs := map[string]bool{}
	// mkdir creates dir (a clean relative path) and every parent that is not
	// there yet, counting each new directory like an entry.
	mkdir := func(dir string, mode os.FileMode, explicit bool) error {
		if dir == "" || dir == "." {
			return nil
		}
		cur := ""
		for _, part := range strings.Split(dir, "/") {
			cur = path.Join(cur, part)
			if seenDirs[cur] {
				continue
			}
			seenDirs[cur] = true
			entries++
			if entries > lim.MaxFiles {
				return api.Errorf(api.CodeTooLarge, "the archive has more than %d entries and directories (OBS_IMPORT_MAX_FILES)", lim.MaxFiles)
			}
			if err := os.Mkdir(filepath.Join(dst, filepath.FromSlash(cur)), 0o700); err != nil {
				return uploadErr(err, "create "+cur)
			}
		}
		if explicit {
			return os.Chmod(filepath.Join(dst, filepath.FromSlash(dir)), mode)
		}
		return nil
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return st, uploadErr(err, "the upload is not a valid tar archive")
		}
		rel, skip, err := cleanEntryName(hdr.Name)
		if err != nil {
			return st, err
		}
		if skip { // the root entry "./" is an entry like any other for the cap
			if hdr.Typeflag != tar.TypeDir {
				// Its data would be read and thrown away uncounted.
				return st, badf("the entry %q names the archive root but is not a directory", hdr.Name)
			}
			entries++
			if entries > lim.MaxFiles {
				return st, api.Errorf(api.CodeTooLarge, "the archive has more than %d entries and directories (OBS_IMPORT_MAX_FILES)", lim.MaxFiles)
			}
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		switch hdr.Typeflag {
		case tar.TypeDir:
			// A directory entry may come after its contents, or twice: if it is
			// there already only its mode is set (no file is ever overwritten:
			// files are created with O_EXCL).
			if err := mkdir(rel, dirMode(hdr.Mode), true); err != nil {
				return st, err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > lim.MaxBytes-st.Bytes {
				return st, api.Errorf(api.CodeTooLarge, "the archive extracts to more than %d bytes (OBS_IMPORT_MAX_BYTES)", lim.MaxBytes)
			}
			if err := mkdir(path.Dir(rel), 0, false); err != nil {
				return st, err
			}
			entries++
			if entries > lim.MaxFiles {
				return st, api.Errorf(api.CodeTooLarge, "the archive has more than %d entries and directories (OBS_IMPORT_MAX_FILES)", lim.MaxFiles)
			}
			// O_EXCL: a second entry for the same path is an error, and no
			// existing file or link is ever written through.
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode(hdr.Mode))
			if err != nil {
				if errors.Is(err, os.ErrExist) {
					return st, badf("the archive lists %q twice or conflicts with another entry", rel)
				}
				return st, uploadErr(err, "create "+rel)
			}
			n, cerr := io.Copy(f, io.LimitReader(tr, hdr.Size))
			if err := f.Close(); cerr == nil {
				cerr = err
			}
			if cerr != nil {
				return st, uploadErr(cerr, "write "+rel)
			}
			if n != hdr.Size {
				return st, badf("%q is shorter than its header says", rel)
			}
			st.Bytes += n
			st.Files++
		case tar.TypeSymlink, tar.TypeLink:
			return st, badf("%q is a link; only regular files and directories can be imported", rel)
		case tar.TypeXGlobalHeader:
			continue
		default:
			return st, badf("%q has an unsupported type (only regular files and directories can be imported)", rel)
		}
	}
	if entries == 0 {
		return st, badf("the archive is empty")
	}
	if err := sanitizeGit(dst); err != nil {
		return st, err
	}
	return st, nil
}

// uploadErr turns an error met while reading or unpacking the upload into the
// right kind of API error: a broken or hostile upload is the client's mistake
// (400, 413), only a failure of the server's own disk is internal.
func uploadErr(err error, what string) error {
	var ae *api.Error
	var mbe *http.MaxBytesError
	var corrupt flate.CorruptInputError
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &mbe):
		return api.Errorf(api.CodeTooLarge, "the upload is larger than the limit (%d bytes)", mbe.Limit)
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF), errors.As(err, &corrupt),
		errors.Is(err, gzip.ErrChecksum), errors.Is(err, gzip.ErrHeader), errors.Is(err, tar.ErrHeader):
		return badf("%s: the upload is truncated or corrupt (%v)", what, err)
	case errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR),
		errors.Is(err, syscall.EEXIST), errors.Is(err, syscall.ENOTEMPTY):
		return badf("%s: %v", what, err) // the archive's own structure: a file where a directory must go
	case isBodyErr(err):
		return badf("%s: the upload was interrupted (%v)", what, err)
	}
	// Anything else came from the server's own disk (ENOSPC, EIO, EACCES, EROFS...).
	return fmt.Errorf("%s: %w", what, err)
}

// bodyError marks an error that came from reading the upload (the client or the
// network), as opposed to one from writing the staging directory.
type bodyError struct{ err error }

func (e *bodyError) Error() string { return e.err.Error() }
func (e *bodyError) Unwrap() error { return e.err }

func isBodyErr(err error) bool {
	var be *bodyError
	return errors.As(err, &be)
}

// bodyReader wraps the errors of the upload's reader in *bodyError.
type bodyReader struct{ r io.Reader }

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		err = &bodyError{err}
	}
	return n, err
}

// cleanEntryName turns a tar name into a clean relative slash path. skip is
// true for the root entry ("./").
func cleanEntryName(name string) (rel string, skip bool, err error) {
	if name == "" || strings.ContainsRune(name, 0) || len(name) > maxPathLen {
		return "", false, badf("the archive has an entry with an invalid name")
	}
	if strings.HasPrefix(name, "/") || (len(name) >= 2 && name[1] == ':') {
		return "", false, badf("%q is an absolute path", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false, badf("%q contains \"..\"", name)
		}
	}
	rel = path.Clean(name)
	if rel == "." {
		return "", true, nil
	}
	parts := strings.Split(rel, "/")
	if len(parts) > maxPathDepth {
		return "", false, badf("%q is more than %d directories deep", name, maxPathDepth)
	}
	for i, part := range parts {
		if api.IsDotGitName(part) && !(i == 0 && part == ".git") {
			return "", false, badf("%q has a %q component: only the top-level .git directory of the vault can be imported, not a nested repository", name, part)
		}
	}
	return rel, false, nil
}

func fileMode(m int64) os.FileMode { return os.FileMode(m)&0o755 | 0o600 }
func dirMode(m int64) os.FileMode  { return os.FileMode(m)&0o755 | 0o700 }

// sanitizeGit makes an imported top-level .git directory harmless. Git runs in
// the vault directory all the time, and a repository can name programs to run:
// config keys such as core.fsmonitor or filter.*.clean, hooks, and a .git that
// is a file pointing at some other directory. So .git must be a directory, and
// its config, hooks and alternates are dropped: the history and objects are
// kept, the executable parts are not. Only the three settings that say how the
// repository is stored are carried over from the imported config
// (core.repositoryformatversion, extensions.objectformat, extensions.refstorage;
// anything else in them, or any other value, is refused), so a sha256 or
// reftable repository stays readable. Stale lock files (a vault copied while git
// was running) are removed.
func sanitizeGit(dst string) error {
	g := filepath.Join(dst, ".git")
	st, err := os.Lstat(g)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return badf(".git must be a directory (a gitdir file would point outside the vault)")
	}
	format, err := repoFormat(filepath.Join(g, "config"))
	if err != nil {
		return err
	}
	for _, p := range []string{"hooks", "objects/info/alternates", "commondir", "info/attributes", "worktrees", "modules"} {
		if err := os.RemoveAll(filepath.Join(g, filepath.FromSlash(p))); err != nil {
			return err
		}
	}
	// Stale locks would make every later write to the vault fail.
	_ = filepath.WalkDir(g, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".lock") {
			_ = os.Remove(p)
		}
		return nil
	})
	return os.WriteFile(filepath.Join(g, "config"), []byte(format), 0o600)
}

// repoFormat reads how the imported repository is stored from its config
// (git only reads the file with --file, it runs nothing from it) and returns a
// new minimal config text carrying just that.
func repoFormat(cfg string) (string, error) {
	if _, err := os.Stat(cfg); errors.Is(err, os.ErrNotExist) {
		return minimalConfig("0", "", ""), nil
	}
	out, err := exec.Command("git", "config", "--file", cfg, "--null", "--get-regexp", `^(core\.repositoryformatversion|extensions\..*)$`).Output()
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee) && ee.ExitCode() == 1: // no such key: the defaults
	default:
		return "", badf("the imported .git/config is not readable (%v)", err)
	}
	version, object, refs := "0", "", ""
	for _, rec := range strings.Split(string(out), "\x00") {
		key, val, _ := strings.Cut(rec, "\n")
		switch strings.ToLower(key) {
		case "core.repositoryformatversion":
			version = val
		case "extensions.objectformat":
			object = strings.ToLower(val)
		case "extensions.refstorage":
			refs = strings.ToLower(val)
		default:
			if strings.HasPrefix(strings.ToLower(key), "extensions.") {
				return "", badf("the imported repository uses the extension %q, which this server does not support (only objectformat and refstorage)", key)
			}
		}
	}
	if version != "0" && version != "1" {
		return "", badf("the imported repository has repositoryformatversion %q; only 0 and 1 are supported", version)
	}
	if object != "" && object != "sha1" && object != "sha256" {
		return "", badf("the imported repository has object format %q; only sha1 and sha256 are supported", object)
	}
	if refs != "" && refs != "files" && refs != "reftable" {
		return "", badf("the imported repository has ref storage %q; only files and reftable are supported", refs)
	}
	return minimalConfig(version, object, refs), nil
}

func minimalConfig(version, object, refs string) string {
	var b strings.Builder
	b.WriteString("[core]\n\trepositoryformatversion = " + version + "\n\tfilemode = true\n\tbare = false\n\tlogallrefupdates = true\n")
	if object != "" || refs != "" {
		b.WriteString("[extensions]\n")
		if object != "" {
			b.WriteString("\tobjectformat = " + object + "\n")
		}
		if refs != "" {
			b.WriteString("\trefstorage = " + refs + "\n")
		}
	}
	return b.String()
}

// importVault is POST /admin/v1/import?vault=V[&force=1].
func (h *handler) importVault(ctx context.Context, r *http.Request, c call) (any, error) {
	q := r.URL.Query()
	vault := q.Get("vault")
	force := q.Get("force") == "1" || q.Get("force") == "true"
	if !api.ValidVaultName(vault) {
		return nil, badf("invalid vault name %q", vault)
	}
	// One extraction at a time per server: each one writes a whole vault into
	// staging next to the vaults.
	if !h.importMu.TryLock() {
		return nil, api.Errorf(api.CodeConflict, "another import is running; try again when it has finished")
	}
	defer h.importMu.Unlock()
	var sd VaultData
	var ok bool
	if h.d.Vault != nil {
		sd, ok = h.d.Vault(vault)
	}
	if !ok {
		return nil, api.Errorf(api.CodeNotFound, "no vault %q", vault)
	}
	if h.d.Import == nil {
		return nil, api.Errorf(api.CodeInternal, "import is not available")
	}
	if h.d.Catalog != nil && filepath.Clean(sd.Dir) == filepath.Clean(h.d.Catalog.DataDir()) {
		return nil, badf("vault %q is the data directory itself, so it cannot be swapped", vault) // the catalog refuses such a vault; kept as a guard
	}
	if !force {
		empty, err := VaultIsEmpty(ctx, sd.Dir)
		if err != nil {
			return nil, api.Errorf(api.CodeInternal, "inspect vault %s: %v", vault, err)
		}
		if !empty {
			return nil, api.Errorf(api.CodeConflict, "vault %q is not empty; import with force to replace it (its current content is then kept next to it)", vault)
		}
	}
	lim := h.d.ImportLimits.withDefaults()
	body := io.Reader(http.MaxBytesReader(nil, r.Body, lim.MaxBytes+lim.MaxBytes/8+(1<<20))) // the compressed size is capped too
	// A big upload outlives the server's read timeout, so the one deadline is
	// replaced by a rolling one: each read must make progress within it.
	if info := infoFrom(ctx); info != nil && info.w != nil {
		body = &deadlineReader{r: body, rc: http.NewResponseController(info.w)}
	}
	// Extract next to the vault so that the swap is a rename on one volume.
	tmp, err := os.MkdirTemp(filepath.Dir(sd.Dir), "."+vault+".import-")
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "create the staging directory: %v", err)
	}
	defer os.RemoveAll(tmp) // gone already after a successful swap
	stats, err := ExtractTarGz(body, tmp, lim)
	if err != nil {
		return nil, err
	}
	replaced, err := h.d.Import(context.WithoutCancel(ctx), vault, tmp, force)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, api.Errorf(api.CodeInternal, "import into vault %s failed, the vault is unchanged: %v", vault, err)
	}
	h.log.Info("admin import", "vault", vault, "files", stats.Files, "bytes", stats.Bytes, "force", force, "replaced", replaced, "admin", c.admin, "remote", c.source)
	h.record(c, "vault.import", vault, map[string]any{"files": stats.Files, "bytes": stats.Bytes, "force": force, "replaced": replaced != ""})
	return api.AdminImportResponse{Vault: vault, Files: stats.Files, Bytes: stats.Bytes, Replaced: replaced}, nil
}

// uploadStall is how long a read of the upload may take before the upload is
// given up on.
var uploadStall = 60 * time.Second

// deadlineReader moves the read deadline of the connection forward before each
// read, so an upload may take as long as it keeps making progress.
type deadlineReader struct {
	r  io.Reader
	rc *http.ResponseController
}

func (d *deadlineReader) Read(p []byte) (int, error) {
	_ = d.rc.SetReadDeadline(time.Now().Add(uploadStall))
	return d.r.Read(p)
}

// UploadStall and SetUploadStall let a test shorten the upload deadline.
func UploadStall() time.Duration     { return uploadStall }
func SetUploadStall(d time.Duration) { uploadStall = d }
