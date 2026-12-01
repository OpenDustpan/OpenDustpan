package service_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	pubName    = "aws-extra"
	pubVersion = "1.0.0"
	pubLinux   = "linux_amd64"
	pubDarwin  = "darwin_arm64"
)

// pubTarEntry is one entry of a tar archive of a test.
type pubTarEntry struct {
	name string
	body string
	typ  byte
	link string
}

// pubTarGz returns a gzip stream of a tar archive with the given entries.
func pubTarGz(t *testing.T, entries ...pubTarEntry) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, en := range entries {
		var h tar.Header

		h.Name, h.Mode, h.Typeflag, h.Linkname = en.name, 0o755, en.typ, en.link
		if en.typ == tar.TypeReg {
			h.Size = int64(len(en.body))
		}

		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("write the tar header: %v", err)
		}

		if en.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(en.body)); err != nil {
				t.Fatalf("write the tar entry: %v", err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close the tar writer: %v", err)
	}

	if err := gz.Close(); err != nil {
		t.Fatalf("close the gzip writer: %v", err)
	}

	return buf.Bytes()
}

// pubTarPadded returns the gzip stream of a valid tar archive with one regular
// file, followed by pad zero bytes after the end of the archive. The tar walk
// stops at the end of the archive, so only the bound of the whole stream reads
// the padding.
func pubTarPadded(t *testing.T, pad int) []byte {
	t.Helper()

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)
	body := []byte("x")

	hdr := tar.Header{Name: "pulumi-resource-" + pubName, Mode: 0o755, Typeflag: tar.TypeReg, Size: int64(len(body))}
	if err := tw.WriteHeader(&hdr); err != nil {
		t.Fatalf("write the tar header: %v", err)
	}

	if _, err := tw.Write(body); err != nil {
		t.Fatalf("write the tar entry: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close the tar writer: %v", err)
	}

	buf.Write(make([]byte, pad))

	return pubGzip(t, buf.Bytes())
}

// pubPlugin returns a valid plugin archive that holds the body.
func pubPlugin(t *testing.T, body string) []byte {
	t.Helper()

	return pubTarGz(t, pubTarEntry{name: "pulumi-resource-" + pubName, body: body, typ: tar.TypeReg, link: ""})
}

// pubGzip returns the gzip stream of data.
func pubGzip(t *testing.T, data []byte) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		t.Fatalf("gzip: %v", err)
	}

	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	return buf.Bytes()
}

// pubSet is the archive set of a plugin release that a build tool writes.
type pubSet struct {
	name, version string
	sums, sig     []byte
	sumsName      string
	sigName       string
	archives      map[string][]byte
	order         []string
}

// pubBuildSet writes the archive set of version pubVersion of the plugin
// pubName for the platforms and signs the checksums file with sg.
func pubBuildSet(t *testing.T, sg pgpfixture.Signer, platforms ...string) *pubSet {
	t.Helper()

	s := &pubSet{
		name: pubName, version: pubVersion, sums: nil, sig: nil,
		sumsName: registry.PluginSumsName(pubName, pubVersion),
		sigName:  registry.PluginSignatureName(pubName, pubVersion),
		archives: map[string][]byte{}, order: nil,
	}

	for _, p := range platforms {
		file := registry.PluginArchiveName(pubName, pubVersion, p)

		s.archives[file] = pubPlugin(t, "plugin bytes of "+file)
		s.order = append(s.order, file)
	}

	s.resign(t, sg)

	return s
}

// resign writes the checksums file from the archives of s and signs it.
func (s *pubSet) resign(t *testing.T, sg pgpfixture.Signer) {
	t.Helper()

	var sums strings.Builder

	for _, name := range s.order {
		fmt.Fprintf(&sums, "%s  %s\n", hashOf(s.archives[name]), name)
	}

	s.sums = []byte(sums.String())
	s.sig = sg.Detach(t, s.sums)
}

// pubStage stores every file of s and returns the request that names them.
func pubStage(t *testing.T, e *env, s *pubSet) service.PluginPublishRequest {
	t.Helper()

	put := func(data []byte) string {
		t.Helper()

		st, err := e.svc.Stage(context.Background(), e.caller, acme, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("Stage: %v", err)
		}

		return st.Token
	}

	files := make([]service.StagedFile, 0, 2+len(s.order))
	files = append(files,
		service.StagedFile{Role: service.RoleSums, Name: s.sumsName, Token: put(s.sums)},
		service.StagedFile{Role: service.RoleSignature, Name: s.sigName, Token: put(s.sig)},
	)

	for _, name := range s.order {
		files = append(files, service.StagedFile{Role: service.RoleArchive, Name: name, Token: put(s.archives[name])})
	}

	return service.PluginPublishRequest{Namespace: acme, Name: s.name, Version: s.version, Files: files}
}

