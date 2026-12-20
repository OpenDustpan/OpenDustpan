package registry_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/pkg/registry"
)

// TestHeaderFlagsMatchTheHandler proves that the header flags of each
// operation of the description match what the handler does with the header:
// If-Match, ETag and Idempotency-Key. An operation with no scenario here
// fails, so a new route cannot enter without a check. Each probe runs on a
// fresh fixture, so a request that deletes or publishes does not disturb the
// next probe.
func TestHeaderFlagsMatchTheHandler(t *testing.T) {
	t.Parallel()

	const versionTarget = base + "/providers/" + providerName + "/versions/" + providerVersion

	probe := func(t *testing.T, f fixture, method, target string, body []byte) headertest.Probe {
		t.Helper()

		return headertest.Probe{
			ETag: "", Replayed: nil,
			Send: func(headers map[string]string) headertest.Answer {
				got := f.do(t, request{token: "admin", method: method, target: target, body: body, headers: headers})

				return headertest.Answer{Status: got.code, Header: got.header, Body: got.body}
			},
		}
	}

	// trusted makes a fixture whose namespace trusts a new key.
	trusted := func(t *testing.T) (fixture, pgpfixture.Signer) {
		t.Helper()

		f := newFixture(t)
		sg := pgpfixture.NewSigner(t)
		f.trust(t, "acme", sg)

		return f, sg
	}

	// released makes a fixture with a trusted key and one published release.
	released := func(t *testing.T) (fixture, pgpfixture.Signer) {
		t.Helper()

		f, sg := trusted(t)
		body := f.publishBody(t, buildSet(t, sg))
		wantCode(t, "publish", f.call(t, "admin", http.MethodPut, versionTarget, body), http.StatusOK)

		return f, sg
	}

	scenarios := map[string]headertest.Scenario{
		"listRegistryReleases": func(t *testing.T) headertest.Probe {
			t.Helper()
			return probe(t, newPublishedPlugin(t).f, http.MethodGet, base+"/releases", nil)
		},
		"showRegistryRelease": func(t *testing.T) headertest.Probe {
			t.Helper()
			return probe(t, newPublishedPlugin(t).f, http.MethodGet, lifecyclePath, nil)
		},
		"deprecateRegistryRelease": func(t *testing.T) headertest.Probe {
			t.Helper()
			return probe(
				t,
				newPublishedPlugin(t).f,
				http.MethodPost,
				lifecyclePath+"/deprecate",
				[]byte(`{"reason":"bad"}`),
			)
		},
		"yankRegistryRelease": func(t *testing.T) headertest.Probe {
			t.Helper()
			return probe(t, newPublishedPlugin(t).f, http.MethodPost, lifecyclePath+"/yank", []byte(`{"reason":"bad"}`))
		},
		"revokeRegistryRelease": func(t *testing.T) headertest.Probe {
			t.Helper()
			return probe(
				t,
				newPublishedPlugin(t).f,
				http.MethodPost,
				lifecyclePath+"/revoke",
				[]byte(`{"reason":"bad"}`),
			)
		},

		"stageRegistryUpload": func(t *testing.T) headertest.Probe {
			t.Helper()

			return probe(t, newFixture(t), http.MethodPost, base+"/uploads", []byte("bytes of a file"))
		},
		"publishProviderRelease": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, sg := trusted(t)
			body := f.publishBody(t, buildSet(t, sg))

			return probe(t, f, http.MethodPut, versionTarget, body)
		},
		"getRegistryLimits": func(t *testing.T) headertest.Probe {
			t.Helper()

			return probe(t, newFixture(t), http.MethodGet, base+"/limits", nil)
		},
		"listRegistryProviders": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, _ := released(t)

			return probe(t, f, http.MethodGet, base+"/providers", nil)
		},
		"listProviderReleases": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, _ := released(t)

			return probe(t, f, http.MethodGet, base+"/providers/"+providerName+"/versions", nil)
		},
		"getProviderRelease": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, _ := released(t)

			return probe(t, f, http.MethodGet, versionTarget, nil)
		},
		"publishModuleRelease": func(t *testing.T) headertest.Probe {
			t.Helper()

			f := newFixture(t)
			upload := f.stage(t, plainModule(t))

			return probe(
				t,
				f,
				http.MethodPut,
				moduleBase+"/vpc/aws/versions/1.0.0",
				js(t, map[string]string{"upload": upload}),
			)
		},
		"listRegistryModules": func(t *testing.T) headertest.Probe {
			t.Helper()

			f := newFixture(t)
			wantCode(
				t,
				"publish",
				f.publishModule(t, "admin", "vpc", "aws", plainModule(t)),
				http.StatusOK,
			)

			return probe(t, f, http.MethodGet, moduleBase, nil)
		},
		"listModuleReleases": func(t *testing.T) headertest.Probe {
			t.Helper()

			f := newFixture(t)
			wantCode(
				t,
				"publish",
				f.publishModule(t, "admin", "vpc", "aws", plainModule(t)),
				http.StatusOK,
			)

			return probe(t, f, http.MethodGet, moduleBase+"/vpc/aws/versions", nil)
		},
		"getModuleRelease": func(t *testing.T) headertest.Probe {
			t.Helper()

			f := newFixture(t)
			wantCode(
				t,
				"publish",
				f.publishModule(t, "admin", "vpc", "aws", plainModule(t)),
				http.StatusOK,
			)

			return probe(t, f, http.MethodGet, moduleBase+"/vpc/aws/versions/1.0.0", nil)
		},
		"addRegistryKey": func(t *testing.T) headertest.Probe {
			t.Helper()

			body := js(t, map[string]string{"armoredPublicKey": string(pgpfixture.NewSigner(t).Key.Armored)})

			return probe(t, newFixture(t), http.MethodPost, base+"/keys", body)
		},
		"listRegistryKeys": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, _ := trusted(t)

			return probe(t, f, http.MethodGet, base+"/keys", nil)
		},
		"removeRegistryKey": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, sg := trusted(t)

			return probe(t, f, http.MethodDelete, base+"/keys/"+sg.Key.Fingerprint, nil)
		},
		"publishPluginRelease": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, sg := trusted(t)

			return probe(t, f, http.MethodPut, pluginVersionTarget, f.publishPluginBody(t, buildPluginSet(t, sg)))
		},
		"downloadPluginArchive": func(t *testing.T) headertest.Probe {
			t.Helper()

			f, sg := trusted(t)
			body := f.publishPluginBody(t, buildPluginSet(t, sg))
			wantCode(t, "publish", f.call(t, "admin", http.MethodPut, pluginVersionTarget, body), http.StatusOK)

			file := registry.PluginArchiveName(pluginName, providerVersion, "linux_amd64")

			return probe(t, f, http.MethodGet, base+"/plugins/"+file, nil)
		},
		"downloadSignedPluginArchive": func(t *testing.T) headertest.Probe {
			t.Helper()

			p := newPublishedPlugin(t)

			return probe(t, p.f, http.MethodGet, signedBase+issue(t, p)+"/"+pulumiArchive, nil)
		},
	}

	f := newFixture(t)

	ops := f.handler.Operations()
	if len(ops) != len(scenarios) {
		t.Errorf("the handler has %d operations and the test has %d scenarios", len(ops), len(scenarios))
	}

	for _, op := range ops {
		t.Run(op.ID, func(t *testing.T) {
			t.Parallel()

			scenario, ok := scenarios[op.ID]
			if !ok {
				t.Fatalf("%s has no scenario", op.ID)
			}

			// The registry adapter answers 400 to a key on a route that does not
			// take it.
			headertest.Check(t, op, scenario, headertest.Options{RefusesKey: true})
		})
	}
}

