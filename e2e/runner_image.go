//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// imageRepo is the name of the only image of a jobRegistry.
const imageRepo = "e2e/job"

// manifestVersion is the version of the form of a manifest.
const manifestVersion = 2

// Media types of the parts of an image.
const (
	mediaManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaConfig   = "application/vnd.oci.image.config.v1+json"
	mediaLayer    = "application/vnd.oci.image.layer.v1.tar"
)

// imageFile is one file of a layer. The content is in the file source of this
// host, or in data when source is empty.
type imageFile struct {
	name   string
	source string
	data   []byte
	mode   int64
}

// imageLayer is a layer that the registry writes again for each request, so that
// the CLI has no second copy on the disk or in memory.
type imageLayer []imageFile

// writeTo writes the layer as a tar archive. Two calls write the same bytes.
func (l imageLayer) writeTo(w io.Writer) error {
	archive := tar.NewWriter(w)

	for _, file := range l {
		if err := file.writeTo(archive); err != nil {
			return fmt.Errorf("write %s to the layer: %w", file.name, err)
		}
	}

	if err := archive.Close(); err != nil {
		return fmt.Errorf("end the layer: %w", err)
	}

	return nil
}

func (f imageFile) writeTo(archive *tar.Writer) error {
	if f.source == "" {
		return f.writeContent(archive, bytes.NewReader(f.data), int64(len(f.data)))
	}

	file, err := os.OpenInRoot(filepath.Dir(f.source), filepath.Base(f.source))
	if err != nil {
		return fmt.Errorf("open the source: %w", err)
	}

	info, err := file.Stat()
	if err == nil {
		err = f.writeContent(archive, file, info.Size())
	}

	return errors.Join(err, file.Close())
}

func (f imageFile) writeContent(archive *tar.Writer, content io.Reader, size int64) error {
	header := &tar.Header{Name: f.name, Mode: f.mode, Size: size, Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}
	if err := archive.WriteHeader(header); err != nil {
		return fmt.Errorf("write the header: %w", err)
	}

	if _, err := io.Copy(archive, content); err != nil {
		return fmt.Errorf("write the content: %w", err)
	}

	return nil
}

// imagePart names one part of an image in a manifest.
type imagePart struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// countWriter counts the bytes that it gets.
type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))

	return len(p), nil
}

// part returns the name of the bytes that write writes.
func part(mediaType string, write func(io.Writer) error) (imagePart, error) {
	hash, count := sha256.New(), &countWriter{n: 0}
	if err := write(io.MultiWriter(hash, count)); err != nil {
		return imagePart{}, err
	}

	return imagePart{
		MediaType: mediaType, Digest: "sha256:" + hex.EncodeToString(hash.Sum(nil)), Size: count.n,
	}, nil
}

// jobRegistry is a registry on this host with TLS and no login. It has one image.
type jobRegistry struct {
	server *httptest.Server
	digest string
	parts  map[string]imageContent
	logf   func(format string, args ...any)
}

// imageContent is what the registry sends for one digest.
type imageContent struct {
	part  imagePart
	write func(io.Writer) error
}

// JobImageConfig says what the image of the jobs holds.
type JobImageConfig struct {
	// CLI is the real tool.
	CLI Install
	// Tool is the program of e2e/runnertool. It has the name of the CLI in the image.
	// It is empty for an image with the CLI alone, whose jobs get their code from the
	// server.
	Tool string
	// CodeDir holds the code of the unit for Tool. It is empty with no Tool.
	CodeDir string
}

// JobImage is an image in a registry of this host, for the real runner program.
type JobImage struct {
	// Ref is the name of the image with its digest.
	Ref string
	// CAFile holds the certificate that the runner trusts for the registry.
	CAFile string
}

// ServeJobImage makes the image of cfg and serves it until the test ends. The
// image trusts the certificate of the server of e, as an operator adds a private
// authority to an image.
func (e *Env) ServeJobImage(tb testing.TB, cfg JobImageConfig) JobImage {
	tb.Helper()

	layers, err := e.jobLayers(cfg)
	if err != nil {
		tb.Fatalf("make the image of the jobs: %v", err)
	}

	reg, err := newJobRegistry(layers, tb.Logf)
	if err != nil {
		tb.Fatalf("make the image of the jobs: %v", err)
	}

	tb.Cleanup(reg.server.Close)

	at, err := url.Parse(reg.server.URL)
	if err != nil {
		tb.Fatalf("read the address of the registry: %v", err)
	}

	caFile := filepath.Join(tb.TempDir(), "registry.pem")
	block := &pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: reg.server.Certificate().Raw}

	if err = os.WriteFile(caFile, pem.EncodeToMemory(block), 0o600); err != nil {
		tb.Fatalf("write the certificate of the registry: %v", err)
	}

	return JobImage{Ref: at.Host + "/" + imageRepo + "@" + reg.digest, CAFile: caFile}
}