// pubPublish stages s and publishes it as a plugin.
func pubPublish(t *testing.T, e *env, s *pubSet) (registry.Release, error) {
	t.Helper()

	return e.svc.PublishPlugin(context.Background(), e.caller, pubStage(t, e, s))
}

func pubAddress(name string) registry.Address {
	return registry.Address{Namespace: acme, Kind: registry.KindPlugin, Name: name, System: ""}
}

// pubPublishEntries returns the publish entries that the store wrote for the
// releases that it accepted.
func pubPublishEntries(e *env) []audit.Entry {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()

	var out []audit.Entry

	for i := range e.store.audits {
		if e.store.audits[i].Action == string(identity.ActionRegistryPublish) {
			out = append(out, e.store.audits[i])
		}
	}

	return out
}

// pubAssertNothingStored fails the test when a refused publish left a release,
// a content blob or a staged file.
func pubAssertNothingStored(t *testing.T, e *env, name string) {
	t.Helper()

	_, err := e.store.Get(context.Background(), pubAddress(name), pubVersion)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("Get after a refused publish = %v, want ErrNotFound", err)
	}

	if keys := e.listing(t, e.ids[acme], "sha256"); len(keys) != 0 {
		t.Errorf("content keys after a refused publish: %v", keys)
	}
}

// pubRefusalCase is one refused publish: its guard, the set after the break,
// the error and the reason class of the denied audit entry.
type pubRefusalCase struct {
	name   string
	guard  string
	err    error
	reason string
	build  func(t *testing.T, sg pgpfixture.Signer) *pubSet
}

// pubArchiveForm is the form of an archive name that the refusal names, with
// the literal <os>-<arch> placeholders.
const pubArchiveForm = "pulumi-resource-" + pubName + "-v" + pubVersion + "-<os>-<arch>.tar.gz"

// pubRefusalText returns the text that the refusal of tc must hold: the form of
// an archive name, for a row of the archive name check. Other rows need none.
func pubRefusalText(tc pubRefusalCase) string {
	if tc.guard == "archive name check" {
		return pubArchiveForm
	}

	return ""
}

// pubRefusalCases returns the table of the refused publishes. A row stays
// valid in every point but the one that its guard checks.
func pubRefusalCases() []pubRefusalCase {
	return slices.Concat(pubSetRefusalCases(), pubArchiveRefusalCases())
}

// pubSetRefusalCases returns the rows of pubRefusalCases whose signature, key,
// checksums file or archive names are wrong.
func pubSetRefusalCases() []pubRefusalCase {
	return []pubRefusalCase{
		{
			name: "signature that does not cover the checksums file", guard: "signature check",
			err: registry.ErrBadSignature, reason: "signature",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				s.sig = sg.Detach(t, []byte("another checksums file\n"))

				return s
			},
		},
		{
			name: "signature of a key that the namespace does not trust", guard: "trusted key check",
			err: registry.ErrUntrustedKey, reason: "signature",
			build: func(t *testing.T, _ pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubBuildSet(t, newSigner(t), pubLinux)
			},
		},
		{
			name: "checksums file that is not signed and does not parse", guard: "signature before parse",
			err: registry.ErrBadSignature, reason: "signature",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				s.sums = []byte("this is not a checksums file\n")

				return s
			},
		},
		{
			name: "archive whose hash is not in the checksums file", guard: "archive hash check",
			err: releasecheck.ErrRefused, reason: "archive-set",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				s.archives[s.order[0]] = pubPlugin(t, "bytes that the checksums do not list")

				return s
			},
		},
		{
			name: "signed checksums file that is not a checksums file", guard: "checksums parse",
			err: releasecheck.ErrRefused, reason: "archive-set",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				s.sums = []byte("garbage\n")
				s.sig = sg.Detach(t, s.sums)

				return s
			},
		},
		{
			name: "archive with the name of another platform form", guard: "archive name check",
			err: releasecheck.ErrRefused, reason: "archive-set",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				data := s.archives[s.order[0]]
				delete(s.archives, s.order[0])

				s.order[0] = "pulumi-resource-" + pubName + "-v" + pubVersion + "-linux_amd64.tar.gz"
				s.archives[s.order[0]] = data
				s.resign(t, sg)

				return s
			},
		},
		{
			name: "archive of another plugin", guard: "archive name check",
			err: releasecheck.ErrRefused, reason: "archive-set",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				data := s.archives[s.order[0]]
				delete(s.archives, s.order[0])

				s.order[0] = registry.PluginArchiveName("other", pubVersion, pubLinux)
				s.archives[s.order[0]] = data
				s.resign(t, sg)

				return s
			},
		},
		{
			name: "checksums file with the name of a provider", guard: "checksums file name check",
			err: releasecheck.ErrRefused, reason: "archive-set",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				s := pubBuildSet(t, sg, pubLinux)
				s.sumsName = releasecheck.SumsName(pubName, pubVersion)
				s.sigName = releasecheck.SignatureName(pubName, pubVersion)

				return s
			},
		},
	}
}

