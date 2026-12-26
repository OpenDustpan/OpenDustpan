package fileset_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/source/fileset"
)

func TestConvertHostile(t *testing.T) {
	t.Parallel()

	main := file("main.tf", "x")
	withPAX := func(key string) member {
		m := file("a", "x")
		m.hdr.Format = tar.FormatPAX
		m.hdr.PAXRecords = map[string]string{key: "1"}

		return m
	}

	cases := map[string]struct {
		members []member
		reason  string
	}{
		"absolute path":           {[]member{file("/etc/passwd", "x")}, "path"},
		"parent path":             {[]member{file("../x", "x")}, "path"},
		"parent part":             {[]member{file("a/../../x", "x")}, "path"},
		"dot part":                {[]member{file("./a", "x")}, "path"},
		"empty part":              {[]member{file("a//b", "x")}, "path"},
		"backslash":               {[]member{file(`a\b`, "x")}, "path"},
		"control character":       {[]member{file("a\nb", "x")}, "path"},
		"C1 control character":    {[]member{file("a\u0085b", "x")}, "path"},
		"not UTF-8":               {[]member{file("a\xffb", "x")}, "path"},
		"long part":               {[]member{file(strings.Repeat("a", 256), "x")}, "path"},
		"long path":               {[]member{file(strings.Repeat(strings.Repeat("a", 99)+"/", 41)+"x", "x")}, "path"},
		"deep path":               {[]member{file(strings.Repeat("a/", 64)+"x", "x")}, "path"},
		"duplicate file":          {[]member{main, file("main.tf", "y")}, "another entry"},
		"file and link":           {[]member{main, link("main.tf", "a"), file("a", "")}, "another entry"},
		"file and directory":      {[]member{main, dir("main.tf")}, "another entry"},
		"duplicate directory":     {[]member{dir("a"), dir("a")}, "another entry"},
		"directory path":          {[]member{dir("../a")}, "directory"},
		"below a file":            {[]member{file("a", "x"), file("a-b", "x"), file("a/b", "x")}, "below"},
		"directory below a file":  {[]member{file("a", "x"), dir("a/b")}, "below"},
		"below a link":            {[]member{dir("d"), file("d/x", ""), link("m", "d"), file("m/y", "x")}, "below"},
		"hard link":               {[]member{main, special(tar.TypeLink)}, "is not a file"},
		"character device":        {[]member{special(tar.TypeChar)}, "is not a file"},
		"block device":            {[]member{special(tar.TypeBlock)}, "is not a file"},
		"FIFO":                    {[]member{special(tar.TypeFifo)}, "is not a file"},
		"extended attribute":      {[]member{withPAX("SCHILY.xattr.security.capability")}, "extended header"},
		"absolute target":         {[]member{link("l", "/etc/passwd")}, "relative"},
		"target with dot":         {[]member{main, link("l", "./main.tf")}, "relative"},
		"target with late parent": {[]member{main, file("a/b", ""), link("l", "a/../main.tf")}, "relative"},
		"target with end slash":   {[]member{file("a/b", ""), link("l", "a/")}, "relative"},
		"parent target with end slash": {
			[]member{file("c/x", ""), link("a/l", "../")}, "relative",
		},
		"target with control":       {[]member{main, link("l", "main\n.tf")}, "relative"},
		"target leaves the tree":    {[]member{main, link("a/l", "../../main.tf")}, "target"},
		"target is the root":        {[]member{main, link("a/l", "..")}, "target"},
		"target is itself":          {[]member{link("l", "l")}, "target"},
		"target is above":           {[]member{link("a/b/l", "../../a")}, "target"},
		"target is missing":         {[]member{link("l", "nothing")}, "target"},
		"target is a link":          {[]member{main, link("l", "main.tf"), link("m", "l")}, "target"},
		"target goes through link":  {[]member{file("d/x", ""), link("l", "d"), link("m", "l/x")}, "target"},
		"target is an empty folder": {[]member{dir("d"), link("l", "d")}, "target"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			set, _, err := convert(t, archiveOf(t, tc.members...), fileset.DefaultLimits())
			if !errors.Is(err, fileset.ErrArchive) || set != nil {
				t.Fatalf("Convert = %v, want ErrArchive", err)
			}

			if !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error = %q, want a reason with %q", err, tc.reason)
			}

			if strings.Contains(err.Error(), "main") || strings.Contains(err.Error(), "passwd") {
				t.Errorf("error %q holds the path of an entry", err)
			}
		})
	}
}

