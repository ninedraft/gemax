package gemax_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ninedraft/gemax/gemax"
	"github.com/ninedraft/gemax/gemax/internal/testaddr"
	"github.com/ninedraft/gemax/gemax/status"

	"github.com/ninedraft/gemax/vend/tailscale.com/net/memnet"
)

func TestServerRecovery_HandlerPanic_ClosesConnectionWithoutResponse(test *testing.T) {
	test.Parallel()

	var listener, server = setupServer(test,
		func(context.Context, gemax.ResponseWriter, gemax.IncomingRequest) {
			panic("boom")
		},
	)
	server.Hosts = []string{"example.com"}

	panicLogged := make(chan struct{}, 1)
	server.Logf = func(format string, args ...any) {
		var msg = strings.ToLower(fmt.Sprintf(format, args...))
		if !strings.Contains(msg, "panic") {
			return
		}
		select {
		case panicLogged <- struct{}{}:
		default:
		}
	}

	var ctx = test.Context()
	runTask(test, func() {
		var errServe = server.Serve(ctx, listener)
		switch {
		case errServe == nil, errors.Is(errServe, net.ErrClosed):
			return
		default:
			test.Logf("test server: Serve: %v", errServe)
		}
	})
	test.Cleanup(func() { _ = listener.Close() })

	var data, errRead = dialAndWriteRaw(test, ctx, listener, "gemini://example.com/panic\r\n")
	if !errors.Is(errRead, io.EOF) {
		test.Fatalf("expected EOF from closed connection, got %v", errRead)
	}
	if len(data) != 0 {
		test.Fatalf("expected empty response, got %q", data)
	}

	select {
	case <-panicLogged:
	case <-time.After(time.Second):
		test.Fatalf("expected panic marker in logs within %s", time.Second)
	}
}

func TestServerRecovery_HandlerPanic_ServerKeepsServing(test *testing.T) {
	test.Parallel()

	var listener, server = setupServer(test,
		func(_ context.Context, rw gemax.ResponseWriter, req gemax.IncomingRequest) {
			if req.URL().Path == "/panic" {
				panic("boom")
			}

			rw.WriteStatus(status.Success, gemax.MIMEGemtext)
			_, _ = io.WriteString(rw, "ok")
		},
	)
	server.Hosts = []string{"example.com"}

	var ctx = test.Context()
	runTask(test, func() {
		var errServe = server.Serve(ctx, listener)
		switch {
		case errServe == nil, errors.Is(errServe, net.ErrClosed):
			return
		default:
			test.Logf("test server: Serve: %v", errServe)
		}
	})
	test.Cleanup(func() { _ = listener.Close() })

	var panicResp, errPanicRead = dialAndWriteRaw(test, ctx, listener, "gemini://example.com/panic\r\n")
	if !errors.Is(errPanicRead, io.EOF) {
		test.Fatalf("panic request: expected EOF from closed connection, got %v", errPanicRead)
	}
	if len(panicResp) != 0 {
		test.Fatalf("panic request: expected empty response, got %q", panicResp)
	}

	var okResp, errOKRead = dialAndWriteRaw(test, ctx, listener, "gemini://example.com/ok\r\n")
	if !errors.Is(errOKRead, io.EOF) {
		test.Fatalf("ok request: expected EOF, got %v", errOKRead)
	}

	expectResponse(test, bytes.NewReader(okResp), "20 text/gemini\r\nok")
}

func TestServerRecovery_HandlerPanic_AfterWriterClosed_ServerKeepsServing(test *testing.T) {
	test.Parallel()

	var listener, server = setupServer(test,
		func(_ context.Context, rw gemax.ResponseWriter, req gemax.IncomingRequest) {
			if req.URL().Path == "/panic" {
				rw.WriteStatus(status.PermanentFailure, "panic test")
				panic("boom after close")
			}

			rw.WriteStatus(status.Success, gemax.MIMEGemtext)
			_, _ = io.WriteString(rw, "ok")
		},
	)
	server.Hosts = []string{"example.com"}

	var ctx = test.Context()
	runTask(test, func() {
		var errServe = server.Serve(ctx, listener)
		switch {
		case errServe == nil, errors.Is(errServe, net.ErrClosed):
			return
		default:
			test.Logf("test server: Serve: %v", errServe)
		}
	})
	test.Cleanup(func() { _ = listener.Close() })

	var panicResp, errPanicRead = dialAndWriteRaw(test, ctx, listener, "gemini://example.com/panic\r\n")
	if !errors.Is(errPanicRead, io.EOF) {
		test.Fatalf("panic request: expected EOF, got %v", errPanicRead)
	}
	expectResponse(test, bytes.NewReader(panicResp), "50 panic test\r\n")

	var okResp, errOKRead = dialAndWriteRaw(test, ctx, listener, "gemini://example.com/ok\r\n")
	if !errors.Is(errOKRead, io.EOF) {
		test.Fatalf("ok request: expected EOF, got %v", errOKRead)
	}
	expectResponse(test, bytes.NewReader(okResp), "20 text/gemini\r\nok")
}

