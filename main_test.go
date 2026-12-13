package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