func TestConvertStreamHostile(t *testing.T) {
	t.Parallel()

	raw := tarOf(t, file("a", "x"))
	good := gzipped(t, raw)
	badSum := bytes.Clone(good)

	dirtyPadding := bytes.Clone(raw)
	dirtyPadding[1000] = 1

	// The first two blocks of an entry with an extended header are that header.
	pax := tarOf(t, file("é", "x"))

	// The tar writer drops the records of a sparse file, so the test writes them
	// with another name of the same length and then changes the name.
	sparse := file("a", "x")
	sparse.hdr.Format = tar.FormatPAX
	sparse.hdr.PAXRecords = map[string]string{
		"XXX.sparse.map": "0,1", "XXX.sparse.numblocks": "1", "XXX.sparse.size": "1000000",
	}
	sparseRaw := bytes.ReplaceAll(tarOf(t, sparse), []byte("XXX.sparse"), []byte("GNU.sparse"))

	if hdr, err := tar.NewReader(bytes.NewReader(sparseRaw)).Next(); err != nil || hdr.Size != 1000000 {
		t.Fatalf("the sparse archive is not one: %+v, %v", hdr, err)
	}

	badSum[len(badSum)-5] ^= 1

	cases := map[string][]byte{
		"empty":                {},
		"no gzip":              raw,
		"no tar":               gzipped(t, bytes.Repeat([]byte("x"), 2048)),
		"cut stream":           good[:len(good)-9],
		"cut tar":              gzipped(t, raw[:512]),
		"no padding":           gzipped(t, raw[:513]),
		"no end":               gzipped(t, raw[:1024]),
		"one end block":        gzipped(t, raw[:1536]),
		"empty stream":         gzipped(t, nil),
		"data in the padding":  gzipped(t, dirtyPadding),
		"header with no entry": gzipped(t, append(bytes.Clone(raw[:1024]), pax[:1024]...)),
		"sparse file":          gzipped(t, sparseRaw),
		"wrong sum":            badSum,
		"data after the end":   gzipped(t, append(bytes.Clone(raw), 0, 0, 1)),
		"second stream":        append(bytes.Clone(good), good...),
		"empty second stream":  append(bytes.Clone(good), gzipped(t, nil)...),
		"data after gzip":      append(bytes.Clone(good), 0),
	}

	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, _, err := convert(t, archive, fileset.DefaultLimits()); !errors.Is(err, fileset.ErrArchive) {
				t.Errorf("Convert = %v, want ErrArchive", err)
			}
		})
	}

	padded := gzipped(t, append(bytes.Clone(raw), make([]byte, 9000)...))
	if _, _, err := convert(t, padded, fileset.DefaultLimits()); err != nil {
		t.Errorf("Convert of an archive with zero padding: %v", err)
	}
}

func TestConvertLimits(t *testing.T) {
	t.Parallel()

	members := []member{file("a/x", "12345"), file("b", "123"), dir("c"), link("l", "b")}
	archive := archiveOf(t, members...)

	set, _, err := convert(t, archive, fileset.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}

	// Three files and links, the directory of the archive and the parent "a".
	exact := fileset.Limits{Manifest: int64(len(set.Manifest())), Content: 8, File: 5, Entries: 5}
	if _, _, err = convert(t, archive, exact); err != nil {
		t.Errorf("Convert at each limit: %v", err)
	}

	cases := map[string]func(*fileset.Limits){
		"manifest": func(l *fileset.Limits) { l.Manifest-- },
		"content":  func(l *fileset.Limits) { l.Content-- },
		"file":     func(l *fileset.Limits) { l.File-- },
		"entries":  func(l *fileset.Limits) { l.Entries-- },
		"zero":     func(l *fileset.Limits) { *l = fileset.Limits{Manifest: 0, Content: 0, File: 0, Entries: 0} },
	}

	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := exact
			change(&l)

			if _, _, err := convert(t, archive, l); !errors.Is(err, fileset.ErrLimit) {
				t.Errorf("Convert = %v, want ErrLimit", err)
			}
		})
	}

	t.Run("implicit directories", func(t *testing.T) {
		t.Parallel()

		l := fileset.DefaultLimits()
		l.Entries = 3

		if _, _, err := convert(t, archiveOf(t, file("a/b/c/x", "")), l); !errors.Is(err, fileset.ErrLimit) {
			t.Errorf("Convert = %v, want ErrLimit", err)
		}
	})
}