// pubArchiveRefusalCases returns the rows of pubRefusalCases whose archive
// content is not a safe gzip stream of a tar archive.
func pubArchiveRefusalCases() []pubRefusalCase {
	return []pubRefusalCase{
		{
			name: "archive that is a zip file", guard: "gzip tar check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				zipped := makeZip(t, []zipFile{fileEntry("pulumi-resource-"+pubName, []byte("zip"))})

				return pubSetWithArchive(t, sg, zipped)
			},
		},
		{
			name: "archive that is plain text", guard: "gzip tar check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, []byte("not an archive at all"))
			},
		},
		{
			name: "gzip stream that is not a tar archive", guard: "gzip tar check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubGzip(t, bytes.Repeat([]byte("plain text, not a tar header. "), 100)))
			},
		},
		{
			name: "gzip stream of an empty tar archive", guard: "tar entry count",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubGzip(t, make([]byte, 1024)))
			},
		},
		{
			name: "truncated gzip stream", guard: "gzip trailer check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				data := pubTarGz(t, pubTarEntry{
					name: "pulumi-resource-" + pubName, body: strings.Repeat("x", 50_000), typ: tar.TypeReg, link: "",
				})

				return pubSetWithArchive(t, sg, data[:len(data)/2])
			},
		},
		{
			name: "entry that leaves the directory", guard: "tar entry name check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(
					t,
					sg,
					pubTarGz(t, pubTarEntry{name: "../evil", body: "x", typ: tar.TypeReg, link: ""}),
				)
			},
		},
		{
			name: "entry with an absolute name", guard: "tar entry name check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(
					t,
					sg,
					pubTarGz(t, pubTarEntry{name: "/etc/evil", body: "x", typ: tar.TypeReg, link: ""}),
				)
			},
		},
		{
			name: "entry with a backslash in its name", guard: "tar entry name check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(
					t,
					sg,
					pubTarGz(t, pubTarEntry{name: `..\evil`, body: "x", typ: tar.TypeReg, link: ""}),
				)
			},
		},
		{
			name: "symlink entry", guard: "tar entry type check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubTarGz(t,
					pubTarEntry{name: "pulumi-resource-" + pubName, body: "x", typ: tar.TypeReg, link: ""},
					pubTarEntry{name: "link", body: "", typ: tar.TypeSymlink, link: "/etc/passwd"},
				))
			},
		},
		{
			name: "hard link entry", guard: "tar entry type check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubTarGz(t,
					pubTarEntry{name: "pulumi-resource-" + pubName, body: "x", typ: tar.TypeReg, link: ""},
					pubTarEntry{name: "link", body: "", typ: tar.TypeLink, link: "pulumi-resource-" + pubName},
				))
			},
		},
		{
			name: "gzip bomb", guard: "unpacked size ratio bound",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubTarGz(t, pubTarEntry{
					name: "pulumi-resource-" + pubName, body: strings.Repeat("\x00", 8<<20), typ: tar.TypeReg, link: "",
				}))
			},
		},
		{
			// The tar walk ends cleanly before the padding, so only the stream
			// bound in streamWithinBound refuses this archive. The row "gzip bomb"
			// is refused by the walk on the cut stream too.
			name: "tar stream padded past the ratio bound", guard: "unpacked stream bound",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubTarPadded(t, 8<<20))
			},
		},
		{
			name: "two regular entries of one name", guard: "tar duplicate entry check",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubTarGz(t,
					pubTarEntry{name: "pulumi-resource-" + pubName, body: "first", typ: tar.TypeReg, link: ""},
					pubTarEntry{name: "pulumi-resource-" + pubName, body: "second", typ: tar.TypeReg, link: ""},
				))
			},
		},
		{
			name: "archive with one entry more than the bound", guard: "tar entry count bound",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				entries := make([]pubTarEntry, 0, pubMaxEntries+1)
				for i := range pubMaxEntries + 1 {
					entries = append(entries, pubTarEntry{
						name: fmt.Sprintf("file-%04d", i), body: "x", typ: tar.TypeReg, link: "",
					})
				}

				return pubSetWithArchive(t, sg, pubTarGz(t, entries...))
			},
		},
		{
			name: "entry over the bound of one file", guard: "tar per-file bound",
			err: registry.ErrBadArchive, reason: "archive",
			build: func(t *testing.T, sg pgpfixture.Signer) *pubSet {
				t.Helper()

				return pubSetWithArchive(t, sg, pubTarGz(t, pubTarEntry{
					name: "pulumi-resource-" + pubName, body: pubOverFileBound(), typ: tar.TypeReg, link: "",
				}))
			},
		},
	}
}