func TestServerSuccess(test *testing.T) {
	var listener, server = setupEchoServer(test)
	server.Hosts = []string{"example.com"}
	defer func() { _ = listener.Close() }()
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	runTask(test, func() {
		var err = server.Serve(ctx, listener)
		if err != nil {
			test.Logf("test server: Serve: %v", err)
		}
	})

	var resp = dialAndWrite(test, ctx, listener, "gemini://example.com/path\r\n")

	expectResponse(test, strings.NewReader(resp), "20 text/gemini\r\ngemini://example.com/path")
}

func TestServerBadRequest(test *testing.T) {
	var listener, server = setupEchoServer(test)
	logged := make(chan string, 1)
	server.Logf = func(format string, args ...any) {
		logged <- fmt.Sprintf(format, args...)
	}
	defer func() { _ = listener.Close() }()
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	runTask(test, func() {
		var err = server.Serve(ctx, listener)
		if err != nil {
			test.Logf("test server: Serve: %v", err)
		}
	})

	const query = "example-input"
	var resp = dialAndWrite(test, ctx, listener, "invalid URL?%s\r\n", query)

	expectResponse(test, strings.NewReader(resp), "59 "+status.Text(status.BadRequest)+"\r\n")
	select {
	case record := <-logged:
		if !strings.Contains(record, "bad request") || strings.Contains(record, query) {
			test.Errorf("expected a bad-request log without the query, got %q", record)
		}
	default:
		test.Error("missing bad-request log")
	}
}

func TestServerInvalidHost(test *testing.T) {
	test.Parallel()
	var listener, server = setupEchoServer(test)
	server.Hosts = []string{"example.com"}
	defer func() { _ = listener.Close() }()
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	runTask(test, func() {
		var err = server.Serve(ctx, listener)
		if err != nil {
			test.Logf("test server: Serve: %v", err)
		}
	})

	var resp = dialAndWrite(test, ctx, listener, "gemini://another.com/path\r\n")

	expectResponse(test, strings.NewReader(resp), "50 host not found\r\n")
}

func TestServerCancelListen(test *testing.T) {
	test.Parallel()
	var server = &gemax.Server{
		Addr: testaddr.Addr(),
		Logf: test.Logf,
		Handler: func(_ context.Context, rw gemax.ResponseWriter, _ gemax.IncomingRequest) {
			_, _ = io.WriteString(rw, "example text")
		},
	}
	test.Logf("loading test certs")
	var cert, errCert = tls.LoadX509KeyPair("testdata/cert.pem", "testdata/key.pem")
	if errCert != nil {
		test.Fatal(errCert)
	}
	var cfg = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	test.Logf("starting test server")
	test.Logf("test server: listening on %q", server.Addr)

	time.AfterFunc(100*time.Millisecond, cancel)
	var err = server.ListenAndServe(ctx, cfg)
	if !errors.Is(err, net.ErrClosed) {
		test.Errorf("unexpected error %v, while %q is expected", err, net.ErrClosed)
	}
}