// TestConvertCountsEachEntry sends one directory many times: the limit counts
// each entry, also one that adds no path.
func TestConvertCountsEachEntry(t *testing.T) {
	t.Parallel()

	l := fileset.DefaultLimits()
	l.Entries = 10
	members := slices.Repeat([]member{dir("a")}, 11)

	if _, _, err := convert(t, archiveOf(t, members...), l); !errors.Is(err, fileset.ErrLimit) {
		t.Errorf("Convert = %v, want ErrLimit", err)
	}
}

// TestConvertSpool checks that a file above a limit does not reach the spool.
func TestConvertSpool(t *testing.T) {
	t.Parallel()

	archive := archiveOf(t, file("a", "1234"), file("b", "12345"))

	cases := map[string]fileset.Limits{
		"file":    {Manifest: 1 << 20, Content: 100, File: 4, Entries: 10},
		"content": {Manifest: 1 << 20, Content: 8, File: 100, Entries: 10},
	}

	for name, l := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var spooled counter

			_, err := fileset.Convert(bytes.NewReader(archive), &spooled, io.Discard, producer(), l)
			if !errors.Is(err, fileset.ErrLimit) || spooled.n != 4 {
				t.Errorf("Convert = %v with %d bytes in the spool, want ErrLimit with 4", err, spooled.n)
			}
		})
	}
}

// counter is a spool that only counts.
type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))

	return len(p), nil
}

func (*counter) ReadAt([]byte, int64) (int, error) { return 0, io.EOF }

// TestConvertExpands sends small archives that expand to much more than the
// limits.
func TestConvertExpands(t *testing.T) {
	t.Parallel()

	l := fileset.Limits{Manifest: 1 << 20, Content: 1 << 20, File: 1 << 20, Entries: 10}
	big := strings.Repeat("\x00", 8<<20)

	cases := map[string][]byte{
		"one file":       archiveOf(t, file("a", big)),
		"after the tar":  gzipped(t, append(tarOf(t, file("a", "x")), big...)),
		"without header": gzipped(t, []byte(big)),
	}

	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var spooled counter

			_, err := fileset.Convert(bytes.NewReader(archive), &spooled, io.Discard, producer(), l)
			if !errors.Is(err, fileset.ErrLimit) {
				t.Errorf("Convert = %v, want ErrLimit", err)
			}

			if spooled.n > l.Content {
				t.Errorf("the spool got %d bytes, above the limit", spooled.n)
			}
		})
	}
}

func TestConvertProducer(t *testing.T) {
	t.Parallel()

	for _, p := range []fileset.Producer{{Name: "", Version: "1"}, {Name: "a", Version: ""}, {Name: "a\nb", Version: "1"}} {
		_, err := fileset.Convert(bytes.NewReader(archiveOf(t)), spool(t), io.Discard, p, fileset.DefaultLimits())
		if !errors.Is(err, fileset.ErrArchive) {
			t.Errorf("Convert with the producer %+v = %v, want ErrArchive", p, err)
		}
	}
}