const (
	// pubMaxEntries is the most entries of one plugin archive.
	pubMaxEntries = 1024
	// pubMaxFileBytes is the most unpacked bytes of one entry of a plugin
	// archive.
	pubMaxFileBytes = 16 << 20
	// pubNoiseBytes is the count of incompressible bytes at the start of the
	// body of pubOverFileBound.
	pubNoiseBytes = 400 << 10
)

// pubOverFileBound returns the body of one entry of 17 MiB, one MiB more than
// the bound of one file. The upload limit of the test service is 1 MiB, so a
// body of 17 MiB of incompressible bytes cannot be staged. The body starts
// with 400 KiB of incompressible bytes, from a SHA-256 stream, and continues
// with zero bytes. The archive is then about 420 KiB: below the upload limit,
// and with a ratio bound of about 41 MB, which is more than the tar stream of
// about 17 MiB and less than the total bound of 64 MiB. So only the bound of
// one file refuses the archive. The body is the same in each run.
func pubOverFileBound() string {
	var body strings.Builder

	body.Grow(pubMaxFileBytes + 1<<20)

	block := sha256.Sum256([]byte("plugin archive noise"))
	for body.Len() < pubNoiseBytes {
		body.Write(block[:])
		block = sha256.Sum256(block[:])
	}

	body.WriteString(strings.Repeat("\x00", pubMaxFileBytes+1<<20-body.Len()))

	return body.String()
}

// pubSetWithArchive returns a set with one linux archive that holds data, and
// a checksums file and a signature that match it. Only the archive is wrong.
func pubSetWithArchive(t *testing.T, sg pgpfixture.Signer, data []byte) *pubSet {
	t.Helper()

	s := pubBuildSet(t, sg, pubLinux)
	s.archives[s.order[0]] = data
	s.resign(t, sg)

	return s
}

// TestPluginPublish_ChecksSignatureAndName checks the publish of a plugin
// archive set: a valid set is stored as a plugin release, and a set that fails
// a check is refused, with one denied audit entry that has a fixed reason, and
// with no release, no content key and no secret in the entry.
func TestPluginPublish_ChecksSignatureAndName(t *testing.T) {
	t.Parallel()

	t.Run("a valid set stores one release of kind plugin", testPluginPublishValid)
	t.Run("the repeat of a published version stores nothing more", testPluginPublishRepeat)
	t.Run("a version with other content is refused", testPluginPublishOtherContent)
	t.Run("a plugin and a provider of one name are two releases", testPluginPublishNotAProvider)

	for _, tc := range pubRefusalCases() {
		t.Run("removal: "+tc.guard+": "+tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			_, err := pubPublish(t, e, tc.build(t, sg))
			if !errors.Is(err, tc.err) {
				t.Fatalf("PublishPlugin = %v, want %v", err, tc.err)
			}

			pubAssertNothingStored(t, e, pubName)
		})

		t.Run("denial entry: "+tc.guard+": "+tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			s := tc.build(t, sg)
			_, err := pubPublish(t, e, s)

			d := pubDenial{want: tc.err, reason: tc.reason, text: pubRefusalText(tc), set: s, signer: sg}
			pubAssertDenied(t, e, err, d)

			if keys := e.listing(t, e.ids[acme], "staging"); len(keys) != 0 {
				t.Errorf("staged files after a refused publish: %v", keys)
			}
		})
	}

	t.Run("a namespace without a trusted key", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, false)
		sg := newSigner(t)

		s := pubBuildSet(t, sg, pubLinux)
		_, err := pubPublish(t, e, s)

		d := pubDenial{want: service.ErrNoKeys, reason: "no-signing-key", text: "", set: s, signer: sg}
		pubAssertDenied(t, e, err, d)
		pubAssertNothingStored(t, e, pubName)
	})

	t.Run("a role manifest is refused", testPluginPublishRoles)
	t.Run("hostile names and versions are refused at the boundary", testPluginPublishHostile)
	t.Run("a refused request with no namespace writes an installation entry", testPluginPublishNoNamespace)
}

