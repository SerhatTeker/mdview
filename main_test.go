package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRenderMermaidFence(t *testing.T) {
	src := "```mermaid\ngraph TD\n  A-->B & C\n  B-->|<b>x</b>|D\n```\n\n```go\nfmt.Println(1 < 2)\n```\n"
	out, err := render([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	want := "<pre class=\"mermaid\">graph TD\n  A--&gt;B &amp; C\n  B--&gt;|&lt;b&gt;x&lt;/b&gt;|D\n</pre>\n"
	if !strings.Contains(got, want) {
		t.Errorf("mermaid fence not rendered as escaped <pre class=\"mermaid\">:\n%s", got)
	}
	if !strings.Contains(got, `<pre><code class="language-go">fmt.Println(1 &lt; 2)`) {
		t.Errorf("go fence is not a code block:\n%s", got)
	}
}

func TestRenderDropsRawHTML(t *testing.T) {
	out, err := render([]byte("# Title\n\n<script>alert(1)</script>\n\nText <img src=x onerror=alert(2)> here.\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, bad := range []string{"<script", "onerror", "<img"} {
		if strings.Contains(got, bad) {
			t.Errorf("raw HTML %q passed through:\n%s", bad, got)
		}
	}
}

// newTestServer serves a folder holding doc.md and pic.png, next to a
// sibling folder holding secret.png, and returns the server and that folder.
func newTestServer(t *testing.T) (*server, *httptest.Server, string) {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, "notes")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{dir, outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(dir, "doc.md"), "# Doc\n\n![pic](pic.png)\n")
	write(t, filepath.Join(dir, "pic.png"), "\x89PNG\r\n\x1a\nfake")
	write(t, filepath.Join(outside, "secret.png"), "secret")
	if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(dir, "link.png")); err != nil {
		t.Fatal(err)
	}

	ln, err := listen(0)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(filepath.Join(dir, "doc.md"), ln.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go s.poll(done)
	ts := httptest.NewUnstartedServer(s)
	ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	t.Cleanup(func() {
		close(done)
		ts.Close()
		s.root.Close()
	})
	return s, ts, outside
}

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// get sends the path as is, so that ".." and encoded parts reach the server.
func get(t *testing.T, ts *httptest.Server, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Opaque = path
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestEveryResponseCarriesCSP(t *testing.T) {
	_, ts, _ := newTestServer(t)
	for _, path := range []string{"/", pathApp, pathStyle, pathMermaid, "/pic.png", "/missing.png", "/nope", pathEvents + "?v=stale"} {
		resp := get(t, ts, path)
		resp.Body.Close()
		if got := resp.Header.Get("Content-Security-Policy"); got != csp {
			t.Errorf("%s: CSP = %q, want %q", path, got, csp)
		}
	}
}

func TestServesImageFromFileFolder(t *testing.T) {
	_, ts, _ := newTestServer(t)
	resp := get(t, ts, "/pic.png")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Errorf("pic.png: status %d, type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestPathsOutsideFolderGet404(t *testing.T) {
	_, ts, outside := newTestServer(t)
	for _, path := range []string{
		"/../outside/secret.png",
		"/%2e%2e/outside/secret.png",
		"/..%2foutside%2fsecret.png",
		"/" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(outside, "secret.png")), "/"),
		"/link.png",
		"/doc.md",
	} {
		resp := get(t, ts, path)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestRefusesOtherHostNames(t *testing.T) {
	_, ts, _ := newTestServer(t)
	req, err := http.NewRequest(http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil.example:" + ts.URL[strings.LastIndex(ts.URL, ":")+1:]
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status %d, want 403", resp.StatusCode)
	}
}

func TestListenOnLoopbackOnly(t *testing.T) {
	a, err := listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	pa, pb := a.Addr().(*net.TCPAddr), b.Addr().(*net.TCPAddr)
	if !pa.IP.Equal(net.IPv4(127, 0, 0, 1)) || !pb.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("bound to %v and %v, want 127.0.0.1", pa.IP, pb.IP)
	}
	if pa.Port == 0 || pa.Port == pb.Port {
		t.Errorf("ports %d and %d, want two free ports", pa.Port, pb.Port)
	}

	c, err := listen(pa.Port + 1)
	if err != nil {
		t.Skipf("port %d busy: %v", pa.Port+1, err)
	}
	defer c.Close()
	if got := c.Addr().(*net.TCPAddr).Port; got != pa.Port+1 {
		t.Errorf("port %d, want %d", got, pa.Port+1)
	}
}

func TestSaveSendsReload(t *testing.T) {
	s, ts, _ := newTestServer(t)
	version, _ := s.stat()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+pathEvents+"?v="+version, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	select {
	case line := <-lines:
		t.Fatalf("got %q before the save", line)
	case <-time.After(2 * pollInterval):
	}

	saved := time.Now()
	write(t, s.file, "# Doc\n\nchanged\n")
	later := saved.Add(time.Second) // make sure the mtime moves on coarse clocks
	if err := os.Chtimes(s.file, later, later); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-lines:
		if line != "event: reload" {
			t.Fatalf("got %q, want event: reload", line)
		}
		if d := time.Since(saved); d > time.Second {
			t.Errorf("reload after %v, want within a second", d)
		}
	case <-time.After(time.Second):
		t.Fatal("no reload within a second of the save")
	}
}

// syncBuffer is a bytes.Buffer safe to write from run and read from a test.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// started is a run of the whole command on a fresh doc.md.
type started struct {
	url    string
	stop   context.CancelFunc // cancels run's context
	exited chan struct{}      // closed when run has returned
	code   int                // run's exit code, set before exited is closed
	stderr *syncBuffer
	start  time.Time
}

// startRun runs the command with args and the file, and waits for its URL.
// The run is stopped and waited for when the test ends, so no test leaves a
// server running.
func startRun(t *testing.T, args ...string) *started {
	t.Helper()
	file := filepath.Join(t.TempDir(), "doc.md")
	write(t, file, "# Doc\n")
	ctx, stop := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	r := &started{stop: stop, exited: make(chan struct{}), stderr: &syncBuffer{}, start: time.Now()}
	go func() {
		r.code = run(ctx, append(args, file), pw, r.stderr)
		pw.Close()
		close(r.exited)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-r.exited:
		case <-time.After(10 * time.Second):
			t.Errorf("run still running 10s after its context was cancelled")
		}
	})
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(pr).ReadString('\n')
		line <- strings.TrimSpace(s)
		_, _ = io.Copy(io.Discard, pr)
	}()
	select {
	case r.url = <-line:
	case <-r.exited:
		t.Fatalf("exited with code %d before printing the URL: %s", r.code, r.stderr)
	case <-time.After(5 * time.Second):
		t.Fatal("no URL within 5s")
	}
	if r.url == "" {
		t.Fatalf("no URL on stdout: %s", r.stderr)
	}
	return r
}