// TestReadHostile gives Read manifests that no Convert made, each one with a
// correct digest.
func TestReadHostile(t *testing.T) {
	t.Parallel()

	made, _ := mustConvert(t, file("a", "x"), file("b/c", "y"), link("l", "a"))
	good := string(made.Manifest())
	replace := func(from, to string) string {
		out := strings.Replace(good, from, to, 1)
		if out == good {
			t.Fatalf("the manifest does not hold %s", from)
		}

		return out
	}
	hash := hashOf([]byte("x"))
	moved := replace(`"schemaVersion":1,`, "")

	cases := map[string]struct{ raw, reason string }{
		"empty":                {"", "form"},
		"null":                 {"null", "version"},
		"white space":          {good + "\n", "canonical"},
		"second value":         {good + "{}", "canonical"},
		"other order":          {strings.Replace(moved, `{`, `{"schemaVersion":1,`, 1), "canonical"},
		"duplicate name":       {replace(`"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`), "canonical"},
		"name in another case": {replace(`"schemaVersion"`, `"SchemaVersion"`), "canonical"},
		"unknown field":        {replace(`"schemaVersion":1`, `"schemaVersion":1,"x":1`), "form of a manifest"},
		"unknown entry field":  {replace(`"mode":"file"`, `"mode":"file","owner":0`), "form of entries"},
		"other version":        {replace(`"schemaVersion":1`, `"schemaVersion":2`), "version"},
		"other media type":     {replace(`manifest.v1`, `manifest.v2`), "media type"},
		"mount":                {replace(`"mounts":[]`, `"mounts":[{}]`), "has a mount"},
		"no mounts":            {replace(`"mounts":[],`, ``), "canonical"},
		"entries null": {
			replace(good[strings.Index(good, `[`):strings.Index(good, `,"mediaType"`)], `null`),
			"form of entries",
		},
		"entry null": {replace(`"entries":[`, `"entries":[null,`), "path"},
		"producer":   {replace(`"name":"test"`, `"name":""`), "producer"},
		"tar size":   {replace(`"size":`+tarSizeText(t, made), `"size":1`), "tar file"},
		"tar hash": {
			replace(good[strings.LastIndex(good, `"sha256":"`)+10:][:64], strings.Repeat("G", 64)),
			"tar file",
		},
		"upper case hash":       {replace(hash, strings.ToUpper(hash)), "is a file with values"},
		"short hash":            {replace(hash, hash[:62]), "is a file with values"},
		"link with a hash":      {replace(`"path":"l",`, `"path":"l","sha256":"`+hash+`",`), "with a content"},
		"unknown mode":          {replace(`"mode":"file"`, `"mode":"setuid"`), "unknown mode"},
		"negative size":         {replace(`"size":1`, `"size":-1`), "is a file with values"},
		"size as a fraction":    {replace(`"size":1`, `"size":1.5`), "form of entries"},
		"file with no size":     {replace(`,"size":1`, ``), "tar file"},
		"link with a size":      {replace(`"mode":"symlink"`, `"mode":"symlink","size":1`), "with a content"},
		"file with a target":    {replace(`"size":1`, `"size":1,"target":"a"`), "is a file with values"},
		"parent path":           {replace(`"path":"a"`, `"path":"../a"`), "path"},
		"absolute path":         {replace(`"path":"a"`, `"path":"/a"`), "path"},
		"control character":     {replace(`"path":"a"`, `"path":"a\u0000"`), "path"},
		"not UTF-8":             {replace(`"name":"test"`, "\"name\":\"\xff\""), "canonical"},
		"paths not in order":    {replace(`"path":"a"`, `"path":"z"`), "not in order"},
		"duplicate path":        {replace(`"path":"b/c"`, `"path":"a"`), "not in order"},
		"below a file":          {replace(`"path":"b/c"`, `"path":"a/c"`), "below"},
		"target leaves":         {replace(`"target":"a"`, `"target":"../a"`), "whose target"},
		"absolute target":       {replace(`"target":"a"`, `"target":"/etc"`), "relative"},
		"target is a link":      {replace(`"target":"a"`, `"target":"l"`), "whose target"},
		"target does not exist": {replace(`"target":"a"`, `"target":"x"`), "whose target"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			set, err := fileset.Read([]byte(tc.raw), digest([]byte(tc.raw)), fileset.DefaultLimits())
			if !errors.Is(err, fileset.ErrCorrupt) || set != nil {
				t.Fatalf("Read = %v, want ErrCorrupt", err)
			}

			if !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error = %q, want a reason with %q", err, tc.reason)
			}
		})
	}
}

func TestReadDigest(t *testing.T) {
	t.Parallel()

	made, _ := mustConvert(t, file("a", "x"))
	bare := strings.TrimPrefix(made.Digest(), "sha256:")

	for _, d := range []string{"", bare, digest(nil), strings.ToUpper(made.Digest())} {
		_, err := fileset.Read(made.Manifest(), d, fileset.DefaultLimits())
		if !errors.Is(err, fileset.ErrCorrupt) {
			t.Errorf("Read with the digest %q = %v, want ErrCorrupt", d, err)
		}
	}
}

