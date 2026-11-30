package gemax_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ninedraft/gemax/gemax"
	"github.com/ninedraft/gemax/gemax/status"
)

func TestFS(test *testing.T) {
	var fsys = fstest.MapFS{
		"gemax/index.gmi": {Data: []byte("# hello\n")},
		"map.gmi":         {Data: []byte("# hello\n")},
	}
	var fserve = gemax.FileSystem{
		FS:   fsys,
		Logf: test.Logf,
	}
	var ctx = context.Background()

	test.Run("", func(test *testing.T) {
		var rw = &responseWriter{}
		var req = &incomingRequest{
			remoteAddr: test.Name(),
		}
		req.url, _ = url.Parse("gemini://example.com")
		fserve.Serve(ctx, rw, req)
		if rw.status != status.Success {
			test.Errorf("expected %q, got %q", status.Success, rw.status)
		}
	})
}

func TestFS_ReadDirError_NilLogger_NoPanic(test *testing.T) {
	test.Parallel()

	var fserve = gemax.FileSystem{
		FS: readDirErrorFS{},
	}
	var rw = &responseWriter{}
	var req = &incomingRequest{
		remoteAddr: test.Name(),
	}
	req.url, _ = url.Parse("gemini://example.com/blog")

	var panicked bool
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		fserve.Serve(context.Background(), rw, req)
	}()

	if panicked {
		test.Fatal("Serve panicked with nil logger")
	}
	if rw.status != status.ServerUnavailable {
		test.Fatalf("expected %q, got %q", status.ServerUnavailable, rw.status)
	}
}

func TestFS_ServeDir_SanitizesEntryNames(test *testing.T) {
	test.Parallel()

	var entries = []string{
		"normal.gmi",
		"safe-name\n=> phishing-link",
		"with\rcr\tand space.gmi",
	}

	var fserve = gemax.FileSystem{
		FS: listingFS{entries: entries},
	}
	var rw = &responseWriter{}
	var req = &incomingRequest{
		remoteAddr: test.Name(),
	}
	req.url, _ = url.Parse("gemini://example.com/")

	fserve.Serve(test.Context(), rw, req)

	if rw.status != status.Success {
		test.Fatalf("expected %q, got %q", status.Success, rw.status)
	}

	var body = rw.b.String()
	if got, want := countGemtextLinks(body), len(entries); got != want {
		test.Fatalf("expected %d gemtext links, got %d; body:\n%s", want, got, body)
	}
	if strings.Contains(body, "\n=> phishing-link ") {
		test.Fatalf("unexpected injected line from file name; body:\n%s", body)
	}
	if !strings.Contains(body, "=> /safe-name%0A=%3E%20phishing-link safe-name => phishing-link\r\n") {
		test.Fatalf("expected encoded link and sanitized label for newline case; body:\n%s", body)
	}
	if !strings.Contains(body, "=> /with%0Dcr%09and%20space.gmi with cr and space.gmi\r\n") {
		test.Fatalf("expected encoded link and sanitized label for CR/TAB case; body:\n%s", body)
	}
}

func TestFS_ServeFile_Gemtext(test *testing.T) {
	test.Parallel()

	var wantBody = []byte("# hello from file\n")
	var fserve = gemax.FileSystem{
		FS: fstest.MapFS{
			"doc.gmi": {Data: wantBody},
		},
	}
	var rw = &responseWriter{}
	var req = &incomingRequest{remoteAddr: test.Name()}
	req.url, _ = url.Parse("gemini://example.com/doc.gmi")

	fserve.Serve(test.Context(), rw, req)

	if rw.status != status.Success {
		test.Fatalf("expected %q, got %q", status.Success, rw.status)
	}
	if rw.meta != gemax.MIMEGemtext {
		test.Fatalf("expected %q, got %q", gemax.MIMEGemtext, rw.meta)
	}
	if !bytes.Equal(rw.b.Bytes(), wantBody) {
		test.Fatalf("expected %q, got %q", wantBody, rw.b.Bytes())
	}
}