func TestListenAndServe(test *testing.T) {
	test.Parallel()
	var server = &gemax.Server{
		Addr: "localhost:40423",
		Logf: test.Logf,
		Handler: func(_ context.Context, rw gemax.ResponseWriter, _ gemax.IncomingRequest) {
			_, _ = io.WriteString(rw, "example text")
		},
	}
	test.Logf("loading test certs")
	var cert, errCert = tls.LoadX509KeyPair("testdata/cert.pem", "testdata/key.pem")
	if errCert != nil {
		test.Fatal(errCert)
	}
	var cfg = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	test.Logf("starting test server")
	go func() {
		test.Logf("test server: listening on %q", server.Addr)
		var err = server.ListenAndServe(ctx, cfg)
		if err != nil {
			test.Logf("test server: Serve: %v", err)
		}
	}()
	time.Sleep(time.Second)
	var client = &gemax.Client{}
	var resp, errFetch = client.Fetch(ctx, "gemini://"+server.Addr)
	if errFetch != nil {
		test.Error("fetching: ", errFetch)
		return
	}
	defer func() { _ = resp.Close() }()

	expectResponse(test, resp, "example text")
	var data, errRead = io.ReadAll(resp)
	test.Logf("%s / %v", data, errRead)
}

func TestLimitedListen(test *testing.T) {
	test.Parallel()
	var trigger = make(chan struct{})
	var counter atomic.Int64

	var server = &gemax.Server{
		Addr:           testaddr.Addr(),
		Logf:           test.Logf,
		MaxConnections: 2,
		Handler: func(_ context.Context, rw gemax.ResponseWriter, _ gemax.IncomingRequest) {
			counter.Add(1)
			<-trigger
			_, _ = io.WriteString(rw, "example text")
		},
	}
	test.Logf("loading test certs")
	var cert, errCert = tls.LoadX509KeyPair("testdata/cert.pem", "testdata/key.pem")
	if errCert != nil {
		test.Fatal(errCert)
	}
	var cfg = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	test.Logf("starting test server")

	var wg = sync.WaitGroup{}
	defer wg.Wait()

	wg.Go(func() {
		test.Logf("test server: listening on %q", server.Addr)
		var err = server.ListenAndServe(ctx, cfg)
		switch {
		case err == nil, errors.Is(err, net.ErrClosed):
			return
		default:
			test.Errorf("test server: listening: %v", err)
		}
	})
	time.Sleep(time.Second)

	var client = &gemax.Client{}

	wg.Add(2 * server.MaxConnections)
	for i := 0; i < 2*server.MaxConnections; i++ {
		go func() {
			defer wg.Done()
			var resp, errFetch = client.Fetch(ctx, "gemini://"+server.Addr)
			switch {
			case errFetch == nil:
				// pass
			case errors.Is(errFetch, context.Canceled):
				return
			default:
				test.Error("fetching: ", errFetch)
				return
			}
			defer func() { _ = resp.Close() }()
			expectResponse(test, resp, "example text")
			var data, errRead = io.ReadAll(resp)
			test.Logf("%s / %v", data, errRead)
		}()
	}

	time.Sleep(time.Second)
	if counter.Load() > int64(server.MaxConnections) {
		test.Errorf("number of simultaneous connections must not exceed %d", server.MaxConnections)
	}
	cancel()
	close(trigger)
}