// openStream opens the page's event stream with the page's own version, as
// a browser tab does, and returns a func that closes it.
func (r *started) openStream(t *testing.T) func() {
	t.Helper()
	resp, err := http.Get(r.url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`data-version="([^"]*)"`).FindSubmatch(body)
	if m == nil {
		t.Fatalf("no data-version in page:\n%s", body)
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url+strings.TrimPrefix(pathEvents, "/")+"?v="+string(m[1]), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	return func() {
		cancel()
		resp.Body.Close()
	}
}

// exitsWithin waits for the exit code, and fails if it is not 0 or does not
// come between min and max after since.
func (r *started) exitsWithin(t *testing.T, since time.Time, min, max time.Duration) {
	t.Helper()
	select {
	case <-r.exited:
		d := time.Since(since)
		if r.code != 0 {
			t.Errorf("exit code %d, want 0; stderr: %s", r.code, r.stderr)
		}
		if d < min || d > max {
			t.Errorf("exited after %v, want between %v and %v", d, min, max)
		}
		if lines := strings.Split(strings.TrimSpace(r.stderr.String()), "\n"); len(lines) != 1 || lines[0] == "" {
			t.Errorf("stderr %q, want one line", r.stderr)
		}
	case <-time.After(max + time.Second):
		t.Fatalf("still running %v after, want exit within %v", time.Since(since), max)
	}
}

// staysUp fails if the run exits within d.
func (r *started) staysUp(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-r.exited:
		t.Fatalf("exited with code %d after %v, want still up; stderr: %s", r.code, time.Since(r.start), r.stderr)
	case <-time.After(d):
	}
	if resp, err := http.Get(r.url); err != nil {
		t.Fatalf("server not answering: %v", err)
	} else {
		resp.Body.Close()
	}
}

// The idle tests run in parallel: each waits several graces, and run one
// after another 200 rounds of them would pass go test's 10m default timeout.
const grace = 300 * time.Millisecond

func TestIdleExitsWithNoClient(t *testing.T) {
	t.Parallel()
	r := startRun(t, "--idle", grace.String())
	r.exitsWithin(t, r.start, grace, grace+700*time.Millisecond)
}

