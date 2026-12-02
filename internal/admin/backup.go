package admin

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// VaultData is what a backup needs of a running vault: its directory and a
// way to hold the vault's write lock while a snapshot is taken.
type VaultData struct {
	Dir      string
	WithLock func(ctx context.Context, fn func() error) error
	// Status reports whether the vault is ready (and why not) and how many
	// notes its index holds. nil = unknown.
	Status func() (ready bool, why string, notes int)
}

// writeStall is how long the client may take to accept one chunk before it is
// dropped (a variable so a test can shorten it).
var writeStall = 30 * time.Second

// download is an endpoint result that is a file instead of JSON. The file
// lives in a private temporary directory made for this call; remove deletes
// that directory and releases the per-vault slot, and must run on every path.
type download struct {
	path, name, contentType string
	dir                     string
	release                 func()
}

func (d *download) remove() {
	if d.dir != "" {
		_ = os.RemoveAll(d.dir)
	}
	if d.release != nil {
		d.release()
	}
}

const (
	snapshotPrefix  = "obs-srv-snapshot-"
	snapshotTimeout = 10 * time.Minute // producing the snapshot; the download is bounded by the client
	maxSnapshots    = 2                // concurrent backups and archives per vault
	writeChunk      = 256 << 10
	sweepAge        = time.Hour // leftovers older than this are removed at startup
)

// sweepSnapshots removes snapshot leftovers of earlier runs (a crash, a kill)
// from the temp directory. Only entries older than sweepAge go, so a second
// server sharing the directory keeps its in-flight snapshots.
func sweepSnapshots(log interface{ Warn(string, ...any) }) {
	ents, err := os.ReadDir(os.TempDir())
	if err != nil {
		return
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), snapshotPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < sweepAge {
			continue
		}
		if err := os.RemoveAll(filepath.Join(os.TempDir(), e.Name())); err != nil {
			log.Warn("could not remove a snapshot leftover", "name", e.Name(), "err", err.Error())
		}
	}
}

// acquire takes one of the per-vault snapshot slots; false means the vault
// already has maxSnapshots running.
func (h *handler) acquire(vault string) (release func(), ok bool) {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	if h.snaps[vault] >= maxSnapshots {
		return nil, false
	}
	h.snaps[vault]++
	var once sync.Once
	return func() {
		once.Do(func() {
			h.snapMu.Lock()
			h.snaps[vault]--
			h.snapMu.Unlock()
		})
	}, true
}

