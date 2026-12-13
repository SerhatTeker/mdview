// Command update-assets fetches mermaid.min.js from registry.npmjs.org into
// assets/vendor and rewrites assets/vendor/SHA256SUMS.
//
// It refuses unless the tarball matches the registry's sha512 integrity and
// the package's provenance attestation names the expected repository and
// release workflow. It extracts only dist/mermaid.min.js. Run it from the
// repo root:
//
//	go run ./tools/update-assets [-version X.Y.Z]
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	registry   = "https://registry.npmjs.org"
	pkgName    = "mermaid"
	pinned     = "12.4.1"
	repository = "https://github.com/mermaid-js/mermaid"
	workflow   = ".github/workflows/release.yml"
	tarFile    = "package/dist/mermaid.min.js"
	outFile    = "mermaid.min.js"

	slsaV1  = "https://slsa.dev/provenance/v1"
	inToto  = "application/vnd.in-toto+json"
	maxTar  = 256 << 20
	maxFile = 64 << 20
	maxJSON = 16 << 20
)

func main() {
	version := flag.String("version", pinned, "mermaid version to fetch")
	flag.Parse()
	u := updater{
		registry: registry,
		client:   &http.Client{Timeout: 5 * time.Minute},
		dir:      filepath.Join("assets", "vendor"),
		log:      os.Stdout,
	}
	if err := u.run(pkgName, *version); err != nil {
		fmt.Fprintln(os.Stderr, "update-assets:", err)
		os.Exit(1)
	}
}

type updater struct {
	registry string
	client   *http.Client
	dir      string
	log      io.Writer
}

func (u updater) run(pkg, version string) error {
	if st, err := os.Stat(u.dir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a directory; run from the repo root", u.dir)
	}

	var meta struct {
		Version string `json:"version"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := u.getJSON(u.registry+"/"+pkg+"/"+version, &meta); err != nil {
		return err
	}
	if meta.Version != version {
		return fmt.Errorf("registry returned version %q, want %q", meta.Version, version)
	}
	if !strings.HasPrefix(meta.Dist.Tarball, u.registry+"/") {
		return fmt.Errorf("tarball %q is not on %s", meta.Dist.Tarball, u.registry)
	}
	fmt.Fprintf(u.log, "package   %s@%s\n", pkg, version)
	fmt.Fprintf(u.log, "tarball   %s\n", meta.Dist.Tarball)

	tgz, err := u.get(meta.Dist.Tarball, maxTar)
	if err != nil {
		return err
	}
	sum := sha512.Sum512(tgz)
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	if integrity != meta.Dist.Integrity {
		return fmt.Errorf("tarball sha512 %s does not match registry integrity %s", integrity, meta.Dist.Integrity)
	}
	fmt.Fprintf(u.log, "integrity %s ok\n", integrity)

	if err := u.checkProvenance(pkg, version, hex.EncodeToString(sum[:])); err != nil {
		return err
	}
	fmt.Fprintf(u.log, "provenance %s %s ok\n", repository, workflow)

	js, err := extract(tgz, tarFile)
	if err != nil {
		return err
	}
	jsSum := sha256.Sum256(js)
	sums := fmt.Sprintf("# package %s\n# version %s\n# integrity %s\n%x  %s\n",
		pkg, version, integrity, jsSum, outFile)

	if err := writeFile(filepath.Join(u.dir, outFile), js); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(u.dir, "SHA256SUMS"), []byte(sums)); err != nil {
		return err
	}
	fmt.Fprintf(u.log, "wrote     %s (%d bytes, sha256 %x)\n", filepath.Join(u.dir, outFile), len(js), jsSum)
	fmt.Fprintf(u.log, "wrote     %s\n", filepath.Join(u.dir, "SHA256SUMS"))
	return nil
}

// checkProvenance reads the SLSA provenance statement from the registry
// attestation bundle and checks its subject and build source. It does not
// verify the sigstore signature.
func (u updater) checkProvenance(pkg, version, sha512Hex string) error {
	var att struct {
		Attestations []struct {
			PredicateType string `json:"predicateType"`
			Bundle        struct {
				DSSEEnvelope struct {
					Payload     string `json:"payload"`
					PayloadType string `json:"payloadType"`
				} `json:"dsseEnvelope"`
			} `json:"bundle"`
		} `json:"attestations"`
	}
	if err := u.getJSON(u.registry+"/-/npm/v1/attestations/"+pkg+"@"+version, &att); err != nil {
		return err
	}
	found := false
	for _, a := range att.Attestations {
		if a.PredicateType != slsaV1 {
			continue
		}
		if found {
			return errors.New("attestation has more than one SLSA provenance statement")
		}
		found = true
		env := a.Bundle.DSSEEnvelope
		if env.PayloadType != inToto {
			return fmt.Errorf("provenance payload type %q, want %q", env.PayloadType, inToto)
		}
		raw, err := base64.StdEncoding.DecodeString(env.Payload)
		if err != nil {
			return fmt.Errorf("provenance payload: %w", err)
		}
		var st struct {
			PredicateType string `json:"predicateType"`
			Subject       []struct {
				Name   string            `json:"name"`
				Digest map[string]string `json:"digest"`
			} `json:"subject"`
			Predicate struct {
				BuildDefinition struct {
					ExternalParameters struct {
						Workflow struct {
							Repository string `json:"repository"`
							Path       string `json:"path"`
						} `json:"workflow"`
					} `json:"externalParameters"`
				} `json:"buildDefinition"`
			} `json:"predicate"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return fmt.Errorf("provenance statement: %w", err)
		}
		if st.PredicateType != slsaV1 {
			return fmt.Errorf("provenance statement predicate type %q, want %q", st.PredicateType, slsaV1)
		}
		name := "pkg:npm/" + pkg + "@" + version
		if len(st.Subject) != 1 || st.Subject[0].Name != name || st.Subject[0].Digest["sha512"] != sha512Hex {
			return fmt.Errorf("provenance subject does not name %s with the tarball's sha512", name)
		}
		wf := st.Predicate.BuildDefinition.ExternalParameters.Workflow
		if wf.Repository != repository {
			return fmt.Errorf("provenance repository %q, want %q", wf.Repository, repository)
		}
		if wf.Path != workflow {
			return fmt.Errorf("provenance workflow %q, want %q", wf.Path, workflow)
		}
	}
	if !found {
		return errors.New("attestation has no SLSA provenance statement")
	}
	return nil
}

// extract returns the one regular file called name from a gzipped tarball.
func extract(tgz []byte, name string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	var out []byte
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Name != name {
			continue
		}
		if out != nil {
			return nil, fmt.Errorf("tarball has %s twice", name)
		}
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("%s in tarball is not a regular file", name)
		}
		if h.Size > maxFile {
			return nil, fmt.Errorf("%s is %d bytes, over the %d limit", name, h.Size, maxFile)
		}
		if out, err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
	if out == nil {
		return nil, fmt.Errorf("tarball has no %s", name)
	}
	return out, nil
}

func (u updater) get(url string, limit int64) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "update-assets")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: body over %d bytes", url, limit)
	}
	return b, nil
}

func (u updater) getJSON(url string, v any) error {
	b, err := u.get(url, maxJSON)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	return nil
}

// writeFile replaces path through a temp file and rename.
func writeFile(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".update-assets-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
