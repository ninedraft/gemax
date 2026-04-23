package gemax

import (
	"cmp"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"runtime/debug"
	"sync"
	"time"

	"github.com/ninedraft/gemax/gemax/status"
	"golang.org/x/net/netutil"
)

// DefaultMaxConnections default number of maximum connections.
const DefaultMaxConnections = 256

// Handler describes a gemini protocol handler.
type Handler func(ctx context.Context, rw ResponseWriter, req IncomingRequest)

// Server is gemini protocol server.
type Server struct {
	Addr string
	// Hosts expected by server.
	// If empty, then every host will be valid.
	Hosts       []string
	Handler     Handler
	ConnContext func(ctx context.Context, conn net.Conn) context.Context
	Logf        func(format string, args ...any)

	// Maximum number of simultaneous connections served by Server.
	//	0 - DefaultMaxConnections
	//	<0 - no limitation
	MaxConnections int

	ConnReadTimeout, ConnWriteTimeout time.Duration

	mu        sync.RWMutex
	conns     map[*connTrack]struct{}
	listeners map[net.Listener]struct{}

	once  sync.Once
	hosts map[string]struct{}
}

func (server *Server) init() {
	server.once.Do(func() {
		server.conns = map[*connTrack]struct{}{}
		server.listeners = map[net.Listener]struct{}{}
		server.buildHosts()
	})
}

// ListenAndServe starts a TLS gemini server at specified server.
// It will block until context is canceled.
// It respects the MaxConnections setting.
// It will await all running handlers to end.
func (server *Server) ListenAndServe(ctx context.Context, tlsCfg *tls.Config) error {
	server.init()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var lc = net.ListenConfig{}

	var tcpListener, errListener = lc.Listen(ctx, "tcp", server.Addr)
	if errListener != nil {
		return fmt.Errorf("creating listener: %w", errListener)
	}

	if n := server.maxConnections(); n >= 0 {
		var limited = netutil.LimitListener(tcpListener, n)
		server.addListener(limited)
		tcpListener = limited
	}

	var listener = tls.NewListener(tcpListener, tlsCfg)
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	server.addListener(listener)
	defer ignoreErr(listener.Close)
	return server.Serve(ctx, listener)
}

// Serve starts server on provided listener. Provided context will be passed to handlers.
// Serve will await all running handlers to end.
func (server *Server) Serve(ctx context.Context, listener net.Listener) error {
	server.init()
	server.addListener(listener)
	var wg sync.WaitGroup
	for {
		var conn, errAccept = listener.Accept()
		if errAccept != nil {
			wg.Wait()
			return fmt.Errorf("gemini server: %w", errAccept)
		}
		var track = server.addConn(conn)
		wg.Go(func() {
			defer server.removeTrack(track)

			if err := handshake(ctx, conn); err != nil {
				ignoreErr(conn.Close)
				server.logf("WARN: handshake with %q failed: %v", conn.RemoteAddr(), err)
				return
			}

			server.handle(ctx, conn)
		})
	}
}

func (server *Server) maxConnections() int {
	switch {
	case server.MaxConnections > 0:
		return server.MaxConnections
	case server.MaxConnections == 0:
		return DefaultMaxConnections
	default:
		return -1
	}
}

// Stop gracefully shuts down the server: closes all connections.
func (server *Server) Stop() {
	server.closeAll()
}

func (server *Server) closeAll() {
	server.mu.RLock()
	defer server.mu.RUnlock()
	for conn := range server.conns {
		_ = conn.c.Close()
	}
	for listener := range server.listeners {
		_ = listener.Close()
	}
}

func ctxDeadline(ctx context.Context, timeout time.Duration) time.Time {
	var deadline, deadlineOK = ctx.Deadline()
	if deadlineOK {
		return deadline
	}

	timeout = cmp.Or(timeout, time.Second)

	return time.Now().Add(timeout)
}

func (server *Server) connSetReadDeadline(ctx context.Context, conn net.Conn) {
	deadline := ctxDeadline(ctx, server.ConnReadTimeout)
	_ = conn.SetReadDeadline(deadline)
}

func (server *Server) connSetWriteDeadline(ctx context.Context, conn net.Conn) {
	deadline := ctxDeadline(ctx, server.ConnWriteTimeout)
	_ = conn.SetWriteDeadline(deadline)
}

func (server *Server) handle(ctx context.Context, conn net.Conn) {
	defer ignoreErr(conn.Close)
	if server.ConnContext != nil {
		ctx = server.ConnContext(ctx, conn)
	}

	var rw = newResponseWriter(conn)
	defer func() {
		if !rw.isClosed {
			_ = rw.Close()
		}
	}()

	server.connSetReadDeadline(ctx, conn)
	var req, errParseReq = ParseIncomingRequest(conn, conn.RemoteAddr().String())
	if errParseReq != nil {
		const code = status.BadRequest
		server.logf("WARN: bad request: remote_addr=%s, code=%s: %v", conn.RemoteAddr(), code, errParseReq)
		rw.WriteStatus(code, status.Text(code))
		return
	}
	if !server.validHost(req.URL()) {
		server.logf("WARN: bad request: unknown host %q", req.URL().Host)
		rw.WriteStatus(status.PermanentFailure, "host not found")
		return
	}

	isPanicked := true
	defer func() {
		if !isPanicked {
			return
		}

		_ = rw.close()
		stack := debug.Stack()
		recovered := recover()

		server.logf("ERRO: recovered panic: %v\n%s", recovered, stack)
	}()

	server.connSetWriteDeadline(ctx, conn)
	server.Handler(ctx, rw, req)

	isPanicked = false
}

func ignoreErr(fn func() error) {
	_ = fn()
}

func (server *Server) addConn(conn net.Conn) *connTrack {
	server.mu.Lock()
	defer server.mu.Unlock()
	var track = &connTrack{c: conn}
	server.conns[track] = struct{}{}
	return track
}

func (server *Server) addListener(listener net.Listener) {
	server.mu.Lock()
	defer server.mu.Unlock()
	server.listeners[listener] = struct{}{}
}

func (server *Server) removeTrack(track *connTrack) {
	server.mu.Lock()
	defer server.mu.Unlock()
	delete(server.conns, track)
}

type connTrack struct {
	c net.Conn
}

func (server *Server) logf(format string, args ...any) {
	if server.Logf != nil {
		server.Logf(format, args...)
	}
}

func (server *Server) validHost(u *url.URL) bool {
	if u.Host == "" {
		return false
	}
	if len(server.hosts) == 0 {
		return true
	}
	var host = u.Host
	var hostname = u.Hostname()
	var _, hostOk = server.hosts[host]
	var _, hostnameOk = server.hosts[hostname]
	return hostOk || hostnameOk
}

func (server *Server) buildHosts() {
	if server.hosts == nil {
		server.hosts = make(map[string]struct{}, len(server.Hosts))
	}
	for _, host := range server.Hosts {
		server.hosts[host] = struct{}{}
	}
}

func handshake(ctx context.Context, conn net.Conn) error {
	if c, ok := conn.(*tls.Conn); ok {
		return c.HandshakeContext(ctx)
	}

	return nil
}
