//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// publicURLOptions returns the option that sets the public URL, or none for an
// empty URL.
func publicURLOptions(raw string) []dustpan.Option {
	if raw == "" {
		return nil
	}

	return []dustpan.Option{dustpan.WithPublicURL(raw)}
}

// inprocessPublicURL returns the public URL of an in-process server that
// OpenTofu talks to. The provider registry protocol compares each request with
// the host of this URL. Other servers keep no public URL, as before.
func inprocessPublicURL(in envInput, ts *httptest.Server) string {
	if in.cli.Tool != ToolTofu || in.signIn {
		return ""
	}

	return "https://" + publicHost(in, ts.Listener.Addr().String())
}

// publicHost returns the host and the port of the public URL for the listener
// address addr. A passkey env names the host localhost, with the port of the
// listener: a passkey relying party ID is never an IP address. Another env
// keeps addr.
func publicHost(in envInput, addr string) string {
	if !in.passkeys {
		return addr
	}

	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}

	return net.JoinHostPort("localhost", port)
}

// binaryPublicURL returns the public URL of a server binary that OpenTofu
// talks to: the URL of the recording proxy in front of it, as
// inprocessPublicURL gives the URL of the in-process server. A run with the
// sign-in sets the public URL through the sign-in.
func binaryPublicURL(in envInput, proxy *recordingProxy) string {
	if in.cli.Tool != ToolTofu || in.signIn {
		return ""
	}

	return "https://" + publicHost(in, strings.TrimPrefix(proxy.publicURL(), "https://"))
}

// WriteRegistryProject writes main.tf in a directory of its own, apart from the
// cloud-block part, and returns the directory. The part holds the providers
// that the test installs from the registry of the server.
func (e *Env) WriteRegistryProject(tb testing.TB, name, mainTF string) string {
	tb.Helper()

	dir := filepath.Join(filepath.Dir(e.project), name)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		tb.Fatalf("create %s: %v", dir, err)
	}

	e.write(tb, filepath.Join(dir, "main.tf"), mainTF)

	return dir
}

// CorruptRegistryBlob replaces the stored registry blob of the archive with
// SHA-256 digest sha by data, so that the stored archive fails its checksum. It
// fails the test when the store holds no such blob. The test uses it to prove
// that a download refuses a damaged blob.
func (e *Env) CorruptRegistryBlob(ctx context.Context, tb testing.TB, sha string, data []byte) {
	tb.Helper()

	var found []blob.Key

	walkErr := blob.Walk(ctx, e.blobs, "namespaces", func(o blob.Object) error {
		if strings.HasSuffix(string(o.Key), "/registry/sha256/"+sha) {
			found = append(found, o.Key)
		}

		return nil
	})
	if walkErr != nil {
		tb.Fatalf("list the registry blobs: %v", walkErr)
	}

	if len(found) != 1 {
		tb.Fatalf("the blob store holds %d registry blobs of digest %s, want 1", len(found), sha)
	}

	if err := e.blobs.Delete(ctx, found[0]); err != nil {
		tb.Fatalf("remove the registry blob: %v", err)
	}

	if err := e.blobs.Put(ctx, found[0], bytes.NewReader(data)); err != nil {
		tb.Fatalf("write the damaged registry blob: %v", err)
	}
}

// RegistryAddress returns the address of a provider of the registry of the
// default namespace, as OpenTofu writes it in a configuration: the host of the
// server, the namespace and the provider name.
func (e *Env) RegistryAddress(name string) string {
	return e.Host() + "/" + Namespace + "/" + name
}