// TestPluginPublish_ArchiveBoundsRefused calls PublishPlugin with an archive
// that breaks one bound of the archive check: the size of one file, the bound
// of the whole tar stream, the count of entries and a repeated entry name. Each
// row is refused with registry.ErrBadArchive, stores no release and no content
// key, and writes one denied entry with the reason "archive". Each row fails
// when its bound alone is removed.
func TestPluginPublish_ArchiveBoundsRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		archive func(t *testing.T) []byte
	}{
		{
			name: "per-file bound: one entry of 17 MiB",
			archive: func(t *testing.T) []byte {
				t.Helper()

				return pubTarGz(t, pubTarEntry{
					name: "pulumi-resource-" + pubName, body: pubOverFileBound(), typ: tar.TypeReg, link: "",
				})
			},
		},
		{
			// The tar walk ends cleanly before the padding, so only the bound of
			// the stream reads past the ratio bound.
			name: "stream bound: a tar stream padded past the ratio bound",
			archive: func(t *testing.T) []byte {
				t.Helper()

				return pubTarPadded(t, 8<<20)
			},
		},
		{
			name: "entry count bound: one entry more than the bound",
			archive: func(t *testing.T) []byte {
				t.Helper()

				entries := make([]pubTarEntry, 0, pubMaxEntries+1)
				for i := range pubMaxEntries + 1 {
					entries = append(entries, pubTarEntry{
						name: fmt.Sprintf("file-%04d", i), body: "x", typ: tar.TypeReg, link: "",
					})
				}

				return pubTarGz(t, entries...)
			},
		},
		{
			name: "repeated name: two regular entries of one name",
			archive: func(t *testing.T) []byte {
				t.Helper()

				return pubTarGz(t,
					pubTarEntry{name: "pulumi-resource-" + pubName, body: "first", typ: tar.TypeReg, link: ""},
					pubTarEntry{name: "pulumi-resource-" + pubName, body: "second", typ: tar.TypeReg, link: ""},
				)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			s := pubSetWithArchive(t, sg, tc.archive(t))
			_, err := pubPublish(t, e, s)

			// pubAssertDenied checks the error, one denied entry with the
			// reason "archive" and no secret, and that no release is stored.
			d := pubDenial{want: registry.ErrBadArchive, reason: "archive", text: "", set: s, signer: sg}
			pubAssertDenied(t, e, err, d)

			if n := len(e.aud.serverEntries()); n != 0 {
				t.Errorf("entries in the installation scope = %d, want 0", n)
			}
		})
	}
}

// testPluginPublishNoNamespace checks the refusal of a request whose namespace
// is not valid or does not exist: the publish is refused with the error of the
// request, and one denied entry goes to the installation scope with a fixed
// reason and no text of the request, because no namespace audit log exists.
// No namespace gets an entry.
func testPluginPublishNoNamespace(t *testing.T) {
	t.Parallel()

	type refusal struct {
		reason string
		want   error
	}

	for ns, rf := range map[namespace.Name]refusal{
		"nowhere": {"not-found", identity.ErrDenied},
		"../acme": {"invalid-request", registry.ErrInvalid},
		"ACME":    {"not-found", identity.ErrDenied},
	} {
		reason := rf.reason

		t.Run(string(ns), func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := pubStage(t, e, pubBuildSet(t, sg, pubLinux))
			req.Namespace, req.Name = ns, "Aws-Extra"

			before := len(auditEntries(e))

			_, err := e.svc.PublishPlugin(context.Background(), e.caller, req)
			if !errors.Is(err, rf.want) {
				t.Fatalf("PublishPlugin = %v, want %v", err, rf.want)
			}

			if n := len(auditEntries(e)) - before; n != 0 {
				t.Fatalf("entries in a namespace after the refusal = %d, want 0", n)
			}

			checkNoNamespaceEntry(t, e, ns, reason)
			pubAssertNothingStored(t, e, pubName)
		})
	}
}

