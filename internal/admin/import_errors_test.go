package admin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"syscall"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Mistakes in the upload are the client's (400, 413); failures of the server's
// own disk are not, whatever kind of errno they carry.
func TestUploadErrorClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code api.ErrorCode // "" = an ordinary error (internal)
	}{
		{"name too long", &errorsWrap{syscall.ENAMETOOLONG}, api.CodeBadRequest},
		{"file where a directory must go", &errorsWrap{syscall.ENOTDIR}, api.CodeBadRequest},
		{"truncated", io.ErrUnexpectedEOF, api.CodeBadRequest},
		{"upload cut off", &bodyError{context.Canceled}, api.CodeBadRequest},
		{"upload connection reset", &bodyError{syscall.ECONNRESET}, api.CodeBadRequest},
		{"upload too large", &bodyError{&http.MaxBytesError{Limit: 10}}, api.CodeTooLarge},
		{"disk full", &errorsWrap{syscall.ENOSPC}, ""},
		{"disk error", &errorsWrap{syscall.EIO}, ""},
		{"no permission", &errorsWrap{syscall.EACCES}, ""},
		{"read-only file system", &errorsWrap{syscall.EROFS}, ""},
		{"a timeout errno from the disk side", &errorsWrap{syscall.ETIMEDOUT}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := uploadErr(tc.err, "x")
			var ae *api.Error
			isAPI := errors.As(got, &ae)
			switch {
			case tc.code == "" && isAPI:
				t.Errorf("a server-side failure was reported as a client error: %v", got)
			case tc.code != "" && (!isAPI || ae.Code != tc.code):
				t.Errorf("got %v, want code %s", got, tc.code)
			}
		})
	}
}

type errorsWrap struct{ error }

func (e *errorsWrap) Unwrap() error { return e.error }

// A read error of the upload itself, seen through the extractor, is a client
// error; the extractor marks it.
func TestExtractReportsAnInterruptedUploadAsAClientError(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "a.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: 100000})
	tw.Write(make([]byte, 5000))
	gz.Flush()
	r := io.MultiReader(bytes.NewReader(buf.Bytes()), &failingReader{syscall.ECONNRESET})
	_, err := ExtractTarGz(r, t.TempDir(), Limits{})
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Code != api.CodeBadRequest {
		t.Fatalf("err = %v", err)
	}
}

type failingReader struct{ err error }

func (f *failingReader) Read([]byte) (int, error) { return 0, f.err }