func TestFS_ServeFile_LogsSafePath(test *testing.T) {
	test.Parallel()

	const name = "tab\tname.gmi"
	const query = "example-input"
	var logs strings.Builder
	fserve := gemax.FileSystem{
		FS: fstest.MapFS{name: {Data: []byte("# example\n")}},
		Logf: func(format string, args ...any) {
			_, _ = fmt.Fprintf(&logs, format+"\n", args...)
		},
	}
	rw := &responseWriter{}
	req := &incomingRequest{url: &url.URL{
		Scheme:   "gemini",
		Host:     "example.com",
		Path:     "/" + name,
		RawQuery: query,
	}}
	fserve.Serve(test.Context(), rw, req)
	if rw.status != status.Success {
		test.Fatalf("expected %q, got %q", status.Success, rw.status)
	}
	records := logs.String()
	if strings.Contains(records, query) {
		test.Errorf("request query in logs: %q", records)
	}
	if strings.ContainsRune(records, '\t') || !strings.Contains(records, fmt.Sprintf("%q", name)) {
		test.Errorf("expected escaped path in logs, got %q", records)
	}
}

func TestFS_ServeFile_Binary(test *testing.T) {
	test.Parallel()

	var wantBody = []byte{0x00, 0x01, 0x02, 0x03}
	var fserve = gemax.FileSystem{
		FS: fstest.MapFS{
			"blob.bin": {Data: wantBody},
		},
	}
	var rw = &responseWriter{}
	var req = &incomingRequest{remoteAddr: test.Name()}
	req.url, _ = url.Parse("gemini://example.com/blob.bin")

	fserve.Serve(test.Context(), rw, req)

	if rw.status != status.Success {
		test.Fatalf("expected %q, got %q", status.Success, rw.status)
	}
	if rw.meta != "application/octet-stream" {
		test.Fatalf("expected %q, got %q", "application/octet-stream", rw.meta)
	}
	if !bytes.Equal(rw.b.Bytes(), wantBody) {
		test.Fatalf("expected %q, got %q", wantBody, rw.b.Bytes())
	}
}

func TestFS_ServeDir_IndexFiles(test *testing.T) {
	test.Parallel()

	type indexCase struct {
		name     string
		files    fstest.MapFS
		wantBody string
	}

	var cases = []indexCase{
		{
			name: "uses index.gmi",
			files: fstest.MapFS{
				"blog/index.gmi": {Data: []byte("# from index.gmi\n")},
				"blog/post.gmi":  {Data: []byte("# post\n")},
			},
			wantBody: "# from index.gmi\n",
		},
		{
			name: "uses index.gemini",
			files: fstest.MapFS{
				"blog/index.gemini": {Data: []byte("# from index.gemini\n")},
				"blog/post.gmi":     {Data: []byte("# post\n")},
			},
			wantBody: "# from index.gemini\n",
		},
		{
			name: "prefers index.gmi over index.gemini",
			files: fstest.MapFS{
				"blog/index.gmi":    {Data: []byte("# from preferred index.gmi\n")},
				"blog/index.gemini": {Data: []byte("# from fallback index.gemini\n")},
				"blog/post.gmi":     {Data: []byte("# post\n")},
			},
			wantBody: "# from preferred index.gmi\n",
		},
	}

	for _, indexCase := range cases {
		test.Run(indexCase.name, func(test *testing.T) {
			var fserve = gemax.FileSystem{FS: indexCase.files}
			var rw = &responseWriter{}
			var req = &incomingRequest{remoteAddr: test.Name()}
			req.url, _ = url.Parse("gemini://example.com/blog/")

			fserve.Serve(test.Context(), rw, req)

			if rw.status != status.Success {
				test.Fatalf("expected %q, got %q", status.Success, rw.status)
			}
			if rw.meta != gemax.MIMEGemtext {
				test.Fatalf("expected %q, got %q", gemax.MIMEGemtext, rw.meta)
			}
			if rw.b.String() != indexCase.wantBody {
				test.Fatalf("expected %q, got %q", indexCase.wantBody, rw.b.String())
			}
			if strings.Contains(rw.b.String(), "=> ") {
				test.Fatalf("did not expect generated listing links, got:\n%s", rw.b.String())
			}
		})
	}
}

func countGemtextLinks(body string) int {
	var count int
	var normalized = strings.ReplaceAll(body, "\r\n", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		if strings.HasPrefix(line, "=> ") {
			count++
		}
	}
	return count
}

type readDirErrorFS struct{}