// checkNoNamespaceEntry checks the one installation entry of a publish to ns
// that has no namespace record. A namespace that does not exist parsed, so its
// entry names it as text; a name that does not parse is in no entry. No entry
// holds the refused plugin name.
func checkNoNamespaceEntry(t *testing.T, e *env, ns namespace.Name, reason string) {
	t.Helper()

	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d, want 1", len(got))
	}

	en := got[0]
	text := fmt.Sprintf("%+v", en)

	if en.Outcome != audit.OutcomeDenied || en.Reason != reason ||
		en.Action != string(identity.ActionRegistryPublish) || en.Namespace != audit.ServerScope ||
		(reason == "invalid-request" && strings.Contains(text, string(ns))) || strings.Contains(text, "Aws-Extra") {
		t.Fatalf("entry = %+v, want a denied publish with the reason %q and no hostile request text", en, reason)
	}
}

// pubDenial is the denial that a refused publish must give: the error, the
// reason class of the denied entry, the set that was sent and its signer.
type pubDenial struct {
	want   error
	reason string
	text   string
	set    *pubSet
	signer pgpfixture.Signer
}

// pubAssertDenied checks that the refused publish wrote one denied entry with
// the fixed reason, and that the entry holds no byte of the files.
func pubAssertDenied(t *testing.T, e *env, err error, d pubDenial) {
	t.Helper()

	if !errors.Is(err, d.want) {
		t.Fatalf("PublishPlugin = %v, want %v", err, d.want)
	}

	if d.text != "" && !strings.Contains(err.Error(), d.text) {
		t.Fatalf("PublishPlugin = %q, want text %q", err.Error(), d.text)
	}

	entries := auditEntries(e)
	if len(entries) != 1 {
		t.Fatalf("audit entries: got %d, want 1", len(entries))
	}

	en := entries[0]
	if en.Outcome != audit.OutcomeDenied || en.Reason != d.reason ||
		en.Action != string(identity.ActionRegistryPublish) || en.Version != pubVersion ||
		en.Subject != subject || en.Namespace != acme {
		t.Fatalf("audit entry = %+v, want a denied publish with the reason %q", en, d.reason)
	}

	if en.Changes != nil {
		t.Errorf("the denied entry holds changes: %+v", en.Changes)
	}

	pubAssertNoSecrets(t, &en, d)
	pubAssertNothingStored(t, e, d.set.name)
}

// pubAssertNoSecrets checks that the denied entry holds no byte of the files
// of the set, no key and no signature.
func pubAssertNoSecrets(t *testing.T, en *audit.Entry, d pubDenial) {
	t.Helper()

	text := fmt.Sprintf("%+v", *en)
	s := d.set

	secrets := make([][]byte, 0, 3+len(s.order))
	secrets = append(secrets, s.sig, s.sums, d.signer.Key.Armored)

	for _, name := range s.order {
		secrets = append(secrets, s.archives[name])
	}

	for _, secret := range secrets {
		if len(secret) > 0 && strings.Contains(text, string(secret)) {
			t.Error("the denied entry holds the bytes of a file")
		}
	}

	if strings.Contains(text, "BEGIN PGP") {
		t.Error("the denied entry holds a key or a signature")
	}
}

func testPluginPublishValid(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	s := pubBuildSet(t, sg, pubLinux, pubDarwin)

	rel, err := pubPublish(t, e, s)
	if err != nil {
		t.Fatalf("PublishPlugin: %v", err)
	}

	if rel.Address != pubAddress(pubName) || rel.Version != pubVersion || rel.PublishedBy != subject {
		t.Fatalf("release = %+v", rel)
	}

	if rel.SumsFile != s.sumsName || rel.SignatureFile != s.sigName || rel.KeyFingerprint != sg.Key.Fingerprint ||
		len(rel.Protocols) != 0 || len(rel.Archives) != 2 {
		t.Fatalf("release fields = %+v", rel)
	}

	pubAssertArchives(t, s, rel)
	pubAssertStored(t, e, rel)
	pubAssertPublishEntry(t, e)
}

// pubAssertArchives checks the archives of a plugin release against the set
// that was published: no H1, the hash, the size, the name and the platforms.
func pubAssertArchives(t *testing.T, s *pubSet, rel registry.Release) {
	t.Helper()

	platforms := make([]string, 0, len(rel.Archives))

	for _, a := range rel.Archives {
		platforms = append(platforms, a.Platform)

		if a.H1 != "" || a.SHA256 != hashOf(s.archives[a.FileName]) || a.Size != int64(len(s.archives[a.FileName])) {
			t.Errorf("archive = %+v", a)
		}

		if a.FileName != registry.PluginArchiveName(pubName, pubVersion, a.Platform) {
			t.Errorf("archive name = %q", a.FileName)
		}
	}

	slices.Sort(platforms)

	if !slices.Equal(platforms, []string{pubDarwin, pubLinux}) {
		t.Errorf("platforms = %v", platforms)
	}
}