// jobLayers returns the layers of the image: the CLI, then what one test adds.
func (e *Env) jobLayers(cfg JobImageConfig) ([]imageLayer, error) {
	const program, plain = 0o755, 0o644

	bundle, err := os.ReadFile(e.CABundle())
	if err != nil {
		return nil, fmt.Errorf("read the certificate of the server: %w", err)
	}

	name := filepath.Base(cfg.CLI.Binary())
	trust := imageFile{name: "etc/ssl/certs/ca-certificates.crt", source: "", data: bundle, mode: plain}

	if cfg.Tool == "" {
		cli := imageLayer{{name: "usr/local/bin/" + name, source: cfg.CLI.Binary(), data: nil, mode: program}}

		return []imageLayer{cli, {trust}}, nil
	}

	top := imageLayer{{name: "usr/local/bin/" + name, source: cfg.Tool, data: nil, mode: program}, trust}

	entries, err := os.ReadDir(cfg.CodeDir)
	if err != nil {
		return nil, fmt.Errorf("read the code: %w", err)
	}

	for _, entry := range entries {
		source := filepath.Join(cfg.CodeDir, entry.Name())
		top = append(top, imageFile{name: "e2e/code/" + entry.Name(), source: source, data: nil, mode: plain})
	}

	cli := imageLayer{{name: "e2e/cli/" + name, source: cfg.CLI.Binary(), data: nil, mode: program}}

	// The Pulumi CLI starts the language host from its own directory. No other tool
	// has this file.
	const host = "pulumi-language-yaml"

	source := filepath.Join(filepath.Dir(cfg.CLI.Binary()), host)
	if _, err = os.Stat(source); err == nil {
		cli = append(cli, imageFile{name: "e2e/cli/" + host, source: source, data: nil, mode: program})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("find the language host: %w", err)
	}

	return []imageLayer{cli, top}, nil
}

func newJobRegistry(layers []imageLayer, logf func(format string, args ...any)) (*jobRegistry, error) {
	reg := &jobRegistry{server: nil, digest: "", parts: map[string]imageContent{}, logf: logf}

	// The layers have no compression, so the digest of a layer is also its diff ID.
	parts, diffs := make([]imagePart, 0, len(layers)), make([]string, 0, len(layers))

	for _, layer := range layers {
		p, err := reg.add(mediaLayer, layer.writeTo)
		if err != nil {
			return nil, err
		}

		parts, diffs = append(parts, p), append(diffs, p.Digest)
	}

	config, err := reg.addJSON(mediaConfig, map[string]any{
		"architecture": runtime.GOARCH, "os": runtime.GOOS, "config": map[string]any{},
		"rootfs": map[string]any{"type": "layers", "diff_ids": diffs},
	})
	if err != nil {
		return nil, err
	}

	manifest, err := reg.addJSON(mediaManifest, map[string]any{
		"schemaVersion": manifestVersion, "mediaType": mediaManifest, "config": config, "layers": parts,
	})
	if err != nil {
		return nil, err
	}

	reg.digest = manifest.Digest
	reg.server = httptest.NewTLSServer(reg)

	return reg, nil
}

// ServeHTTP serves the read part of the distribution API.
func (g *jobRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v2/" {
		return
	}

	kind := "/blobs/"
	if strings.Contains(r.URL.Path, "/manifests/") {
		kind = "/manifests/"
	}

	digest, found := strings.CutPrefix(r.URL.Path, "/v2/"+imageRepo+kind)
	content, known := g.parts[digest]

	if !found || !known {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Content-Type", content.part.MediaType)
	w.Header().Set("Content-Length", strconv.FormatInt(content.part.Size, 10))
	w.Header().Set("Docker-Content-Digest", digest)

	if r.Method == http.MethodHead {
		return
	}

	// A runner that dies ends the request, so an error here is not a failure.
	if err := content.write(w); err != nil {
		g.logf("send %s of the image: %v", digest, err)
	}
}

func (g *jobRegistry) add(mediaType string, write func(io.Writer) error) (imagePart, error) {
	p, err := part(mediaType, write)
	if err != nil {
		return imagePart{}, err
	}

	g.parts[p.Digest] = imageContent{part: p, write: write}

	return p, nil
}

func (g *jobRegistry) addJSON(mediaType string, doc any) (imagePart, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return imagePart{}, fmt.Errorf("encode %s: %w", mediaType, err)
	}

	return g.add(mediaType, func(w io.Writer) error {
		if _, writeErr := w.Write(raw); writeErr != nil {
			return fmt.Errorf("write %s: %w", mediaType, writeErr)
		}

		return nil
	})
}