// TestReadManyEntries checks that Read stops at the limit, before it has read
// all entries of a small manifest.
func TestReadManyEntries(t *testing.T) {
	t.Parallel()

	made, _ := mustConvert(t)
	raw := []byte(strings.Replace(string(made.Manifest()), `[]`, `[`+strings.Repeat(`{},`, 100)+`{}]`, 1))
	l := fileset.DefaultLimits()
	l.Entries = 100

	if _, err := fileset.Read(raw, digest(raw), l); !errors.Is(err, fileset.ErrLimit) {
		t.Errorf("Read = %v, want ErrLimit", err)
	}
}

func tarSizeText(t *testing.T, s *fileset.Set) string {
	t.Helper()

	out, err := json.Marshal(s.TarSize())
	if err != nil {
		t.Fatal(err)
	}

	return string(out)
}

func TestReadLimits(t *testing.T) {
	t.Parallel()

	made, _ := mustConvert(t, file("a", "12345"), file("b/c", "123"))
	exact := fileset.Limits{Manifest: int64(len(made.Manifest())), Content: 8, File: 5, Entries: 3}

	if _, err := fileset.Read(made.Manifest(), made.Digest(), exact); err != nil {
		t.Errorf("Read at each limit: %v", err)
	}

	cases := map[string]func(*fileset.Limits){
		"manifest":    func(l *fileset.Limits) { l.Manifest-- },
		"content":     func(l *fileset.Limits) { l.Content-- },
		"file":        func(l *fileset.Limits) { l.File-- },
		"directories": func(l *fileset.Limits) { l.Entries-- },
		"entries":     func(l *fileset.Limits) { l.Entries = 1 },
	}

	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := exact
			change(&l)

			if _, err := fileset.Read(made.Manifest(), made.Digest(), l); !errors.Is(err, fileset.ErrLimit) {
				t.Errorf("Read = %v, want ErrLimit", err)
			}
		})
	}
}

func TestUnpackHostile(t *testing.T) {
	t.Parallel()

	set, raw := mustConvert(t, file("a", "x"), script("b", "y"), link("l", "a"))
	other, otherTar := mustConvert(t, file("a", "z"), script("b", "y"), link("l", "a"))

	if set.Digest() == other.Digest() {
		t.Fatal("two trees have one digest")
	}

	flip := func(at int) []byte {
		out := bytes.Clone(raw)
		out[at] ^= 1

		return out
	}

	cases := map[string][]byte{
		"empty":           {},
		"other tar file":  otherTar,
		"name":            flip(0),
		"mode":            flip(106),
		"owner":           flip(114),
		"unused byte":     flip(510),
		"content":         flip(512),
		"content padding": flip(1000),
		"type":            flip(1024 + 156),
		"link target":     flip(2048 + 157),
		"end":             flip(len(raw) - 1),
		"cut header":      raw[:100],
		"cut content":     raw[:512],
		"cut end":         raw[:len(raw)-1],
		"byte after":      append(bytes.Clone(raw), 0),
	}

	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := set.Unpack(bytes.NewReader(data), openRoot(t)); !errors.Is(err, fileset.ErrCorrupt) {
				t.Errorf("Unpack = %v, want ErrCorrupt", err)
			}
		})
	}

	t.Run("each byte", func(t *testing.T) {
		t.Parallel()

		// Each fifth byte, and one root for each: a change of any byte fails.
		for at := 0; at < len(raw); at += 5 {
			if err := set.Unpack(bytes.NewReader(flip(at)), openRoot(t)); !errors.Is(err, fileset.ErrCorrupt) {
				t.Fatalf("Unpack with a change at byte %d = %v, want ErrCorrupt", at, err)
			}
		}
	})
}