// pubAssertStored checks that the store holds rel as a plugin release, that a
// content key holds each file and that no staged file stays.
func pubAssertStored(t *testing.T, e *env, rel registry.Release) {
	t.Helper()

	got, err := e.store.Get(context.Background(), pubAddress(pubName), pubVersion)
	if err != nil || got.Address.Kind != registry.KindPlugin {
		t.Fatalf("stored release = %+v, %v", got, err)
	}

	// The content keys hold the checksums file, the signature file and each archive.
	if keys := e.listing(t, e.ids[acme], "sha256"); len(keys) != 4 {
		t.Errorf("content keys = %v, want 4", keys)
	}

	for _, h := range rel.FileHashes() {
		key, keyErr := registry.BlobKey(e.ids[acme], h)
		if keyErr != nil {
			t.Fatalf("BlobKey: %v", keyErr)
		}

		if !slices.Contains(e.listing(t, e.ids[acme], "sha256"), key.String()) {
			t.Errorf("no content key for %s", h)
		}
	}

	if keys := e.listing(t, e.ids[acme], "staging"); len(keys) != 0 {
		t.Errorf("staged files after the publish: %v", keys)
	}
}

// pubAssertPublishEntry checks that a valid publish wrote one publish entry
// that names the plugin release, and no denied entry.
func pubAssertPublishEntry(t *testing.T, e *env) {
	t.Helper()

	entries := pubPublishEntries(e)
	if len(entries) != 1 {
		t.Fatalf("publish entries = %d, want 1", len(entries))
	}

	if !slices.ContainsFunc(entries[0].Changes, func(c audit.Change) bool {
		return c.Key == "registry.release" && c.New == "plugin/"+pubName+"@"+pubVersion
	}) {
		t.Errorf("the publish entry does not name the plugin release: %+v", entries[0].Changes)
	}

	if n := len(auditEntries(e)); n != 0 {
		t.Errorf("denied entries after a valid publish = %d, want 0", n)
	}
}

func testPluginPublishRepeat(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	s := pubBuildSet(t, sg, pubLinux)

	first, err := pubPublish(t, e, s)
	if err != nil {
		t.Fatalf("first PublishPlugin: %v", err)
	}

	second, err := pubPublish(t, e, s)
	if err != nil || !second.SameContent(first) {
		t.Fatalf("repeat PublishPlugin = %+v, %v", second, err)
	}

	if n := len(pubPublishEntries(e)); n != 1 {
		t.Errorf("publish entries = %d, want 1", n)
	}
}

func testPluginPublishOtherContent(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	if _, err := pubPublish(t, e, pubBuildSet(t, sg, pubLinux)); err != nil {
		t.Fatalf("first PublishPlugin: %v", err)
	}

	before := e.listing(t, e.ids[acme], "sha256")

	_, err := pubPublish(t, e, pubBuildSet(t, sg, pubDarwin))
	if !errors.Is(err, registry.ErrVersionExists) {
		t.Fatalf("PublishPlugin of other content = %v, want ErrVersionExists", err)
	}

	if after := e.listing(t, e.ids[acme], "sha256"); !slices.Equal(before, after) {
		t.Errorf("content keys changed: %v, want %v", after, before)
	}

	entries := auditEntries(e)
	if len(entries) != 1 || entries[0].Reason != "version-exists" || entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("audit entries = %+v, want one denied entry with the reason version-exists", entries)
	}
}

