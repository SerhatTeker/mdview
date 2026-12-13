// Command mdview serves one markdown file as a page on 127.0.0.1 and reloads
// the page when the file is saved.
//
// Usage:
//
//	mdview [--port N] <file.md>
//
// The first and only line on stdout is the page's URL, printed once the
// server is listening.
package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mdview", flag.ContinueOnError)
	flags.SetOutput(stderr)
	port := flags.Int("port", 0, "port to listen on, on 127.0.0.1 (default: a free port)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: mdview [--port N] <file.md>")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 1 || *port < 0 || *port > 65535 {
		flags.Usage()
		return 2
	}
	file := flags.Arg(0)

	fi, err := os.Stat(file)
	if err != nil {
		fmt.Fprintln(stderr, "mdview:", err)
		return 1
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "mdview: %s is not a regular file\n", file)
		return 1
	}

	ln, err := listen(*port)
	if err != nil {
		fmt.Fprintln(stderr, "mdview:", err)
		return 1
	}
	actual := ln.Addr().(*net.TCPAddr).Port
	s, err := newServer(file, actual)
	if err != nil {
		fmt.Fprintln(stderr, "mdview:", err)
		return 1
	}
	go s.poll(make(chan struct{}))

	fmt.Fprintf(stdout, "http://127.0.0.1:%d/\n", actual)

	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.Serve(ln); err != nil {
		fmt.Fprintln(stderr, "mdview:", err)
		return 1
	}
	return 0
}
