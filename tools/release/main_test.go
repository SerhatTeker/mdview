package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeLicense = "MIT License\n\nCopyright (c) 2026 Someone\n"

// fakeRepo makes a tiny main module with a README and a LICENSE, so the test
// builds fast.
func fakeRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod":    "module example.com/hello\n\ngo 1.27\n",
		"main.go":   "package main\n\nfunc main() { println(\"hello\") }\n",
		"README.md": "# hello\n",
		"LICENSE":   fakeLicense,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// readDir returns every file under dir by its path relative to dir.
func readDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	got := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		got[rel] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func untar(t *testing.T, data []byte) ([]*tar.Header, map[string][]byte) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var hdrs []*tar.Header
	bodies := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return hdrs, bodies
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		hdrs = append(hdrs, hdr)
		bodies[hdr.Name] = body
	}
}

// binTarget reads the OS and arch from a binary's header, like file(1).
func binTarget(t *testing.T, data []byte) string {
	t.Helper()
	if f, err := elf.NewFile(bytes.NewReader(data)); err == nil {
		arch := map[elf.Machine]string{elf.EM_X86_64: "amd64", elf.EM_AARCH64: "arm64"}[f.Machine]
		return "linux_" + arch
	}
	if f, err := macho.NewFile(bytes.NewReader(data)); err == nil {
		arch := map[macho.Cpu]string{macho.CpuAmd64: "amd64", macho.CpuArm64: "arm64"}[f.Cpu]
		return "darwin_" + arch
	}
	t.Fatal("binary is neither ELF nor Mach-O")
	return ""
}

func TestRelease(t *testing.T) {
	root := fakeRepo(t)
	if err := run([]string{"v0.1.0"}, root, io.Discard); err != nil {
		t.Fatal(err)
	}
	dist := readDir(t, filepath.Join(root, "dist"))
	rel := readDir(t, filepath.Join(root, "release"))

	// Four archives, each with LICENSE, README.md and an mdview built for its
	// target.
	var wantSums strings.Builder
	for _, tg := range targets {
		name := fmt.Sprintf("mdview_v0.1.0_%s_%s.tar.gz", tg.os, tg.arch)
		data, ok := dist[name]
		if !ok {
			t.Fatalf("dist has no %s", name)
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(&wantSums, "%s  %s\n", hex.EncodeToString(sum[:]), name)

		hdrs, bodies := untar(t, data)
		var names []string
		for _, h := range hdrs {
			names = append(names, h.Name)
		}
		if got := strings.Join(names, ", "); got != "LICENSE, README.md, mdview" {
			t.Fatalf("%s: want entries LICENSE, README.md, mdview; got %s", name, got)
		}
		for _, h := range hdrs {
			if h.Uid != 0 || h.Gid != 0 || !h.ModTime.Equal(epoch) {
				t.Errorf("%s/%s: uid %d gid %d mtime %v", name, h.Name, h.Uid, h.Gid, h.ModTime)
			}
		}
		for i, mode := range []int64{0o644, 0o644, 0o755} {
			if hdrs[i].Mode != mode {
				t.Errorf("%s/%s: mode %o, want %o", name, hdrs[i].Name, hdrs[i].Mode, mode)
			}
		}
		if got := string(bodies["LICENSE"]); got != fakeLicense {
			t.Errorf("%s/LICENSE = %q, want the repo's LICENSE", name, got)
		}
		if got := binTarget(t, bodies["mdview"]); got != tg.os+"_"+tg.arch {
			t.Errorf("%s: binary is for %s", name, got)
		}
	}
	if len(dist) != 5 {
		t.Errorf("dist holds %d files, want 4 archives and SHA256SUMS", len(dist))
	}

	// release/ holds the sums of the dist archives and the version.
	if got := string(rel["SHA256SUMS"]); got != wantSums.String() {
		t.Errorf("release/SHA256SUMS:\n%s\nwant:\n%s", got, wantSums.String())
	}
	if !bytes.Equal(rel["SHA256SUMS"], dist["SHA256SUMS"]) {
		t.Error("release/SHA256SUMS differs from dist/SHA256SUMS")
	}
	if got := string(rel["VERSION"]); got != "v0.1.0\n" {
		t.Errorf("release/VERSION = %q", got)
	}

	// A second run from the same tree gives the same bytes.
	if err := run([]string{"v0.1.0"}, root, io.Discard); err != nil {
		t.Fatal(err)
	}
	for name, data := range readDir(t, filepath.Join(root, "dist")) {
		if !bytes.Equal(data, dist[name]) {
			t.Errorf("dist/%s changed on the second run", name)
		}
	}
}

func TestReleaseRefusesBadVersion(t *testing.T) {
	for _, args := range [][]string{nil, {"0.1"}, {"banana"}, {"0.1.0"}, {"v0.1"}, {"v01.0.0"}, {"v0.1.0", "v0.2.0"}, {"-check"}, {"-bogus", "v0.1.0"}, {"-check", "banana"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := fakeRepo(t)
			if err := run(args, root, io.Discard); err == nil {
				t.Fatal("want an error")
			}
			for _, dir := range []string{"dist", "release"} {
				if _, err := os.Stat(filepath.Join(root, dir)); !os.IsNotExist(err) {
					t.Errorf("%s/ was written", dir)
				}
			}
		})
	}
}

