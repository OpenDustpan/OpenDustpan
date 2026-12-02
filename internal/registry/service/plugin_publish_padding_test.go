package service_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	// paddedArchiveBytes is the size of a padded archive that unpacks to one
	// 17-byte file, the body paddedFileBody.
	paddedArchiveBytes = 8_388_620
	// paddedFileBody is the 17-byte file of the padded archive.
	paddedFileBody = "seventeen bytes!!"
	// gzipHeaderExtraLen is the size of the length field of the gzip extra field.
	gzipHeaderExtraLen = 2
)

// emptyGzipMember returns one gzip member with no data: 20 bytes.
func emptyGzipMember(t *testing.T) []byte {
	t.Helper()

	return pubGzip(t, nil)
}

// tarOf returns the tar stream inside the gzip stream of a valid plugin
// archive that holds body.
func tarOf(t *testing.T, body string) []byte {
	t.Helper()

	gz, err := gzip.NewReader(bytes.NewReader(pubPlugin(t, body)))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}

	data, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("read the tar stream: %v", err)
	}

	return data
}

// gzipWithExtra returns the gzip member of data with an extra header field of n
// bytes, or with no extra field when n is negative. The field adds n+2 bytes.
func gzipWithExtra(t *testing.T, data []byte, n int) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	if n >= 0 {
		gz.Extra = make([]byte, n)
	}

	if _, err := gz.Write(data); err != nil {
		t.Fatalf("gzip: %v", err)
	}

	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	return buf.Bytes()
}

// paddedArchive returns an archive that unpacks to one 17-byte file, padded
// with empty gzip members: one gzip member with a tar archive of the file,
// then empty gzip members up to exactly paddedArchiveBytes. The extra header
// field of the first member makes the size exact.
func paddedArchive(t *testing.T) []byte {
	t.Helper()

	return paddedArchiveOfSize(t, paddedArchiveBytes)
}

// paddedArchiveOfSize is paddedArchive for an archive of exactly size bytes.
// The first member is the shortest member of the file, size is at least its
// length. The rest of the division of the missing bytes by the length of an
// empty member (20) is made up with the extra field of the first member: the
// field adds its content and two bytes of length. A rest of 2 is made up with a
// field of 20 bytes (22 bytes, which is 2 modulo 20).
func paddedArchiveOfSize(t *testing.T, size int) []byte {
	t.Helper()

	tarData := tarOf(t, paddedFileBody)
	empty := emptyGzipMember(t)

	rest := (size - len(gzipWithExtra(t, tarData, -1))) % len(empty)

	extra := -1

	switch {
	case rest == 0:
	case rest > gzipHeaderExtraLen:
		extra = rest - gzipHeaderExtraLen
	default:
		extra = rest + len(empty) - gzipHeaderExtraLen
	}

	first := gzipWithExtra(t, tarData, extra)

	var buf bytes.Buffer

	buf.Grow(size)
	buf.Write(first)

	for buf.Len() < size {
		buf.Write(empty)
	}

	if buf.Len() != size {
		t.Fatalf("padded archive = %d bytes, want %d", buf.Len(), size)
	}

	return buf.Bytes()
}

// TestPaddedArchive_SizeForEachRest proves the builder of the padded archive for
// each rest of the missing bytes modulo the length of an empty member, among
// them the rest of 2.
func TestPaddedArchive_SizeForEachRest(t *testing.T) {
	t.Parallel()

	base := len(gzipWithExtra(t, tarOf(t, paddedFileBody), -1))
	member := len(emptyGzipMember(t))

	for rest := range member {
		size := base + 3*member + rest
		if got := len(paddedArchiveOfSize(t, size)); got != size {
			t.Fatalf("rest %d: padded archive = %d bytes, want %d", rest, got, size)
		}
	}
}

// TestCheckPluginArchive_RefusesTrailingGzipData checks the check of
// checkPluginArchive alone that the archive is one gzip member and nothing
// more. Each hostile case is refused with registry.ErrBadArchive. The padded
// archive unpacks to 17 bytes, so the size bound and the ratio bound do not
// refuse it. Each case fails when the check is removed.
func TestCheckPluginArchive_RefusesTrailingGzipData(t *testing.T) {
	t.Parallel()

	name := "pulumi-resource-" + pubName + ".tar.gz"

	if err := service.PluginArchiveCheck(name, pubPlugin(t, paddedFileBody)); err != nil {
		t.Fatalf("an archive of one member = %v, want nil", err)
	}

	tests := []struct {
		name  string
		build func(t *testing.T) []byte
	}{
		{"padded with empty gzip members to 8,388,620 bytes", paddedArchive},
		{"one empty gzip member after the archive", func(t *testing.T) []byte {
			t.Helper()

			return append(pubPlugin(t, paddedFileBody), emptyGzipMember(t)...)
		}},
		{"trailing garbage after the archive", func(t *testing.T) []byte {
			t.Helper()

			return append(pubPlugin(t, paddedFileBody), []byte("trailing garbage")...)
		}},
		{"one zero byte after the archive", func(t *testing.T) []byte {
			t.Helper()

			return append(pubPlugin(t, paddedFileBody), 0)
		}},
		{"one valid second member after the archive", func(t *testing.T) []byte {
			t.Helper()

			return append(pubPlugin(t, paddedFileBody), pubPlugin(t, "a second plugin")...)
		}},
	}

	for _, tc := range tests {
		t.Run("guard: "+tc.name, func(t *testing.T) {
			t.Parallel()

			data := tc.build(t)

			err := service.PluginArchiveCheck(name, data)
			if !errors.Is(err, registry.ErrBadArchive) ||
				!strings.Contains(err.Error(), "after its first gzip member") {
				t.Fatalf(
					"archive of %d bytes = %v, want ErrBadArchive for bytes after the first member",
					len(data),
					err,
				)
			}
		})
	}
}

// TestPluginPublish_TrailingGzipMemberDenied publishes a signed set whose
// archive has one empty gzip member after it. The publish is refused with one
// denied audit entry with the reason archive, and nothing is stored. It fails
// when the check of the trailing bytes is removed.
func TestPluginPublish_TrailingGzipMemberDenied(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	data := append(pubPlugin(t, paddedFileBody), emptyGzipMember(t)...)
	s := pubSetWithArchive(t, sg, data)

	_, err := pubPublish(t, e, s)

	pubAssertDenied(t, e, err, pubDenial{
		want: registry.ErrBadArchive, reason: "archive", text: "after its first gzip member", set: s, signer: sg,
	})
}
