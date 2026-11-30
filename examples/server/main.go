package main

import (
	"context"
	"crypto/tls"
	"embed"
	"flag"
	"fmt"
	"log"
	"net"
	"os"

	gemax "github.com/ninedraft/gemax/gemax"
)

func main() {
	contentDir := flag.String("content-dir", "", "serve files from this directory instead of the embedded blog")
	flag.Parse()

	var listener, errListener = tls.Listen("tcp", "localhost:1986", &tls.Config{
		Certificates: []tls.Certificate{
			loadCert(),
		},
	})
	if errListener != nil {
		panic(errListener)
	}
	defer func() { _ = listener.Close() }()
	if err := serveBlog(context.Background(), listener, *contentDir); err != nil {
		panic(err)
	}
}

func serveBlog(ctx context.Context, listener net.Listener, contentDir string) error {
	blog := &gemax.FileSystem{
		Prefix: "/blog",
		FS:     blogDir,
		Logf:   log.Printf,
	}
	if contentDir != "" {
		root, err := os.OpenRoot(contentDir)
		if err != nil {
			return fmt.Errorf("opening content root: %w", err)
		}
		defer func() { _ = root.Close() }()
		blog.FS = root.FS()
		blog.Prefix = ""
	}

	server := &gemax.Server{Handler: blog.Serve, Logf: log.Printf}
	log.Println("serving at", listener.Addr())
	return server.Serve(ctx, listener)
}

//go:embed certs/*
var certs embed.FS

func loadCert() tls.Certificate {
	var cert, errCertPEM = certs.ReadFile("certs/cert.pem")
	if errCertPEM != nil {
		panic(errCertPEM)
	}
	var key, errKeyPEM = certs.ReadFile("certs/key.pem")
	if errKeyPEM != nil {
		panic(errKeyPEM)
	}
	var c, errPars = tls.X509KeyPair(cert, key)
	if errPars != nil {
		panic(errPars)
	}
	return c
}

//go:embed blog/*
var blogDir embed.FS
