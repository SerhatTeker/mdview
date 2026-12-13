// Command mdview serves one markdown file as a page on 127.0.0.1 and reloads
// the page when the file is saved.
//
// Usage:
//
//	mdview [--port N] [--idle D] <file.md>
//
// The first and only line on stdout is the page's URL, printed once the
// server is listening. When no page has been open for the --idle grace
// period, the server writes one line to stderr and exits 0.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the command and returns its exit code. Cancelling ctx stops the
// server as the idle exit does, ends open event streams, and returns 0 with
// nothing on stderr; run leaves no goroutine or listener behind.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mdview", flag.ContinueOnError)
	flags.SetOutput(stderr)
	port := flags.Int("port", 0, "port to listen on, on 127.0.0.1 (default: a free port)")
	idle := flags.Duration("idle", 60*time.Second, "exit when no page has been open for this long (0: never)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: mdview [--port N] [--idle D] <file.md>")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 1 || *port < 0 || *port > 65535 || *idle < 0 {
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
		ln.Close()
		fmt.Fprintln(stderr, "mdview:", err)
		return 1
	}
	defer s.root.Close()
	// Stop the poll when run returns, and wait for it, so that an in-process
	// run (a test) leaves no goroutine behind.
	done, polled := make(chan struct{}), make(chan struct{})
	go func() {
		s.poll(done)
		close(polled)
	}()
	defer func() {
		close(done)
		<-polled
	}()

	fmt.Fprintf(stdout, "http://127.0.0.1:%d/\n", actual)

	// Requests get ctx as their base, so cancelling it ends the event
	// streams, which would otherwise hold Shutdown until its timeout.
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	idled := false
	select {
	case err := <-served:
		fmt.Fprintln(stderr, "mdview:", err)
		return 1
	case <-s.watchIdle(*idle):
		idled = true
	case <-ctx.Done():
	}
	// No event stream is open (idle) or ctx has ended them (cancel), so only
	// short requests can be in flight.
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if srv.Shutdown(sctx) != nil {
		_ = srv.Close()
	}
	<-served
	if idled {
		fmt.Fprintf(stderr, "mdview: no page open for %v, stopping\n", *idle)
	}
	return 0
}