func testPluginPublishNotAProvider(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	if _, err := e.publish(t, acme, buildSet(t, sg, pubName, pubVersion, "linux_amd64")); err != nil {
		t.Fatalf("provider publish: %v", err)
	}

	if _, err := pubPublish(t, e, pubBuildSet(t, sg, pubLinux)); err != nil {
		t.Fatalf("plugin publish: %v", err)
	}

	plug, err := e.store.Get(context.Background(), pubAddress(pubName), pubVersion)
	if err != nil || plug.Address.Kind != registry.KindPlugin ||
		plug.SumsFile != registry.PluginSumsName(pubName, pubVersion) {
		t.Fatalf("plugin = %+v, %v", plug, err)
	}

	prov, err := e.svc.Release(context.Background(), acme, pubName, pubVersion)
	if err != nil || prov.Address.Kind != registry.KindProvider ||
		prov.SumsFile != releasecheck.SumsName(pubName, pubVersion) {
		t.Fatalf("provider = %+v, %v", prov, err)
	}

	// The provider publish refuses a plugin set: the zip check and the names of
	// a provider fail it, so a plugin never becomes a provider.
	e2 := newEnv(t, false)
	e2.trust(t, acme, sg)

	_, err = e2.svc.Publish(context.Background(), e2.caller, service.PublishRequest{
		Namespace: acme, Name: pubName, Version: pubVersion, Protocols: []string{"5.0"},
		Files: pubStage(t, e2, pubBuildSet(t, sg, pubLinux)).Files,
	})
	if err == nil {
		t.Fatal("the provider publish accepted a plugin set")
	}
}

func testPluginPublishRoles(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	s := pubBuildSet(t, sg, pubLinux)
	req := pubStage(t, e, s)

	st, err := e.svc.Stage(context.Background(), e.caller, acme, strings.NewReader(`{"supported_protocols":["5.0"]}`))
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}

	req.Files = append(
		req.Files,
		service.StagedFile{Role: service.RoleManifest, Name: "manifest.json", Token: st.Token},
	)

	if _, err = e.svc.PublishPlugin(context.Background(), e.caller, req); !errors.Is(err, service.ErrBadRequest) {
		t.Fatalf("PublishPlugin with a manifest = %v, want ErrBadRequest", err)
	}

	entries := auditEntries(e)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason != "request" {
		t.Fatalf("audit entries = %+v, want one denied entry with the reason request", entries)
	}

	pubAssertNothingStored(t, e, pubName)

	req.Files = req.Files[:len(req.Files)-1]
	req.Files[2].Role = "binary"

	if _, err = e.svc.PublishPlugin(context.Background(), e.caller, req); !errors.Is(err, service.ErrBadRequest) {
		t.Fatalf("PublishPlugin with an unknown role = %v, want ErrBadRequest", err)
	}
}

func testPluginPublishHostile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		plugin  string
		version string
	}{
		{"upper case name", "Aws-Extra", pubVersion},
		{"leading dash", "-aws", pubVersion},
		{"trailing dash", "aws-", pubVersion},
		{"double dash", "aws--extra", pubVersion},
		{"path segment", "../aws", pubVersion},
		{"slash", "aws/extra", pubVersion},
		{"nul byte", "aws\x00extra", pubVersion},
		{"line break", "aws\nextra", pubVersion},
		{"empty name", "", pubVersion},
		{"too long name", strings.Repeat("a", 65), pubVersion},
		{"version with a path", pubName, "1.0.0/../x"},
		{"version with a nul byte", pubName, "1.0.0\x00"},
		{"version without a patch", pubName, "1.0"},
		{"version with a v", pubName, "v1.0.0"},
		{"too long version", pubName, "1.0.0-" + strings.Repeat("a", 80)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := pubStage(t, e, pubBuildSet(t, sg, pubLinux))
			req.Name, req.Version = tc.plugin, tc.version

			_, err := e.svc.PublishPlugin(context.Background(), e.caller, req)
			if !errors.Is(err, registry.ErrInvalid) {
				t.Fatalf("PublishPlugin = %v, want ErrInvalid", err)
			}

			pubAssertRequestDenied(t, e, tc.plugin, tc.version)
		})
	}
}

// pubAssertRequestDenied checks that a request with a hostile plugin name or
// version wrote one denied entry with the reason request, that the entry holds
// no hostile text of the request, and that no publish entry was written.
func pubAssertRequestDenied(t *testing.T, e *env, plugin, version string) {
	t.Helper()

	entries := auditEntries(e)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason != "request" {
		t.Fatalf("audit entries = %+v, want one denied entry with the reason request", entries)
	}

	// The entry never holds the hostile text of the request: it keeps a
	// version only when the version is valid.
	text := fmt.Sprintf("%+v", entries[0])
	if plugin != "" && plugin != pubName && strings.Contains(text, plugin) {
		t.Errorf("the denied entry holds the plugin name of the request: %s", text)
	}

	if version != pubVersion && strings.Contains(text, version) {
		t.Errorf("the denied entry holds the version of the request: %s", text)
	}

	if len(pubPublishEntries(e)) != 0 {
		t.Error("a publish entry was written")
	}
}
