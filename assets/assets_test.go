package assets

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// checkSums compares every file in fsys with its sha256 line in sums
// ("<hex>  <name>", lines starting with # are fields). Every file must be
// listed, and every listed file must exist.
func checkSums(fsys fs.FS, sums []byte) error {
	want := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sum, name, ok := strings.Cut(line, "  ")
		if !ok {
			return fmt.Errorf("bad SHA256SUMS line: %q", line)
		}
		want[name] = sum
	}
	if len(want) == 0 {
		return fmt.Errorf("SHA256SUMS lists no files")
	}
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		sum, ok := want[path]
		if !ok {
			return fmt.Errorf("%s is not in SHA256SUMS", path)
		}
		delete(want, path)
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		got := sha256.Sum256(b)
		if hex.EncodeToString(got[:]) != sum {
			return fmt.Errorf("%s: sha256 %x, SHA256SUMS says %s", path, got, sum)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for name := range want {
		return fmt.Errorf("%s is in SHA256SUMS but not embedded", name)
	}
	return nil
}

func TestEmbeddedMatchesSums(t *testing.T) {
	sums, err := os.ReadFile("vendor/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSums(FS, sums); err != nil {
		t.Fatal(err)
	}
}

func TestCheckSumsCatchesOneByte(t *testing.T) {
	b, err := fs.ReadFile(FS, "mermaid.min.js")
	if err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile("vendor/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	flipped := bytes.Clone(b)
	flipped[len(flipped)/2] ^= 1
	fsys := fstest.MapFS{"mermaid.min.js": {Data: flipped}}
	if err := checkSums(fsys, sums); err == nil {
		t.Fatal("checkSums passed a file with one byte changed")
	}
}
