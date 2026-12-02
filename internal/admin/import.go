package admin

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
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

// SpaceIsEmpty reports whether a space directory is a space nobody has put
// anything in: no entry besides the .git directory and the .gitignore the
// server writes into a new repository, and no file in HEAD other than that
// .gitignore. A missing directory is empty.
func SpaceIsEmpty(ctx context.Context, dir string) (bool, error) {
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
	// A failing ls-tree (no HEAD yet) means there is nothing committed.
	out, err := gitx.New(dir).Run(ctx, "ls-tree", "-r", "--name-only", "HEAD")
	if err != nil {
		return true, nil
	}
	for _, name := range strings.Fields(out) {
		if name != ".gitignore" {
			return false, nil
		}
	}
	return true, nil
}

// ExtractStats is what an import extracted.
type ExtractStats struct {
	Files int // regular files
	Bytes int64
}

// ExtractTarGz unpacks a gzip-compressed tar stream of a vault directory into
// dst (an existing, empty directory), with strict checks: only regular files
// and directories; no absolute paths and no ".." components; no links of any
// kind, so nothing can point outside dst; no duplicate paths; and caps on the
// number of entries and the total extracted bytes. Modes are normalised
// (owner read/write, no setuid, no group or other write). After the extraction
// a .git directory is made safe: see sanitizeGit.
func ExtractTarGz(r io.Reader, dst string, lim Limits) (ExtractStats, error) {
	lim = lim.withDefaults()
	var st ExtractStats
	gz, err := gzip.NewReader(r)
	if err != nil {
		return st, badf("the upload is not a gzip stream: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	entries := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			var ae *api.Error
			if errors.As(err, &ae) {
				return st, ae
			}
			return st, badf("the upload is not a valid tar archive: %v", err)
		}
		rel, skip, err := cleanEntryName(hdr.Name)
		if err != nil {
			return st, err
		}
		if skip {
			continue
		}
		entries++
		if entries > lim.MaxFiles {
			return st, api.Errorf(api.CodeTooLarge, "the archive has more than %d entries (OBS_IMPORT_MAX_FILES)", lim.MaxFiles)
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return st, fmt.Errorf("create %s: %w", rel, err)
			}
			if err := os.Chmod(target, dirMode(hdr.Mode)); err != nil {
				return st, err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > lim.MaxBytes-st.Bytes {
				return st, api.Errorf(api.CodeTooLarge, "the archive extracts to more than %d bytes (OBS_IMPORT_MAX_BYTES)", lim.MaxBytes)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return st, fmt.Errorf("create %s: %w", rel, err)
			}
			// O_EXCL: a second entry for the same path is an error, and no
			// existing file or link is ever written through.
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode(hdr.Mode))
			if err != nil {
				if errors.Is(err, os.ErrExist) {
					return st, badf("the archive lists %q twice or conflicts with another entry", rel)
				}
				return st, fmt.Errorf("create %s: %w", rel, err)
			}
			n, cerr := io.Copy(f, io.LimitReader(tr, hdr.Size))
			if err := f.Close(); cerr == nil {
				cerr = err
			}
			if cerr != nil {
				return st, fmt.Errorf("write %s: %w", rel, cerr)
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
	return rel, false, nil
}

func fileMode(m int64) os.FileMode { return os.FileMode(m)&0o755 | 0o600 }
func dirMode(m int64) os.FileMode  { return os.FileMode(m)&0o755 | 0o700 }

// sanitizeGit makes an imported .git directory harmless. Git runs in the
// space directory all the time, and a repository can name programs to run:
// config keys such as core.fsmonitor or filter.*.clean, hooks, and a .git
// that is a file pointing at some other directory. So .git must be a
// directory, and its config, hooks and alternates are dropped: the history
// and objects are kept, the executable parts are not.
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
		return badf(".git must be a directory (a gitdir file would point outside the space)")
	}
	for _, p := range []string{"hooks", "objects/info/alternates", "commondir", "info/attributes", "worktrees", "modules"} {
		if err := os.RemoveAll(filepath.Join(g, filepath.FromSlash(p))); err != nil {
			return err
		}
	}
	cfg := "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n\tlogallrefupdates = true\n"
	return os.WriteFile(filepath.Join(g, "config"), []byte(cfg), 0o600)
}

// importSpace is POST /admin/v1/import?space=S[&force=1].
func (h *handler) importSpace(ctx context.Context, r *http.Request, c call) (any, error) {
	q := r.URL.Query()
	space := q.Get("space")
	force := q.Get("force") == "1" || q.Get("force") == "true"
	if !api.ValidSpaceName(space) {
		return nil, badf("invalid space name %q", space)
	}
	var sd SpaceData
	var ok bool
	if h.d.Space != nil {
		sd, ok = h.d.Space(space)
	}
	if !ok {
		return nil, api.Errorf(api.CodeNotFound, "no space %q", space)
	}
	if h.d.Import == nil {
		return nil, api.Errorf(api.CodeInternal, "import is not available")
	}
	if filepath.Clean(sd.Dir) == filepath.Clean(h.d.Config.VaultDir) {
		return nil, badf("space %q is the vault directory itself (this config has no spaces: list), so it cannot be swapped; list the spaces in the config, whose directories are then <vault dir>/<name>, to import", space)
	}
	if !force {
		empty, err := SpaceIsEmpty(ctx, sd.Dir)
		if err != nil {
			return nil, api.Errorf(api.CodeInternal, "inspect space %s: %v", space, err)
		}
		if !empty {
			return nil, api.Errorf(api.CodeConflict, "space %q is not empty; import with force to replace it (its current content is then kept next to it)", space)
		}
	}
	// A big upload outlives the server's read timeout.
	if info := infoFrom(ctx); info != nil && info.w != nil {
		_ = http.NewResponseController(info.w).SetReadDeadline(time.Time{})
	}
	// Extract next to the space so that the swap is a rename on one volume.
	tmp, err := os.MkdirTemp(filepath.Dir(sd.Dir), "."+space+".import-")
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "create the staging directory: %v", err)
	}
	defer os.RemoveAll(tmp) // gone already after a successful swap
	stats, err := ExtractTarGz(r.Body, tmp, h.d.ImportLimits)
	if err != nil {
		return nil, err
	}
	replaced, err := h.d.Import(context.WithoutCancel(ctx), space, tmp, force)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, api.Errorf(api.CodeInternal, "import into space %s failed, the space is unchanged: %v", space, err)
	}
	h.log.Info("admin import", "space", space, "files", stats.Files, "bytes", stats.Bytes, "force", force, "replaced", replaced, "admin", c.admin, "remote", c.source)
	return api.AdminImportResponse{Space: space, Files: stats.Files, Bytes: stats.Bytes, Replaced: replaced}, nil
}
