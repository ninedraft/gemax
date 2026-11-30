[![Go Reference](https://pkg.go.dev/badge/github.com/ninedraft/gemax.svg)](https://pkg.go.dev/github.com/ninedraft/gemax)
[![codecov](https://codecov.io/gh/ninedraft/gemax/branch/master/graph/badge.svg?token=OLTGY3CWZX)](https://codecov.io/gh/ninedraft/gemax)
[![](https://goreportcard.com/badge/github.com/ninedraft/gemax)](https://goreportcard.com/report/github.com/ninedraft/gemax)

# gemax

Gemax is std-inspired [gemini](https://gemini.circumlunar.space/docs/specification.html) server and client implementation with no third party dependencies (go std and /x/ libraries can be used).

## License

MIT

## Installation

`go get github.com/ninedraft/gemax/gemax@latest`

## Examples

- Example static blog server [examples/server](examples/server)

To serve a local directory through the loopback example, run
`go run ./examples/server -content-dir /path/to/public`. For your own
`gemax.FileSystem`, open the published directory with `os.OpenRoot`, set `FS`
to `root.FS()`, and close the root after the server stops. This confines
symlink resolution to the published tree.

## Docs
https://pkg.go.dev/github.com/ninedraft/gemax/gemax

## Features
- Gemini http-like server
- Usable gemini client
- Server utilities (serve fs.FS, errors, static data, etc.)
