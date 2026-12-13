// Command release cross-builds mdview for darwin and linux, amd64 and arm64,
// and packs each binary with README.md and LICENSE as a reproducible tar.gz in
// dist/. It writes dist/SHA256SUMS and copies it, with the version, to
// release/ for the nvim plugin. It uploads nothing. Run it from the repo root:
//
//	go run ./tools/release v0.1.0
//
// With -check it changes nothing in release/: it fails unless the version
// equals release/VERSION and the built sums equal release/SHA256SUMS, and
// only then writes dist/. CI runs it on a pushed tag before it publishes:
//
//	go run ./tools/release -check v0.1.0
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Target is one GOOS and GOARCH to build for.
type target struct{ os, arch string }

var targets = []target{
	{"darwin", "amd64"},
	{"darwin", "arm64"},
	{"linux", "amd64"},
	{"linux", "arm64"},
}

// SemVer 2.0.0 with a leading v.
var versionRE = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
	`(-(0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(\.(0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*)?` +
	`(\+[0-9a-zA-Z-]+(\.[0-9a-zA-Z-]+)*)?$`)

// Every archive entry gets this mtime, so a rerun is byte-identical.
var epoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func main() {
	if err := run(os.Args[1:], ".", os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

const usage = "usage: go run ./tools/release [-check] v<semver>, for example v0.1.0"

// run builds the release for the module in root. It checks everything and
// builds every archive before it writes to dist/ or release/. With -check it
// never writes release/ and writes dist/ only when the version and the sums
// match the committed release/.
func run(args []string, root string, out io.Writer) error {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		return errors.New(usage)
	}
	version := fs.Arg(0)
	if !versionRE.MatchString(version) {
		return fmt.Errorf("version %q is not v<semver>, for example v0.1.0", version)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return fmt.Errorf("run it from the repo root: %w", err)
	}
	rel := filepath.Join(root, "release")
	var committedSums []byte
	if *check {
		committed, err := os.ReadFile(filepath.Join(rel, "VERSION"))
		if err != nil {
			return fmt.Errorf("-check needs release/VERSION: %w", err)
		}
		if string(committed) != version+"\n" {
			return fmt.Errorf("version %s does not match release/VERSION %q", version, committed)
		}
		if committedSums, err = os.ReadFile(filepath.Join(rel, "SHA256SUMS")); err != nil {
			return fmt.Errorf("-check needs release/SHA256SUMS: %w", err)
		}
	}
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return err
	}
	// MIT asks for the license text in every copy, so no archive goes out
	// without it.
	license, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		return fmt.Errorf("every archive must hold LICENSE: %w", err)
	}

	tmp, err := os.MkdirTemp("", "mdview-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	archives := map[string][]byte{}
	for _, t := range targets {
		bin := filepath.Join(tmp, t.os+"_"+t.arch)
		if err := build(root, t, bin); err != nil {
			return err
		}
		exe, err := os.ReadFile(bin)
		if err != nil {
			return err
		}
		data, err := pack([]file{
			{"LICENSE", 0o644, license},
			{"README.md", 0o644, readme},
			{"mdview", 0o755, exe},
		})
		if err != nil {
			return err
		}
		archives[fmt.Sprintf("mdview_%s_%s_%s.tar.gz", version, t.os, t.arch)] = data
	}
	sums := sumsFile(archives)
	if *check && !bytes.Equal(sums, committedSums) {
		return fmt.Errorf("built sums differ from release/SHA256SUMS\nbuilt:\n%srelease/SHA256SUMS:\n%s", sums, committedSums)
	}

	dist := filepath.Join(root, "dist")
	if err := os.RemoveAll(dist); err != nil {
		return err
	}
	if err := os.MkdirAll(dist, 0o755); err != nil {
		return err
	}
	for name, data := range archives {
		if err := os.WriteFile(filepath.Join(dist, name), data, 0o644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dist, "SHA256SUMS"), sums, 0o644); err != nil {
		return err
	}

	if *check {
		fmt.Fprintf(out, "release %s: checked, wrote dist/\n%s", version, sums)
		return nil
	}
	if err := os.MkdirAll(rel, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rel, "SHA256SUMS"), sums, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rel, "VERSION"), []byte(version+"\n"), 0o644); err != nil {
		return err
	}

	fmt.Fprintf(out, "release %s: wrote dist/ and release/\n%s", version, sums)
	return nil
}

// build cross-compiles the main package in root. The environment is pinned so
// that the same tree gives the same binary on any machine.
func build(root string, t target, out string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", out, ".")
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS="+t.os,
		"GOARCH="+t.arch,
		"GOAMD64=v1",
		"GOARM64=v8.0",
		"GOFLAGS=",
	)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build for %s/%s: %w", t.os, t.arch, err)
	}
	return nil
}

type file struct {
	name string
	mode int64
	data []byte
}

// pack writes files as a tar.gz with sorted entries, a fixed mtime and owner
// 0, and an empty gzip header, so the same files give the same bytes.
func pack(files []file) ([]byte, error) {
	files = append([]file(nil), files...)
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })

	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, f := range files {
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     f.name,
			Mode:     f.mode,
			Size:     int64(len(f.data)),
			ModTime:  epoch,
			Format:   tar.FormatUSTAR,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// sumsFile returns the sha256 of each archive in sha256sum format, sorted by
// name.
func sumsFile(archives map[string][]byte) []byte {
	names := make([]string, 0, len(archives))
	for name := range archives {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		sum := sha256.Sum256(archives[name])
		fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	return []byte(b.String())
}
