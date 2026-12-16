package main

import (
	"bytes"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SerhatTeker/mdview/assets"
	"github.com/SerhatTeker/mdview/web"
)

// csp is sent on every response. Scripts may only come from this server and
// may only talk back to it, so nothing on the page can reach the network.
const csp = "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'"

// pollInterval is how often the file's mtime is checked.
const pollInterval = 300 * time.Millisecond

// Paths the server owns. Every other path is looked up as an image in the
// markdown file's folder.
const (
	pathPage    = "/"
	pathApp     = "/_mdview/app.js"
	pathStyle   = "/_mdview/style.css"
	pathMermaid = "/_mdview/mermaid.min.js"
	pathEvents  = "/_mdview/events"
)

// imageTypes are the file extensions served from the markdown file's folder.
var imageTypes = map[string]bool{
	".apng": true, ".avif": true, ".bmp": true, ".gif": true, ".ico": true,
	".jpeg": true, ".jpg": true, ".png": true, ".svg": true, ".webp": true,
}

var page = template.Must(template.ParseFS(web.FS, "page.html"))

// listen opens a TCP listener on 127.0.0.1 only. Port 0 picks a free port.
func listen(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

type server struct {
	file string   // the markdown file
	root *os.Root // its folder, the only place images are served from
	port string   // the port the listener is on, for the Host check
	toc  bool     // whether the page starts with the table of contents shown

	mu      sync.Mutex
	version string        // the file's mtime and size when last polled
	changed chan struct{} // closed when the version changes

	streams   int           // open event streams, one per open page
	idleGrace time.Duration // 0: never idle
	idleGen   int           // bumped on every stream open or close
	idle      chan struct{} // closed once no stream has been open for idleGrace
}

func newServer(file string, port int, toc bool) (*server, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	s := &server{file: abs, root: root, port: strconv.Itoa(port), toc: toc, changed: make(chan struct{}), idle: make(chan struct{})}
	s.version, _ = s.stat()
	return s, nil
}

// stat returns a version string that changes whenever the file is saved.
func (s *server) stat() (string, error) {
	fi, err := os.Stat(s.file)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(fi.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(fi.Size(), 36), nil
}

// poll checks the file's mtime every pollInterval and wakes the event
// streams when it changes. It returns when done is closed.
func (s *server) poll(done <-chan struct{}) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		v, err := s.stat()
		if err != nil {
			// An editor may be swapping the file in place; check again later.
			continue
		}
		s.mu.Lock()
		if v != s.version {
			s.version = v
			close(s.changed)
			s.changed = make(chan struct{})
		}
		s.mu.Unlock()
	}
}

// watchIdle starts the idle clock and returns a channel that is closed once
// no event stream has been open for grace, counted from now and from the
// last stream closing. A grace of 0 returns a channel that is never closed.
func (s *server) watchIdle(grace time.Duration) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grace <= 0 {
		return make(chan struct{})
	}
	s.idleGrace = grace
	if s.streams == 0 {
		s.armIdle()
	}
	return s.idle
}

// armIdle starts a grace period that ends the server unless a stream opens
// first. s.mu must be held.
func (s *server) armIdle() {
	s.idleGen++
	gen := s.idleGen
	time.AfterFunc(s.idleGrace, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if gen != s.idleGen || s.streams != 0 {
			return
		}
		select {
		case <-s.idle:
		default:
			close(s.idle)
		}
	})
}

// streamOpened and streamClosed count the open event streams.
func (s *server) streamOpened() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streams++
	s.idleGen++ // cancels a running grace period
}

func (s *server) streamClosed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streams--
	if s.streams == 0 && s.idleGrace > 0 {
		s.armIdle()
	}
}

func (s *server) current() (string, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version, s.changed
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")

	// A page on another site can point its own host name at 127.0.0.1 and
	// then read this server as same-origin. Only answer to our own names.
	if r.Host != "127.0.0.1:"+s.port && r.Host != "localhost:"+s.port {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	switch r.URL.Path {
	case pathPage:
		s.servePage(w, r)
	case pathApp:
		serveEmbedded(w, r, web.FS, "app.js")
	case pathStyle:
		serveEmbedded(w, r, web.FS, "style.css")
	case pathMermaid:
		serveEmbedded(w, r, assets.FS, "mermaid.min.js")
	case pathEvents:
		s.serveEvents(w, r)
	default:
		s.serveImage(w, r)
	}
}

func (s *server) servePage(w http.ResponseWriter, r *http.Request) {
	// Stat before reading: if the file changes in between, the page carries
	// the older version and the event stream reloads it once more.
	version, _ := s.stat()
	src, err := os.ReadFile(s.file)
	if err != nil {
		http.Error(w, "cannot read "+filepath.Base(s.file), http.StatusInternalServerError)
		return
	}
	body, err := render(src)
	if err != nil {
		http.Error(w, "cannot render "+filepath.Base(s.file), http.StatusInternalServerError)
		return
	}
	toc := "on"
	if !s.toc {
		toc = "off"
	}
	var buf bytes.Buffer
	err = page.Execute(&buf, struct {
		Title   string
		Version string
		TOC     string
		Body    template.HTML
	}{filepath.Base(s.file), version, toc, template.HTML(body)})
	if err != nil {
		http.Error(w, "cannot render page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(buf.Bytes()))
}

// serveEvents sends one "reload" event when the file differs from the
// version the page was rendered from, given as ?v=, then ends the stream.
// While it is open the server does not stop for idleness.
func (s *server) serveEvents(w http.ResponseWriter, r *http.Request) {
	s.streamOpened()
	defer s.streamClosed()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil || r.Method == http.MethodHead {
		return
	}
	for {
		version, changed := s.current()
		if version != r.URL.Query().Get("v") {
			_, _ = w.Write([]byte("event: reload\ndata: \n\n"))
			_ = rc.Flush()
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		}
	}
}

// serveImage serves an image from the markdown file's folder. Any path that
// is not a plain relative name inside that folder gets 404; os.Root also
// refuses symlinks that lead out of it.
func (s *server) serveImage(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if !fs.ValidPath(name) || strings.Contains(name, `\`) || !imageTypes[strings.ToLower(path.Ext(name))] {
		http.NotFound(w, r)
		return
	}
	f, err := s.root.Open(filepath.FromSlash(name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

func serveEmbedded(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}
