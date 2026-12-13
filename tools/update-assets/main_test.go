package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

const testVersion = "1.0.0"

var minJS = []byte("/* mermaid.min.js fixture */")

// fixture is a fake registry for one package version.
type fixture struct {
	files      map[string][]byte // tarball entries
	integrity  string            // "" means the tarball's real one
	repository string
	workflow   string
}

func goodFixture() fixture {
	return fixture{
		files: map[string][]byte{
			"package/package.json":         []byte(`{"name":"mermaid"}`),
			"package/dist/mermaid.js":      []byte("/* full build */"),
			"package/dist/mermaid.min.js":  minJS,
			"package/dist/mermaid.core.js": []byte("/* core */"),
		},
		repository: repository,
		workflow:   workflow,
	}
}

func (f fixture) serve(t *testing.T) *httptest.Server {
	t.Helper()
	tgz := makeTarball(t, f.files)
	sum := sha512.Sum512(tgz)
	integrity := f.integrity
	if integrity == "" {
		integrity = "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	}
	statement, _ := json.Marshal(map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"predicateType": slsaV1,
		"subject": []any{map[string]any{
			"name":   "pkg:npm/" + pkgName + "@" + testVersion,
			"digest": map[string]string{"sha512": hex.EncodeToString(sum[:])},
		}},
		"predicate": map[string]any{"buildDefinition": map[string]any{
			"externalParameters": map[string]any{"workflow": map[string]any{
				"ref": "refs/heads/master", "repository": f.repository, "path": f.workflow,
			}},
		}},
	})
	attestations, _ := json.Marshal(map[string]any{"attestations": []any{
		map[string]any{"predicateType": slsaV1, "bundle": map[string]any{
			"dsseEnvelope": map[string]any{
				"payloadType": inToto,
				"payload":     base64.StdEncoding.EncodeToString(statement),
			},
		}},
	}})

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + pkgName + "/" + testVersion:
			json.NewEncoder(w).Encode(map[string]any{
				"version": testVersion,
				"dist": map[string]string{
					"tarball":   srv.URL + "/" + pkgName + "/-/" + pkgName + "-" + testVersion + ".tgz",
					"integrity": integrity,
				},
			})
		case "/" + pkgName + "/-/" + pkgName + "-" + testVersion + ".tgz":
			w.Write(tgz)
		case "/-/npm/v1/attestations/" + pkgName + "@" + testVersion:
			w.Write(attestations)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func makeTarball(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(b)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func runFixture(t *testing.T, f fixture) (dir string, err error) {
	t.Helper()
	srv := f.serve(t)
	dir = t.TempDir()
	u := updater{registry: srv.URL, client: srv.Client(), dir: dir, log: io.Discard}
	return dir, u.run(pkgName, testVersion)
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestWritesOnlyMinJS(t *testing.T) {
	dir, err := runFixture(t, goodFixture())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := dirNames(t, dir), []string{"SHA256SUMS", "mermaid.min.js"}; !slices.Equal(got, want) {
		t.Fatalf("dir has %v, want %v", got, want)
	}
	got, _ := os.ReadFile(dir + "/mermaid.min.js")
	if !bytes.Equal(got, minJS) {
		t.Fatalf("mermaid.min.js is %q, want %q", got, minJS)
	}
	sums, _ := os.ReadFile(dir + "/SHA256SUMS")
	for _, want := range []string{"# package mermaid\n", "# version " + testVersion + "\n", "# integrity sha512-", "  mermaid.min.js\n"} {
		if !strings.Contains(string(sums), want) {
			t.Errorf("SHA256SUMS lacks %q:\n%s", want, sums)
		}
	}
}

func TestRefuses(t *testing.T) {
	cases := map[string]struct {
		change func(*fixture)
		errHas string
	}{
		"wrong sha512": {
			func(f *fixture) {
				other := sha512.Sum512([]byte("another tarball"))
				f.integrity = "sha512-" + base64.StdEncoding.EncodeToString(other[:])
			},
			"does not match registry integrity",
		},
		"wrong repository": {
			func(f *fixture) { f.repository = "https://github.com/someone-else/mermaid" },
			"provenance repository",
		},
		"wrong workflow": {
			func(f *fixture) { f.workflow = ".github/workflows/publish.yml" },
			"provenance workflow",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := goodFixture()
			tc.change(&f)
			dir, err := runFixture(t, f)
			if err == nil || !strings.Contains(err.Error(), tc.errHas) {
				t.Fatalf("err = %v, want one containing %q", err, tc.errHas)
			}
			if names := dirNames(t, dir); len(names) != 0 {
				t.Fatalf("refused run wrote %v", names)
			}
		})
	}
}
