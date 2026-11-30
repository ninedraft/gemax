package gemax_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ninedraft/gemax/gemax"
	"github.com/ninedraft/gemax/gemax/status"
	"github.com/ninedraft/gemax/vend/tailscale.com/net/memnet"
)

func TestServe_HandshakeDeadline(test *testing.T) {
	test.Parallel()

	listener, server := setupEchoServer(test)
	defer func() { _ = listener.Close() }()
	server.ConnReadTimeout = time.Second
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()

	tlsListener := tls.NewListener(listener, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{serverCert},
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			handshakeDeadline, ok := hello.Context().Deadline()
			if !ok || !handshakeDeadline.Before(deadline) {
				test.Error("TLS handshake must use the shorter connection timeout")
			}
			return nil, nil
		},
	})
	runTask(test, func() { _ = server.Serve(ctx, tlsListener) })
	conn, err := listener.Dial(ctx, "tcp", test.Name())
	if err != nil {
		test.Fatal(err)
	}
	client := tls.Client(conn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		//nolint:gosec // The in-memory server uses the test certificate.
		InsecureSkipVerify: true,
	})
	defer func() { _ = client.Close() }()
	if err := client.SetDeadline(deadline); err != nil {
		test.Fatal(err)
	}
	if _, err := io.WriteString(client, "gemini://example.com/\r\n"); err != nil {
		test.Fatal(err)
	}
	expectResponse(test, client, "20 text/gemini\r\ngemini://example.com/")
}

func TestServe_ConnectionLimit(test *testing.T) {
	test.Parallel()

	synctest.Test(test, func(test *testing.T) {
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		listener, server := setupServer(test, func(context.Context, gemax.ResponseWriter, gemax.IncomingRequest) {
			<-release
		})
		defer func() { _ = listener.Close() }()
		server.MaxConnections = 1
		ctx := test.Context()
		runTask(test, func() { _ = server.Serve(ctx, listener) })

		first, err := listener.Dial(ctx, "tcp", test.Name())
		if err != nil {
			test.Fatal(err)
		}
		defer func() { _ = first.Close() }()
		if _, err := io.WriteString(first, "gemini://example.com/\r\n"); err != nil {
			test.Fatal(err)
		}

		accepted := make(chan error, 1)
		go func() {
			second, err := listener.Dial(ctx, "tcp", test.Name())
			if err == nil {
				_ = second.Close()
			}
			accepted <- err
		}()
		synctest.Wait()
		select {
		case err := <-accepted:
			test.Fatalf("second dial completed while the first connection was active, error %v", err)
		default:
		}

		unblock()
		select {
		case err := <-accepted:
			if err != nil {
				test.Fatal(err)
			}
		case <-time.After(time.Second):
			test.Fatal("second connection was not admitted after the first finished")
		}
	})
}

func TestServe_ErrorResponseDeadline(test *testing.T) {
	test.Parallel()

	listener, server := setupEchoServer(test)
	defer func() { _ = listener.Close() }()
	server.Hosts = []string{"example.com"}
	listener.NewConn = func(_, addr string, maxBuf int) (memnet.Conn, memnet.Conn) {
		client, conn := memnet.NewConn(addr, maxBuf)
		return client, &writeDeadlineConn{Conn: conn}
	}
	ctx := test.Context()
	runTask(test, func() { _ = server.Serve(ctx, listener) })

	badRequest := dialAndWrite(test, ctx, listener, "%s\r\n", "invalid URL")
	expectResponse(test, strings.NewReader(badRequest), "59 "+status.Text(status.BadRequest)+"\r\n")
	unknownHost := dialAndWrite(test, ctx, listener, "gemini://another.com/\r\n")
	expectResponse(test, strings.NewReader(unknownHost), "50 host not found\r\n")
}

type writeDeadlineConn struct {
	memnet.Conn
	deadline time.Time
}

func (conn *writeDeadlineConn) SetWriteDeadline(deadline time.Time) error {
	conn.deadline = deadline
	return conn.Conn.SetWriteDeadline(deadline)
}

func (conn *writeDeadlineConn) Write(data []byte) (int, error) {
	if conn.deadline.IsZero() {
		return 0, errors.New("missing write deadline")
	}
	return conn.Conn.Write(data)
}
