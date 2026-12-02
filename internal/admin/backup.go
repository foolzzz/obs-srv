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
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// SpaceData is what a backup needs of a running space: its directory and a
// way to hold the space's write lock while a snapshot is taken.
type SpaceData struct {
	Dir      string
	WithLock func(ctx context.Context, fn func() error) error
	// Status reports whether the space is ready (and why not) and how many
	// notes its index holds. nil = unknown.
	Status func() (ready bool, why string, notes int)
}

// download is an endpoint result that is a file instead of JSON. The file is a
// temporary snapshot and is removed once it has been sent.
type download struct {
	path, name, contentType string
}

// snapshot makes the file under the space's write lock (no API write or
// external-change commit runs while it is produced) and returns it. The lock is
// released before the file is sent, so a slow client never blocks writers; what
// is sent is exactly the state at the moment of the snapshot.
func (h *handler) snapshot(ctx context.Context, space, suffix, ctype string, produce func(dir, dst string) error) (*download, error) {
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
	tmp, err := os.CreateTemp("", "obs-srv-snapshot-*")
	if err != nil {
		return nil, api.Errorf(api.CodeInternal, "create snapshot file: %v", err)
	}
	tmp.Close()
	name := tmp.Name()
	lock := sd.WithLock
	if lock == nil {
		lock = func(_ context.Context, fn func() error) error { return fn() }
	}
	// The snapshot is not tied to the client: a cancelled request must not
	// leave git or tar half way, and the lock is released when it is done.
	if err := lock(ctx, func() error { return produce(sd.Dir, name) }); err != nil {
		_ = os.Remove(name)
		var ae *api.Error
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, api.Errorf(api.CodeInternal, "snapshot of space %s failed: %v", space, err)
	}
	return &download{path: name, name: fmt.Sprintf("obs-srv-%s-%s%s", space, time.Now().UTC().Format("2006-01-02"), suffix), contentType: ctype}, nil
}

func (h *handler) backup(ctx context.Context, r *http.Request) (any, error) {
	space := r.URL.Query().Get("space")
	return h.snapshot(ctx, space, ".bundle", "application/octet-stream", func(dir, dst string) error {
		g := gitx.New(dir)
		if head, err := g.Head(ctx); err != nil {
			return err
		} else if head == "" {
			return api.Errorf(api.CodeConflict, "space %q has no commits yet, there is nothing to bundle", space)
		}
		_, err := g.Run(ctx, "bundle", "create", dst, "--all")
		return err
	})
}

func (h *handler) archive(ctx context.Context, r *http.Request) (any, error) {
	space := r.URL.Query().Get("space")
	return h.snapshot(ctx, space, ".tar.gz", "application/gzip", func(dir, dst string) error {
		return writeTarGz(dir, dst)
	})
}

// writeTarGz writes dir (hidden entries, .git and files git does not track
// included) as a tar.gz with paths relative to dir. Symbolic links are stored
// as links, never followed; sockets and devices are skipped.
func writeTarGz(dir, dst string) (err error) {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_TRUNC, 0o600)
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

// sendDownload streams the snapshot file and removes it.
func (h *handler) sendDownload(w http.ResponseWriter, d *download, info *reqInfo, admin, space string) {
	defer os.Remove(d.path)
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
	n, err := io.Copy(w, f)
	if err != nil {
		info.result = "error"
		h.log.Warn("admin download interrupted", "space", space, "admin", admin, "sent", n, "err", err.Error())
		return
	}
	h.log.Info("admin download", "op", info.op, "space", space, "bytes", n, "admin", admin)
}