// TestUnpackLastChecks removes one agreement at a time from a forged set, so
// that only one check can refuse it.
func TestUnpackLastChecks(t *testing.T) {
	t.Parallel()

	raw := fileset.TarOf(fileAt("a"), "x")
	longer := append(bytes.Clone(raw), 0)
	// The mode 0645 with the hash of that tar file.
	otherHeader := bytes.Clone(raw)
	otherHeader[106] = '5'

	otherPadding := bytes.Clone(raw)
	otherPadding[1000] = 1

	otherHash := fileAt("a")
	otherHash[0].SHA256 = hashOf([]byte("y"))

	cases := map[string]struct {
		set *fileset.Set
		raw []byte
		ok  bool
	}{
		"all agree":          {fileset.Forge(fileAt("a"), nil, hashOf(raw)), raw, true},
		"hash of the tar":    {fileset.Forge(fileAt("a"), nil, hashOf(nil)), raw, false},
		"hash of the file":   {fileset.Forge(otherHash, nil, hashOf(raw)), raw, false},
		"header":             {fileset.Forge(fileAt("a"), nil, hashOf(otherHeader)), otherHeader, false},
		"padding":            {fileset.Forge(fileAt("a"), nil, hashOf(otherPadding)), otherPadding, false},
		"byte after the end": {fileset.Forge(fileAt("a"), nil, hashOf(longer)), longer, false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tc.set.Unpack(bytes.NewReader(tc.raw), openRoot(t))
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, fileset.ErrCorrupt)) {
				t.Errorf("Unpack = %v, want success %v or ErrCorrupt", err, tc.ok)
			}
		})
	}
}

// fileAt returns one file with the content "x".
func fileAt(path string) []fileset.Entry {
	return []fileset.Entry{{Path: path, Mode: fileset.File, Size: 1, SHA256: hashOf([]byte("x")), Target: ""}}
}

// unpackForged unpacks a set that no check saw, with the tar file that it
// expects.
func unpackForged(root *os.Root, entries []fileset.Entry, dirs []string, body string) error {
	raw := fileset.TarOf(entries, body)

	return fileset.Forge(entries, dirs, hashOf(raw)).Unpack(bytes.NewReader(raw), root)
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Lstat(%q) = %v, want no file", path, err)
	}
}

// TestUnpackWriteLayer sends hostile paths to the write step, as if Read had no
// checks, and a root that is not empty.
func TestUnpackWriteLayer(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		entries []fileset.Entry
		dirs    []string
		// link is the name of a link to "../outside" that is in the root before.
		link string
	}{
		"file outside":        {fileAt("../outside"), nil, ""},
		"absolute file":       {fileAt("/outside"), nil, ""},
		"directory outside":   {nil, []string{"../outside"}, ""},
		"file is a link":      {fileAt("a"), nil, "a"},
		"directory is a link": {fileAt("d/a"), []string{"d"}, "d"},
		"file through a link": {fileAt("d/a"), nil, "d"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := openRoot(t)
			if tc.link != "" {
				if err := root.Symlink("../outside", tc.link); err != nil {
					t.Fatal(err)
				}
			}

			body := strings.Repeat("x", len(tc.entries))
			if err := unpackForged(root, tc.entries, tc.dirs, body); err == nil {
				t.Error("Unpack = nil, want an error")
			}

			mustNotExist(t, filepath.Join(root.Name(), "..", "outside"))
		})
	}
}

// TestUnpackExistingLink checks that a file never goes through a link inside
// the root.
func TestUnpackExistingLink(t *testing.T) {
	t.Parallel()

	root := openRoot(t)
	if err := root.Symlink("b", "a"); err != nil {
		t.Fatal(err)
	}

	if err := unpackForged(root, fileAt("a"), nil, "x"); !errors.Is(err, os.ErrExist) {
		t.Errorf("Unpack = %v, want ErrExist", err)
	}

	mustNotExist(t, filepath.Join(root.Name(), "b"))
}

// TestUnpackLinkLayer sends hostile targets to the write step. Each target is
// there, so only the containment refuses it.
func TestUnpackLinkLayer(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"../outside", "/etc/passwd"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			root := openRoot(t)
			if err := os.WriteFile(filepath.Join(root.Name(), "..", "outside"), nil, 0o600); err != nil {
				t.Fatal(err)
			}

			entries := []fileset.Entry{{Path: "l", Mode: fileset.Symlink, Size: 0, SHA256: "", Target: target}}
			if err := unpackForged(root, entries, nil, ""); !errors.Is(err, fileset.ErrCorrupt) {
				t.Errorf("Unpack = %v, want ErrCorrupt", err)
			}

			mustNotExist(t, filepath.Join(root.Name(), "l"))
		})
	}
}