// snapshot makes the file under the vault's write lock (no API write or
// external-change commit runs while it is produced) and returns it. The lock is
// released before the file is sent, so a slow client never blocks writers; what
// is sent is exactly the state at the moment of the snapshot. Waiting for the
// lock follows the client, but once the snapshot starts it runs to the end (or
// to snapshotTimeout) whatever the client does, so git and tar are never killed
// half way.
func (h *handler) snapshot(ctx context.Context, vault, suffix, ctype string, produce func(ctx context.Context, dir, dst string) error) (*download, error) {
	if !api.ValidVaultName(vault) {
		return nil, badf("invalid vault name %q", vault)
	}
	var sd VaultData
	var ok bool
	if h.d.Vault != nil {
		sd, ok = h.d.Vault(vault)
	}
	if !ok {
		return nil, api.Errorf(api.CodeNotFound, "no vault %q", vault)
	}
	release, ok := h.acquire(vault)
	if !ok {
		return nil, api.Errorf(api.CodeRateLimited, "vault %q already has %d backups or archives running; try again when one has finished", vault, maxSnapshots)
	}
	// A symbolic-link vault directory (a hand-written dir:) is archived by what
	// it points at: WalkDir would not follow a link as its root.
	dir := sd.Dir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	tmpDir, err := os.MkdirTemp("", snapshotPrefix)
	if err != nil {
		release()
		return nil, api.Errorf(api.CodeInternal, "create the snapshot directory: %v", err)
	}
	d := &download{
		dir: tmpDir, path: filepath.Join(tmpDir, "data"), release: release, contentType: ctype,
		name: fmt.Sprintf("obs-srv-%s-%s%s", vault, time.Now().UTC().Format("2006-01-02"), suffix),
	}
	lock := sd.WithLock
	if lock == nil {
		lock = func(_ context.Context, fn func() error) error { return fn() }
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
	defer cancel()
	err = lock(ctx, func() error {
		if err := produce(pctx, dir, d.path); err != nil {
			return err
		}
		return os.Chmod(d.path, 0o600) // git writes a bundle with the umask's mode
	})
	if err != nil {
		d.remove()
		var ae *api.Error
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, api.Errorf(api.CodeInternal, "snapshot of vault %s failed: %v", vault, err)
	}
	return d, nil
}

func (h *handler) backup(ctx context.Context, r *http.Request) (any, error) {
	vault := r.URL.Query().Get("vault")
	return h.snapshot(ctx, vault, ".bundle", "application/octet-stream", func(ctx context.Context, dir, dst string) error {
		g := gitx.New(dir)
		if head, err := g.Head(ctx); err != nil {
			return err
		} else if head == "" {
			return api.Errorf(api.CodeConflict, "vault %q has no commits yet, there is nothing to bundle", vault)
		}
		_, err := g.Run(ctx, "bundle", "create", dst, "--all")
		return err
	})
}

func (h *handler) archive(ctx context.Context, r *http.Request) (any, error) {
	vault := r.URL.Query().Get("vault")
	return h.snapshot(ctx, vault, ".tar.gz", "application/gzip", func(_ context.Context, dir, dst string) error {
		return writeTarGz(dir, dst)
	})
}

// writeTarGz writes dir (hidden entries, .git and files git does not track
// included) as a tar.gz with paths relative to dir. Symbolic links are stored
// as links, never followed; sockets and devices are skipped.
func writeTarGz(dir, dst string) (err error) {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	root := filepath.Clean(dir)
	werr := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		if !mode.IsRegular() && !mode.IsDir() && mode&fs.ModeSymlink == 0 {
			return nil
		}
		link := ""
		if mode&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if mode.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !mode.IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.CopyN(tw, in, hdr.Size)
		return err
	})
	if werr != nil {
		return werr
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// audited records a successful read of a vault's data (a backup or an archive)
// in the config history, like a change, before any byte is sent: an admin
// credential can read every vault through these calls, so every read leaves a
// trace, and if the trace cannot be written the call fails and the snapshot is
// deleted.
func (h *handler) audited(op string, fn func(context.Context, *http.Request) (any, error)) endpoint {
	return func(ctx context.Context, r *http.Request, c call) (any, error) {
		resp, err := fn(ctx, r)
		if err != nil {
			return nil, err
		}
		d, ok := resp.(*download)
		if !ok {
			return resp, nil
		}
		vault := r.URL.Query().Get("vault")
		rctx := context.WithoutCancel(ctx)
		if err := h.d.Config.WithLock(func() error { return h.hist.RecordEvent(rctx, c.admin, op, vault, c.source) }); err != nil {
			d.remove()
			h.log.Error("admin audit record failed", "op", op, "vault", vault, "err", err.Error())
			return nil, api.Errorf(api.CodeInternal, "the audit record could not be written, nothing was sent: %v", err)
		}
		return d, nil
	}
}

// sendDownload streams the snapshot file and removes it. Each chunk has a
// write deadline: a reader that stalls is dropped and its files are removed.
func (h *handler) sendDownload(w http.ResponseWriter, d *download, info *reqInfo, admin, vault string) {
	defer d.remove()
	f, err := os.Open(d.path)
	if err != nil {
		info.result = string(api.CodeInternal)
		h.writeErr(w, api.Errorf(api.CodeInternal, "open snapshot: %v", err), 0)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		info.result = string(api.CodeInternal)
		h.writeErr(w, api.Errorf(api.CodeInternal, "stat snapshot: %v", err), 0)
		return
	}
	w.Header().Set("Content-Type", d.contentType)
	w.Header().Set("Content-Length", fmt.Sprint(st.Size()))
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(d.name, `"`, "")+`"`)
	rc := http.NewResponseController(info.w)
	var n int64
	buf := make([]byte, writeChunk)
	for {
		m, rerr := f.Read(buf)
		if m > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(writeStall))
			if _, werr := w.Write(buf[:m]); werr != nil {
				info.result = "error"
				h.log.Warn("admin download interrupted", "vault", vault, "admin", admin, "sent", n, "err", werr.Error())
				return
			}
			n += int64(m)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			info.result = "error"
			h.log.Warn("admin download failed", "vault", vault, "admin", admin, "sent", n, "err", rerr.Error())
			return
		}
	}
	_ = rc.SetWriteDeadline(time.Time{})
	h.log.Info("admin download", "op", info.op, "vault", vault, "bytes", n, "admin", admin)
}