// pluginName is the plugin of the plugin tests of this package.
const pluginName = "payments"

// pluginVersionTarget is the publish route of version 1.0.0 of pluginName.
const pluginVersionTarget = base + "/plugins/" + pluginName + "/versions/" + providerVersion

// tarGzBytes returns the bytes of a plugin archive: a gzip stream of a tar
// archive with one binary.
func tarGzBytes(t *testing.T, binary []byte) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)

	header := &tar.Header{Name: "pulumi-resource-" + pluginName, Mode: 0o755, Size: int64(len(binary))}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatalf("write tar header: %v", err)
	}

	if _, err := tw.Write(binary); err != nil {
		t.Fatalf("write tar entry: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}

	return buf.Bytes()
}

// buildPluginSet builds the archive set of version 1.0.0 of pluginName, signed
// by sg.
func buildPluginSet(t *testing.T, sg pgpfixture.Signer) archiveSet {
	t.Helper()

	s := archiveSet{sums: nil, sig: nil, archive: map[string][]byte{}, names: nil}

	var sums strings.Builder

	for _, p := range []string{"linux_amd64", "darwin_arm64"} {
		file := registry.PluginArchiveName(pluginName, providerVersion, p)
		data := tarGzBytes(t, []byte("plugin bytes of "+file))
		sum := sha256.Sum256(data)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), file)

		s.archive[file] = data
		s.names = append(s.names, file)
	}

	s.sums = []byte(sums.String())
	s.sig = sg.Detach(t, s.sums)

	return s
}

// publishPluginBody stages the files of s and makes the body of a plugin
// publish of version 1.0.0 of pluginName.
func (f fixture) publishPluginBody(t *testing.T, s archiveSet) []byte {
	t.Helper()

	files := make([]map[string]string, 0, 2+len(s.names))
	files = append(
		files,
		map[string]string{
			"role":   "sums",
			"name":   registry.PluginSumsName(pluginName, providerVersion),
			"upload": f.stage(t, s.sums),
		},
		map[string]string{
			"role":   "signature",
			"name":   registry.PluginSignatureName(pluginName, providerVersion),
			"upload": f.stage(t, s.sig),
		},
	)

	for _, n := range s.names {
		files = append(files, map[string]string{"role": "archive", "name": n, "upload": f.stage(t, s.archive[n])})
	}

	return js(t, map[string]any{"files": files})
}
