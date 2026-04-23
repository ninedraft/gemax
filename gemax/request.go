package gemax

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"strings"

	"slices"
)

const requestSuffix = "\r\n"

// MaxRequestSize is the maximum incoming request size in bytes.
const MaxRequestSize = int64(1024 + len(requestSuffix))

// IncomingRequest describes a server side request object.
type IncomingRequest interface {
	URL() *url.URL
	RemoteAddr() string
	// Certificates returns the TLS certificates provided by the client.
	Certificates() []*x509.Certificate
}

var (
	errDotPath = errors.New("dots in path are not permitted")
)

var ErrBadRequest = errors.New("bad request")

// ParseIncomingRequest constructs an IncomingRequest from bytestream
// and additional parameters (remote address for now).
func ParseIncomingRequest(re io.Reader, remoteAddr string) (IncomingRequest, error) {
	var certs []*x509.Certificate
	if tlsConn, ok := re.(*tls.Conn); ok {
		certs = slices.Clone(tlsConn.ConnectionState().PeerCertificates)
	}

	re = io.LimitReader(re, MaxRequestSize)

	line, errLine := readUntil(re, '\n')
	if errLine != nil {
		return nil, errLine
	}

	line, ok := bytes.CutSuffix(line, []byte(requestSuffix))
	if !ok {
		return nil, ErrBadRequest
	}

	// ParseRequestURI is designed for request URLs and does not populate Fragment.
	// Detect raw '#' markers in URL to reject fragment-bearing requests.
	if bytes.ContainsRune(line, '#') {
		return nil, fmt.Errorf("%w: fragment is not permitted", ErrBadRequest)
	}

	parsed, errParse := url.ParseRequestURI(string(line))
	if errParse != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRequest, errParse)
	}

	if parsed.Scheme == "" {
		return nil, fmt.Errorf("%w: missing scheme", ErrBadRequest)
	}

	if !isValidPath(parsed.Path) {
		return nil, fmt.Errorf("%w: %w", ErrBadRequest, errDotPath)
	}

	if parsed.User != nil {
		return nil, fmt.Errorf("%w: user info is not permitted", ErrBadRequest)
	}

	if parsed.Path == "" {
		parsed.Path = "/"
	}

	return &incomingRequest{
		url:        parsed,
		remoteAddr: remoteAddr,
		certs:      certs,
	}, nil
}

func isValidPath(path string) bool {
	path = strings.TrimPrefix(path, "/")
	path = strings.TrimSuffix(path, "/")

	switch path {
	case ".", "..":
		return false
	case "":
		return true
	}

	return fs.ValidPath(path)
}

type incomingRequest struct {
	url        *url.URL
	remoteAddr string
	certs      []*x509.Certificate
}

func (req *incomingRequest) URL() *url.URL {
	return req.url
}

func (req *incomingRequest) RemoteAddr() string {
	return req.remoteAddr
}

func (req *incomingRequest) Certificates() []*x509.Certificate {
	return req.certs
}

// - found delimiter -> return data[:delimIndex+1], err
// - found EOF -> return data, err
// - found error -> return data, err
func readUntil(re io.Reader, delim byte) ([]byte, error) {
	b := make([]byte, 0, MaxRequestSize/4)
	var errRead error
	for {
		if len(b) == cap(b) {
			// Add more capacity (let append pick how much).
			b = append(b, 0)[:len(b)]
		}
		n, err := re.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]

		delimIndex := bytes.IndexByte(b, delim)
		if delimIndex >= 0 {
			b = b[:delimIndex+1]
		}

		if errors.Is(err, io.EOF) && delimIndex < 0 {
			// EOF, but no delimiter found.
			err = errors.Join(ErrBadRequest, io.ErrUnexpectedEOF)
		}

		if delimIndex >= 0 || err != nil {
			errRead = err
			break
		}
	}

	return b, errRead
}