func TestIdleStaysUpWhileStreamOpen(t *testing.T) {
	t.Parallel()
	r := startRun(t, "--idle", grace.String())
	closeStream := r.openStream(t)
	r.staysUp(t, 3*grace)
	closeStream()
	closed := time.Now()
	r.exitsWithin(t, closed, grace-50*time.Millisecond, grace+700*time.Millisecond)
}

func TestIdleReconnectKeepsAlive(t *testing.T) {
	t.Parallel()
	r := startRun(t, "--idle", grace.String())
	closeStream := r.openStream(t)
	time.Sleep(grace / 2)
	closeStream()
	time.Sleep(grace / 3) // a page reload
	closeStream = r.openStream(t)
	defer closeStream()
	r.staysUp(t, 2*grace)
}

func TestIdleZeroNeverExits(t *testing.T) {
	t.Parallel()
	r := startRun(t, "--idle", "0")
	r.staysUp(t, 4*grace)
}

func TestIdleRefusesBadValues(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "doc.md")
	write(t, file, "# Doc\n")
	for _, v := range []string{"-1s", "soon", "10"} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"--idle", v, file}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "usage: mdview") || !strings.Contains(stderr.String(), "--idle") {
			t.Errorf("--idle %s: code %d, stderr %q; want code 2 and the usage with --idle", v, code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("--idle %s: stdout %q, want empty", v, stdout.String())
		}
	}
}

// pollGoroutines counts the goroutines running a server's poll.
func pollGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Count(string(buf[:n]), "mdview.(*server).poll(")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// settledPollGoroutines waits until the count of poll goroutines has not
// changed for a while, as polls of earlier tests may still be stopping.
func settledPollGoroutines(t *testing.T) int {
	t.Helper()
	n, since := pollGoroutines(), time.Now()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if m := pollGoroutines(); m != n {
			n, since = m, time.Now()
		} else if time.Since(since) >= 500*time.Millisecond {
			return n
		}
	}
	t.Fatalf("poll goroutines did not settle, last count %d", n)
	return 0
}

// Not parallel: no other test may start or stop a poll while it counts.
func TestRunStopsPollOnReturn(t *testing.T) {
	before := settledPollGoroutines(t)
	// No idle exit, so run is surely up while it counts; the context stops
	// it after. Both ways out of run share the deferred stop of the poll.
	r := startRun(t, "--idle", "0")
	// The poll goroutine may not have entered poll yet, so wait for it.
	n := pollGoroutines()
	for deadline := time.Now().Add(5 * time.Second); n != before+1 && time.Now().Before(deadline); n = pollGoroutines() {
		time.Sleep(10 * time.Millisecond)
	}
	if n != before+1 {
		t.Fatalf("%d poll goroutines while running, want %d", n, before+1)
	}
	r.stop()
	select {
	case <-r.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("run still running 3s after its context was cancelled")
	}
	if r.code != 0 {
		t.Fatalf("exit code %d, want 0; stderr: %s", r.code, r.stderr)
	}
	if n := pollGoroutines(); n != before {
		// Give a stray poll a moment, to tell a slow stop from a leak.
		time.Sleep(time.Second)
		t.Fatalf("%d poll goroutines after run returned, want %d (now %d after 1s)", n, before, pollGoroutines())
	}
}

// settledGoroutines waits until the goroutine count is at most want, or, if
// it never gets there, has not changed for a while, and returns it.
func settledGoroutines(want int) int {
	n, since := runtime.NumGoroutine(), time.Now()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		http.DefaultClient.CloseIdleConnections()
		m := runtime.NumGoroutine()
		if m <= want {
			return m
		}
		if m != n {
			n, since = m, time.Now()
		} else if time.Since(since) >= time.Second {
			break
		}
	}
	return n
}

// Not parallel: no other test may start or stop goroutines while it counts.
func TestRunStopsOnCancel(t *testing.T) {
	before := settledGoroutines(0)
	r := startRun(t, "--idle", "0")
	closeStream := r.openStream(t)
	defer closeStream()
	addr := strings.TrimSuffix(strings.TrimPrefix(r.url, "http://"), "/")

	cancelled := time.Now()
	r.stop()
	select {
	case <-r.exited:
	case <-time.After(3 * time.Second):
		t.Fatalf("run still running %v after its context was cancelled, with a page open", time.Since(cancelled))
	}
	if r.code != 0 || r.stderr.String() != "" {
		t.Errorf("code %d, stderr %q; want 0 and nothing", r.code, r.stderr)
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Errorf("port %s still open after run returned", addr)
	}
	closeStream()
	if n := settledGoroutines(before); n > before {
		buf := make([]byte, 1<<20)
		t.Fatalf("%d goroutines after run returned, want at most %d:\n%s", n, before, buf[:runtime.Stack(buf, true)])
	}
}