func (fsys readDirErrorFS) Open(name string) (fs.File, error) {
	if name == "blog" {
		return &readDirErrorFile{}, nil
	}
	return nil, fs.ErrNotExist
}

type readDirErrorFile struct{}

func (file *readDirErrorFile) Stat() (fs.FileInfo, error) { return readDirErrorInfo{}, nil }
func (file *readDirErrorFile) Read([]byte) (int, error)   { return 0, io.EOF }
func (file *readDirErrorFile) Close() error               { return nil }
func (file *readDirErrorFile) ReadDir(int) ([]fs.DirEntry, error) {
	return nil, fs.ErrPermission
}

type readDirErrorInfo struct{}

func (info readDirErrorInfo) Name() string       { return "blog" }
func (info readDirErrorInfo) Size() int64        { return 0 }
func (info readDirErrorInfo) Mode() fs.FileMode  { return fs.ModeDir }
func (info readDirErrorInfo) ModTime() time.Time { return time.Time{} }
func (info readDirErrorInfo) IsDir() bool        { return true }
func (info readDirErrorInfo) Sys() any           { return nil }

type listingFS struct {
	entries []string
}

func (fsys listingFS) Open(name string) (fs.File, error) {
	if name == "." {
		return &listingDirFile{entries: fsys.entries}, nil
	}
	return nil, fs.ErrNotExist
}

func (fsys listingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." {
		return nil, fs.ErrNotExist
	}
	return toDirEntries(fsys.entries), nil
}

type listingDirFile struct {
	entries []string
}

func (file *listingDirFile) Stat() (fs.FileInfo, error) { return listingDirInfo{name: "."}, nil }
func (file *listingDirFile) Read([]byte) (int, error)   { return 0, io.EOF }
func (file *listingDirFile) Close() error               { return nil }
func (file *listingDirFile) ReadDir(int) ([]fs.DirEntry, error) {
	return toDirEntries(file.entries), nil
}

type listingDirInfo struct {
	name string
}

func (info listingDirInfo) Name() string       { return info.name }
func (info listingDirInfo) Size() int64        { return 0 }
func (info listingDirInfo) Mode() fs.FileMode  { return fs.ModeDir }
func (info listingDirInfo) ModTime() time.Time { return time.Time{} }
func (info listingDirInfo) IsDir() bool        { return true }
func (info listingDirInfo) Sys() any           { return nil }

type listingDirEntry struct {
	name string
}

func (entry listingDirEntry) Name() string      { return entry.name }
func (entry listingDirEntry) IsDir() bool       { return false }
func (entry listingDirEntry) Type() fs.FileMode { return 0 }
func (entry listingDirEntry) Info() (fs.FileInfo, error) {
	return listingFileInfo(entry), nil
}

type listingFileInfo struct {
	name string
}

func (info listingFileInfo) Name() string       { return info.name }
func (info listingFileInfo) Size() int64        { return 0 }
func (info listingFileInfo) Mode() fs.FileMode  { return 0 }
func (info listingFileInfo) ModTime() time.Time { return time.Time{} }
func (info listingFileInfo) IsDir() bool        { return false }
func (info listingFileInfo) Sys() any           { return nil }

func toDirEntries(names []string) []fs.DirEntry {
	var entries = make([]fs.DirEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, listingDirEntry{name: name})
	}
	return entries
}

type incomingRequest struct {
	url        *url.URL
	remoteAddr string
}

func (req *incomingRequest) RemoteAddr() string { return req.remoteAddr }

func (req *incomingRequest) URL() *url.URL { return req.url }

func (req *incomingRequest) Certificates() []*x509.Certificate {
	return nil
}

type responseWriter struct {
	status status.Code
	meta   string
	b      bytes.Buffer
}

func (rw *responseWriter) Write(data []byte) (int, error) {
	if rw.status == 0 {
		rw.status = status.Success
		rw.meta = gemax.MIMEGemtext
	}
	return rw.b.Write(data)
}

func (rw *responseWriter) WriteStatus(code status.Code, meta string) {
	if rw.status != 0 {
		return
	}
	rw.status = code
	rw.meta = meta
}

func (rw *responseWriter) Close() error {
	if rw.status == 0 {
		rw.status = status.Success
		rw.meta = gemax.MIMEGemtext
	}
	return nil
}