func TestReleaseRefusesMissingLicense(t *testing.T) {
	root := fakeRepo(t)
	if err := run([]string{"v0.1.0"}, root, io.Discard); err != nil {
		t.Fatal(err)
	}
	dist := readDir(t, filepath.Join(root, "dist"))
	rel := readDir(t, filepath.Join(root, "release"))
	if err := os.Remove(filepath.Join(root, "LICENSE")); err != nil {
		t.Fatal(err)
	}

	err := run([]string{"v0.2.0"}, root, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "LICENSE") {
		t.Fatalf("want an error naming LICENSE, got %v", err)
	}
	for dir, before := range map[string]map[string][]byte{"dist": dist, "release": rel} {
		after := readDir(t, filepath.Join(root, dir))
		if len(after) != len(before) {
			t.Errorf("%s/ holds %d files, had %d", dir, len(after), len(before))
		}
		for name, data := range before {
			if !bytes.Equal(after[name], data) {
				t.Errorf("%s/%s changed", dir, name)
			}
		}
	}
}

func TestReleaseRefusesMissingLicenseOnCleanTree(t *testing.T) {
	root := fakeRepo(t)
	if err := os.Remove(filepath.Join(root, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"v0.1.0"}, root, io.Discard); err == nil {
		t.Fatal("want an error")
	}
	for _, dir := range []string{"dist", "release"} {
		if _, err := os.Stat(filepath.Join(root, dir)); !os.IsNotExist(err) {
			t.Errorf("%s/ was written", dir)
		}
	}
}

// released runs a normal release in a fake repo and returns the repo with
// dist/ removed and the release/ files it wrote.
func released(t *testing.T) (string, map[string][]byte) {
	t.Helper()
	root := fakeRepo(t)
	if err := run([]string{"v0.1.0"}, root, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "dist")); err != nil {
		t.Fatal(err)
	}
	return root, readDir(t, filepath.Join(root, "release"))
}

// assertUnchanged fails unless release/ still holds want and dist/ is absent.
func assertUnchanged(t *testing.T, root string, want map[string][]byte) {
	t.Helper()
	got := readDir(t, filepath.Join(root, "release"))
	if len(got) != len(want) {
		t.Errorf("release/ holds %d files, had %d", len(got), len(want))
	}
	for name, data := range want {
		if !bytes.Equal(got[name], data) {
			t.Errorf("release/%s changed", name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "dist")); !os.IsNotExist(err) {
		t.Error("dist/ was written")
	}
}

func TestCheckPasses(t *testing.T) {
	root, rel := released(t)
	var out bytes.Buffer
	if err := run([]string{"-check", "v0.1.0"}, root, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "checked") {
		t.Errorf("output %q does not say checked", out.String())
	}
	dist := readDir(t, filepath.Join(root, "dist"))
	if len(dist) != 5 {
		t.Errorf("dist holds %d files, want 4 archives and SHA256SUMS", len(dist))
	}
	if !bytes.Equal(dist["SHA256SUMS"], rel["SHA256SUMS"]) {
		t.Error("dist/SHA256SUMS differs from release/SHA256SUMS")
	}
	got := readDir(t, filepath.Join(root, "release"))
	for name, data := range rel {
		if !bytes.Equal(got[name], data) {
			t.Errorf("release/%s changed", name)
		}
	}
}

func TestCheckRefusesOtherVersion(t *testing.T) {
	root, rel := released(t)
	err := run([]string{"-check", "v0.1.1"}, root, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "release/VERSION") {
		t.Fatalf("want an error naming release/VERSION, got %v", err)
	}
	assertUnchanged(t, root, rel)
}

func TestCheckRefusesOtherSums(t *testing.T) {
	root, rel := released(t)
	sums := filepath.Join(root, "release", "SHA256SUMS")
	data := bytes.Clone(rel["SHA256SUMS"])
	data[0] ^= 1
	if err := os.WriteFile(sums, data, 0o644); err != nil {
		t.Fatal(err)
	}
	rel["SHA256SUMS"] = data
	err := run([]string{"-check", "v0.1.0"}, root, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "release/SHA256SUMS") {
		t.Fatalf("want an error naming release/SHA256SUMS, got %v", err)
	}
	assertUnchanged(t, root, rel)
}

func TestCheckRefusesMissingRelease(t *testing.T) {
	root := fakeRepo(t)
	err := run([]string{"-check", "v0.1.0"}, root, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "release/VERSION") {
		t.Fatalf("want an error naming release/VERSION, got %v", err)
	}
	for _, dir := range []string{"dist", "release"} {
		if _, err := os.Stat(filepath.Join(root, dir)); !os.IsNotExist(err) {
			t.Errorf("%s/ was written", dir)
		}
	}
}
