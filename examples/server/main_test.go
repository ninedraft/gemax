package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ninedraft/gemax/vend/tailscale.com/net/memnet"
)

func TestServeBlog_DiskRoot(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	public := filepath.Join(base, "public")
	if err := os.MkdirAll(filepath.Join(public, "posts"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"outside.gmi":               "# Outside fixture\n",
		"public/post.gmi":           "# Public post\n",
		"public/posts/index.gemini": "# Public index\n",
	} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"alias.gmi":       "post.gmi",
		"outside.gmi":     filepath.Join("..", "outside.gmi"),
		"posts/index.gmi": filepath.Join("..", "..", "outside.gmi"),
	} {
		if err := os.Symlink(target, filepath.Join(public, name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	listener := memnet.Listen(t.Name())
	done := make(chan error, 1)
	go func() { done <- serveBlog(ctx, listener, public) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve exit: %v", err)
		}
	})

	for path, want := range map[string]string{
		"/post.gmi":    "20 text/gemini\r\n# Public post\n",
		"/alias.gmi":   "20 text/gemini\r\n# Public post\n",
		"/outside.gmi": "41 \r\n",
		"/posts/":      "20 text/gemini\r\n# Public index\n",
	} {
		t.Run(path, func(t *testing.T) {
			conn, err := listener.Dial(ctx, "tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			deadline, _ := ctx.Deadline()
			if err := conn.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(conn, "gemini://localhost"+path+"\r\n"); err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(conn)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(data); got != want {
				t.Errorf("response = %q, want %q", got, want)
			}
		})
	}
}