func TestListenAndServe_SNIAndResponse(test *testing.T) {
	test.Parallel()

	var (
		sniName = "example.com"
		sniSeen = make(chan string, 1)
		done    = make(chan error, 1)
	)

	var server = gemax.Server{
		Addr:  testaddr.Addr(),
		Logf:  test.Logf,
		Hosts: []string{sniName},
		Handler: func(_ context.Context, rw gemax.ResponseWriter, _ gemax.IncomingRequest) {
			_, _ = io.WriteString(rw, "ok")
		},
	}

	var ctx, cancel = context.WithCancel(test.Context())
	test.Cleanup(cancel)

	go func() {
		done <- server.ListenAndServe(ctx, &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{serverCert},
			GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
				select {
				case sniSeen <- info.ServerName:
				default:
				}
				return nil, nil
			},
		})
	}()

	test.Cleanup(func() {
		select {
		case errServe := <-done:
			switch {
			case errServe == nil, errors.Is(errServe, net.ErrClosed):
				return
			default:
				test.Logf("test server: ListenAndServe: %v", errServe)
			}
		case <-time.After(time.Second):
			test.Log("test server: ListenAndServe goroutine did not finish within timeout")
		}
	})

	var conn *tls.Conn
	var errDial error
	var clientCfg = &tls.Config{
		ServerName: sniName,
		//nolint:gosec // G402 - it's ok to skip verification for gemini server tests
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
	}
	for i := range 20 {
		conn, errDial = tls.Dial("tcp", server.Addr, clientCfg)
		if errDial == nil {
			break
		}

		if i == 19 {
			test.Fatalf("server is not started: %v", errDial)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer func() { _ = conn.Close() }()

	select {
	case gotSNI := <-sniSeen:
		assertEq(test, gotSNI, sniName, "unexpected SNI value")
	case <-time.After(time.Second):
		test.Fatal("did not capture SNI from client hello")
	}

	_, _ = fmt.Fprintf(conn, "gemini://%s/\r\n", sniName)
	var response, errRead = io.ReadAll(conn)
	if errors.Is(errRead, io.ErrUnexpectedEOF) {
		test.Fatalf("expected graceful TLS close, got unexpected EOF: %v", errRead)
	}
	if errRead != nil {
		test.Fatalf("reading server response: %v", errRead)
	}
	assertEq(test, string(response), "20 text/gemini\r\nok", "unexpected server response")
}

func TestServer_NonSuccessStatusCodes_HeaderOnly(test *testing.T) {
	test.Parallel()

	type statusCase struct {
		path string
		code status.Code
		meta string
	}

	var cases = []statusCase{
		{path: "/input", code: status.Input, meta: "enter query"},
		{path: "/input-sensitive", code: status.InputSensitive, meta: "enter password"},
		{path: "/redirect", code: status.Redirect, meta: "/new-place"},
		{path: "/temp", code: status.TemporaryFailure, meta: "temporary issue"},
		{path: "/cgi", code: status.CGIError, meta: "cgi failed"},
		{path: "/proxy", code: status.ProxyError, meta: "proxy failed"},
		{path: "/slow-down", code: status.SlowDown, meta: "5"},
		{path: "/gone", code: status.Gone, meta: "resource removed"},
		{path: "/proxy-refused", code: status.ProxyRequestRefused, meta: "proxy denied"},
		{path: "/cert-required", code: status.ClientCertificateRequired, meta: "need cert"},
		{path: "/cert-not-authorized", code: status.CertificateNotAuthorized, meta: "cert denied"},
		{path: "/cert-not-valid", code: status.ClientCertificateNotValid, meta: "cert invalid"},
	}

	var byPath = make(map[string]statusCase, len(cases))
	for _, statusCase := range cases {
		byPath[statusCase.path] = statusCase
	}

	var listener, server = setupServer(test,
		func(_ context.Context, rw gemax.ResponseWriter, req gemax.IncomingRequest) {
			statusCase, ok := byPath[req.URL().Path]
			if !ok {
				rw.WriteStatus(status.BadRequest, "unexpected path")
				return
			}

			rw.WriteStatus(statusCase.code, statusCase.meta)
			_, _ = io.WriteString(rw, "must-not-be-written")
		},
	)
	server.Hosts = []string{"example.com"}

	var ctx = test.Context()
	runTask(test, func() {
		var errServe = server.Serve(ctx, listener)
		switch {
		case errServe == nil, errors.Is(errServe, net.ErrClosed):
			return
		default:
			test.Logf("test server: Serve: %v", errServe)
		}
	})
	test.Cleanup(func() { _ = listener.Close() })

	for _, statusCase := range cases {
		var requestLine = fmt.Sprintf("gemini://example.com%s\r\n", statusCase.path)
		var rawResponse, errRead = dialAndWriteRaw(test, ctx, listener, "%s", requestLine)
		if !errors.Is(errRead, io.EOF) {
			test.Fatalf("%s: expected EOF, got %v", statusCase.path, errRead)
		}

		var want = fmt.Sprintf("%d %s\r\n", statusCase.code, statusCase.meta)
		if string(rawResponse) != want {
			test.Fatalf("%s: expected %q, got %q", statusCase.path, want, rawResponse)
		}
	}
}

// emulates michael-lazar/gemini-diagnostics localhost $PORT --checks='URLDotEscape'
func TestURLDotEscape(test *testing.T) {
	var listener, server = setupEchoServer(test)
	server.Hosts = []string{"example.com"}
	defer func() { _ = listener.Close() }()
	var ctx, cancel = context.WithCancel(context.Background())
	test.Cleanup(cancel)
	runTask(test, func() {
		var err = server.Serve(ctx, listener)
		if err != nil {
			test.Logf("test server: Serve: %v", err)
		}
	})

	var resp = dialAndWrite(test, ctx, listener, "gemini://example.com/./\r\n")

	expectResponse(test, strings.NewReader(resp), "59 59 BAD REQUEST\r\n")
}

// emulates michael-lazar/gemini-diagnostics localhost 9999 --checks='PageNotFound'
func TestPageNotFound(test *testing.T) {
	test.Run("helper", func(test *testing.T) {
		var listener, server = setupServer(test,
			func(_ context.Context, rw gemax.ResponseWriter, req gemax.IncomingRequest) {
				gemax.NotFound(rw, req)
			})
		server.Hosts = []string{"example.com"}
		defer func() { _ = listener.Close() }()
		var ctx, cancel = context.WithCancel(context.Background())
		test.Cleanup(cancel)
		runTask(test, func() {
			var err = server.Serve(ctx, listener)
			if err != nil {
				test.Logf("test server: Serve: %v", err)
			}
		})

		var resp = dialAndWrite(test, ctx, listener, "gemini://example.com/notexist\r\n")

		expectResponse(test, strings.NewReader(resp), "51 gemini://example.com/notexist is not found\r\n")
	})

	test.Run("custom", func(test *testing.T) {
		test.Log("meta must not interfere with response body")
		var listener, server = setupServer(test,
			func(_ context.Context, rw gemax.ResponseWriter, _ gemax.IncomingRequest) {
				rw.WriteStatus(status.NotFound, "page is not found\r\ndotdot")
			})
		server.Hosts = []string{"example.com"}
		defer func() { _ = listener.Close() }()
		var ctx, cancel = context.WithCancel(context.Background())
		test.Cleanup(cancel)
		runTask(test, func() {
			var err = server.Serve(ctx, listener)
			if err != nil {
				test.Logf("test server: Serve: %v", err)
			}
		})

		var resp = dialAndWrite(test, ctx, listener, "gemini://example.com/notexist\r\n")

		expectResponse(test, strings.NewReader(resp), "51 page is not found\tdotdot\r\n")
	})
}

func TestServer_Identity(test *testing.T) {
	test.Parallel()
	test.Log(
		"Check that server fetches client certificates and passes them to the handler",
	)

	called := make(chan []*x509.Certificate)
	server := gemax.Server{
		Logf:  test.Logf,
		Addr:  testaddr.Addr(),
		Hosts: []string{"example.com"},
		Handler: func(_ context.Context, rw gemax.ResponseWriter, req gemax.IncomingRequest) {
			rw.WriteStatus(status.Success, "example text")
			called <- req.Certificates()
		},
	}

	ctx := context.Background()

	go func() {
		_ = server.ListenAndServe(ctx, &tls.Config{
			//nolint:gosec // G402 - it's ok to skip verification for gemini server
			InsecureSkipVerify: true,
			Certificates:       []tls.Certificate{serverCert},
			ClientAuth:         tls.RequireAnyClientCert,
		})
	}()

	cfg := &tls.Config{
		ServerName: "example.com",
		//nolint:gosec // G402 - it's ok to skip verification for gemini server
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{clientCert},
		VerifyConnection:   func(tls.ConnectionState) error { return nil },
		VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error {
			return nil
		},
	}

	var conn net.Conn

	// wait for server to start
	for i := 0; true; i++ {
		c, errDial := tls.Dial("tcp", server.Addr, cfg)

		switch {
		case i >= 20 && errDial != nil:
			test.Fatal("server is not started: %w", errDial)
		case errDial != nil:
			test.Log("server is not started yet, retrying...")
			continue
		}
		conn = c
		break
	}

	_, _ = fmt.Fprintf(conn, "gemini://example.com/\r\n")
	_ = conn.Close()

	gotCerts := <-called
	if len(gotCerts) != 1 {
		test.Fatalf("got %d certificates, want 1", len(gotCerts))
	}
	assertEq(test, gotCerts[0].Subject.CommonName, "client", "certificate CN")
}

func TestServer_Identity_Error(test *testing.T) {
	test.Parallel()
	test.Log(
		"Check that server handles bad handshake",
	)

	server := gemax.Server{
		Logf:  test.Logf,
		Addr:  testaddr.Addr(),
		Hosts: []string{"example.com"},
		Handler: func(context.Context, gemax.ResponseWriter, gemax.IncomingRequest) {
			test.Errorf("handler must not be called")
		},
	}

	ctx := context.Background()
	errTest := errors.New("test error")

	go func() {
		_ = server.ListenAndServe(ctx, &tls.Config{
			//nolint:gosec // G402 - it's ok to skip verification for gemini server
			InsecureSkipVerify: true,
			Certificates:       []tls.Certificate{serverCert},
			ClientAuth:         tls.RequireAnyClientCert,
			// Disable session resumption since custom peer verification is used.
			SessionTicketsDisabled: true,
			VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error {
				return errTest
			},
		})
	}()

	cfg := &tls.Config{
		ServerName: "example.com",
		//nolint:gosec // G402 - it's ok to skip verification for gemini server
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{clientCert},
		VerifyConnection:   func(tls.ConnectionState) error { return nil },
		VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error {
			return nil
		},
	}

	var conn net.Conn

	// wait for server to start
	for i := 0; true; i++ {
		c, errDial := tls.Dial("tcp", server.Addr, cfg)

		switch {
		case i >= 20 && errDial != nil:
			test.Fatal("server is not started: %w", errDial)
		case errDial != nil:
			test.Log("server is not started yet, retrying...")
			continue
		}
		conn = c
		_, _ = fmt.Fprintf(conn, "gemini://example.com/\r\n")
		_ = conn.Close()
		break
	}
}

func setupServer(t *testing.T, handler gemax.Handler) (*memnet.Listener, *gemax.Server) {
	t.Helper()
	var server = &gemax.Server{
		Logf:    t.Logf,
		Handler: handler,
	}
	var listener = memnet.Listen(t.Name())
	return listener, server
}

func setupEchoServer(t *testing.T) (*memnet.Listener, *gemax.Server) {
	t.Helper()
	return setupServer(t, func(_ context.Context, rw gemax.ResponseWriter, req gemax.IncomingRequest) {
		_, _ = rw.Write([]byte(req.URL().String()))
	})
}

func expectResponse(t *testing.T, got io.Reader, want string) {
	t.Helper()
	var data, err = io.ReadAll(got)
	if err != nil {
		t.Fatal("unexpected error while reading response: ", err)
	}
	if string(data) != want {
		t.Fatalf("expected %q, got %q", want, data)
	}
}

func runTask(t *testing.T, task func()) {
	var done = make(chan struct{})
	go func() {
		defer close(done)
		task()
	}()
	t.Cleanup(func() {
		<-done
	})
}

//nolint:unparam // it's ok for tests
func dialAndWrite(t *testing.T, ctx context.Context, dialer *memnet.Listener, format string, args ...any) string {
	t.Helper()

	t.Log("dialing in-memory network")
	conn, errDial := dialer.Dial(ctx, "tcp", t.Name())
	if errDial != nil {
		panic("dialin in-memory network: " + errDial.Error())
	}

	defer func() { _ = conn.Close() }()

	t.Log("writing to in-memory network")
	_, errWrite := fmt.Fprintf(conn, format, args...)
	if errWrite != nil {
		panic("writing to in-memory network: " + errWrite.Error())
	}

	var resp = &strings.Builder{}

	t.Log("reading from in-memory network")
	_, errRead := io.Copy(resp, conn)
	if errRead != nil {
		panic("reading from in-memory network: " + errRead.Error())
	}

	return resp.String()
}

//nolint:unparam // it's ok for tests
func dialAndWriteRaw(
	t *testing.T,
	ctx context.Context,
	dialer *memnet.Listener,
	format string, args ...any) ([]byte, error) {

	t.Helper()

	t.Log("dialing in-memory network (raw)")
	conn, errDial := dialer.Dial(ctx, "tcp", t.Name())
	if errDial != nil {
		return nil, fmt.Errorf("dialing in-memory network: %w", errDial)
	}
	defer func() { _ = conn.Close() }()

	t.Log("writing to in-memory network (raw)")
	_, errWrite := fmt.Fprintf(conn, format, args...)
	if errWrite != nil {
		return nil, fmt.Errorf("writing to in-memory network: %w", errWrite)
	}

	var raw bytes.Buffer
	var buf [512]byte
	for {
		n, errRead := conn.Read(buf[:])
		if n > 0 {
			_, _ = raw.Write(buf[:n])
		}
		if errRead != nil {
			return raw.Bytes(), errRead
		}
	}
}
