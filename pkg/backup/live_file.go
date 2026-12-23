package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/registry"
)

// LiveFileKind says what a file of the live blob store holds.
type LiveFileKind string

// The kinds of a live file, in the order in which an answer names them: a
// lost state comes first.
const (
	// LiveFileState is a state version of an OpenTofu workspace.
	LiveFileState LiveFileKind = "state"
	// LiveFileCheckpoint is the state of a Pulumi stack that an update saved.
	LiveFileCheckpoint LiveFileKind = "checkpoint"
	// LiveFileJournal is a journal batch of a Pulumi update.
	LiveFileJournal LiveFileKind = "journal"
	// LiveFileItemKey is a wrapped item key.
	LiveFileItemKey LiveFileKind = "item-key"
	// LiveFilePlan is a part of a job plan.
	LiveFilePlan LiveFileKind = "plan"
	// LiveFileJobLog is a chunk of a job log.
	LiveFileJobLog LiveFileKind = "job-log"
	// LiveFileRegistry is a file of a registry release.
	LiveFileRegistry LiveFileKind = "registry"
	// LiveFileOther is a file under a key of no known form.
	LiveFileOther LiveFileKind = "other"
)

// rank returns the place of k in the order in which an answer names the files.
func (k LiveFileKind) rank() int {
	return slices.Index([]LiveFileKind{
		LiveFileState, LiveFileCheckpoint, LiveFileJournal, LiveFileItemKey, LiveFilePlan, LiveFileJobLog,
		LiveFileRegistry, LiveFileOther,
	}, k)
}

// isState reports whether the file is the state of a workspace or a stack.
func (k LiveFileKind) isState() bool {
	return k == LiveFileState || k == LiveFileCheckpoint
}

// MaxReportedLiveFiles bounds the files that BlobFindings names. The counts of
// the findings give the total.
const MaxReportedLiveFiles = 100

// LiveFile names one missing or damaged live file in the words of a person:
// what it holds, and the unit, the job or the release that it belongs to. The
// names come from the data of the backup that found the file. A name that
// the data does not hold is empty.
type LiveFile struct {
	Kind  LiveFileKind `json:"kind"`
	State DamageState  `json:"state"`
	// Reason says how the backup found the damage, for example unopened for
	// sealed bytes that do not open.
	Reason DamageReason `json:"reason"`
	Key    string       `json:"key"`
	// RestoredBackup says whether the backup that a restore restores holds a
	// copy of the file. It is empty in an answer that is not about a restore.
	RestoredBackup CopyState `json:"restoredBackup,omitempty"`
	// Text names the file in one line, for example `state of workspace "net"
	// in namespace "acme", version sv-1 (serial 3)`.
	Text        string `json:"text"`
	NamespaceID string `json:"-"`
	Namespace   string `json:"namespace,omitempty"`
	// UnitID and Unit are the ID and the name of the workspace or the stack.
	// The name of a stack is <project>/<stack>.
	UnitID string `json:"unitID,omitempty"`
	Unit   string `json:"unit,omitempty"`
	// Release is the name of the registry release that names the file in the
	// release rows of the backup. It is empty when no row names the file.
	Release string `json:"release,omitempty"`
	// Version is the ID of the state version or of the update, or the version
	// of the release.
	Version string `json:"version,omitempty"`
	// Number is the serial of the state version or the version number of the
	// update.
	Number int64 `json:"number,omitempty"`
	// ItemID is the ID of the job or of the item key.
	ItemID string `json:"-"`
	// Releases names the releases whose rows name the file, at most
	// MaxReleasesOfFile, in the order of the rows. Release and Version are the
	// first of them. One file can belong to many versions.
	Releases []FileRelease `json:"releases,omitempty"`
	// OtherReleases counts the further releases whose rows name the file.
	OtherReleases int `json:"otherReleases,omitempty"`
	// ManifestDiffers is true when the manifest of the backup gives the
	// registry file a release that no row gives it. The rows decide, because a
	// restore writes them.
	ManifestDiffers bool `json:"manifestDiffers,omitempty"`
	// NamesUnread is true when this server cannot read the names, because the
	// backup has another schema version. The IDs of the key stay.
	NamesUnread bool `json:"namesUnread,omitempty"`
}

// CopyState says whether a backup holds a copy of a live file.
type CopyState string

const (
	// CopyHeld says that the manifest of the backup lists a copy of the file.
	CopyHeld CopyState = "held"
	// CopyNotHeld says that the backup holds no copy, for example of a file
	// that is newer than the backup.
	CopyNotHeld CopyState = "not-held"
)

// FileRelease is a registry release that names a file.
type FileRelease struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// MaxReleasesOfFile bounds the releases that a LiveFile names.
const MaxReleasesOfFile = 10

// liveFileOf returns the file of entry with the IDs that its key names. The
// key decides the kind: a key of any other form is LiveFileOther.
func liveFileOf(entry DamagedBlob) LiveFile {
	file := LiveFile{
		Kind: LiveFileOther, State: entry.State, Reason: entry.Reason, RestoredBackup: "",
		Key: truncateKey(entry.Key), Text: "", NamespaceID: "",
		Namespace: "", UnitID: "", Unit: "", Release: "", Version: "", Number: 0, ItemID: "",
		Releases: nil, OtherReleases: 0, ManifestDiffers: false, NamesUnread: false,
	}

	parts := strings.Split(entry.Key, "/")
	if len(parts) < 5 || parts[0] != "namespaces" {
		return file
	}

	file.NamespaceID = parts[1]

	rest := parts[3:]
	file.Kind = liveFileKindOf(parts[2], rest)

	switch file.Kind {
	case LiveFileState, LiveFileCheckpoint, LiveFileJournal:
		file.UnitID, file.Version = rest[0], rest[1]
	case LiveFileItemKey, LiveFilePlan, LiveFileJobLog:
		file.ItemID = rest[0]
	case LiveFileRegistry, LiveFileOther:
	default:
	}

	return file
}

// liveFileKindOf returns the kind of a file from the family of its key and
// from rest, the parts of the key after the family.
func liveFileKindOf(family string, rest []string) LiveFileKind {
	for _, form := range []struct {
		family string
		// word is the text that the part at wordAt holds, or "" for a family
		// with one form.
		word   string
		kind   LiveFileKind
		wordAt int
		parts  int
	}{
		{family: "tofu", word: "", wordAt: 0, parts: 3, kind: LiveFileState},
		{family: "pulumi", word: "", wordAt: 0, parts: 3, kind: LiveFileCheckpoint},
		{family: "pulumi", word: "journal", wordAt: 2, parts: 4, kind: LiveFileJournal},
		{family: "item-keys", word: "", wordAt: 0, parts: 2, kind: LiveFileItemKey},
		{family: "job", word: "plan", wordAt: 1, parts: 4, kind: LiveFilePlan},
		{family: "job", word: "log", wordAt: 1, parts: 4, kind: LiveFileJobLog},
		{family: "registry", word: "sha256", wordAt: 0, parts: 2, kind: LiveFileRegistry},
	} {
		if form.family == family && form.parts == len(rest) && (form.word == "" || form.word == rest[form.wordAt]) {
			return form.kind
		}
	}

	return LiveFileOther
}

// describe returns the text of f. Each name is quoted, and no field is
// longer than cleanJobField allows.
func (f LiveFile) describe() string {
	quote := func(name, id string) string {
		if name == "" {
			name = id
		}

		return strconv.Quote(cleanJobField(name))
	}

	in := " in namespace " + quote(f.Namespace, f.NamespaceID)
	if f.NamesUnread {
		in += " (names not read: the backup has another schema version)"
	}

	version := cleanJobField(f.Version)

	switch f.Kind {
	case LiveFileState:
		return fmt.Sprintf("state of workspace %s%s, version %s (serial %d)",
			quote(f.Unit, f.UnitID), in, version, f.Number)
	case LiveFileCheckpoint:
		return fmt.Sprintf("state of stack %s%s, update %s (version %d)",
			quote(f.Unit, f.UnitID), in, version, f.Number)
	case LiveFileJournal:
		return fmt.Sprintf("journal of update %s of stack %s%s", version, quote(f.Unit, f.UnitID), in)
	case LiveFileItemKey:
		return "item key " + quote("", f.ItemID) + in
	case LiveFilePlan:
		return "plan of job " + quote("", f.ItemID) + in
	case LiveFileJobLog:
		return "log of job " + quote("", f.ItemID) + in
	case LiveFileRegistry:
		return f.describeRegistry(quote, in)
	case LiveFileOther:
	default:
	}

	return "file of an unknown kind"
}

// shortText returns the text of f in at most limit bytes: it names fewer
// releases and counts the others. It returns "" when no text fits.
func (f LiveFile) shortText(limit int) string {
	if len(f.Text) <= limit {
		return f.Text
	}

	for len(f.Releases) > 1 {
		f.Releases = f.Releases[:len(f.Releases)-1]
		f.OtherReleases++

		if text := f.describe(); len(text) <= limit {
			return text
		}
	}

	return ""
}

// describeRegistry returns the text of f, a registry file. It never holds a
// text of the manifest: it only says that the manifest differs.
func (f LiveFile) describeRegistry(quote func(name, id string) string, in string) string {
	if f.NamesUnread {
		return "file of a registry release" + in
	}

	if len(f.Releases) == 0 {
		return "registry file that no release of the backup names" + in
	}

	names := make([]string, 0, len(f.Releases))
	for _, release := range f.Releases {
		names = append(names, quote(release.Name, "")+" version "+quote(release.Version, ""))
	}

	out := "file of registry release " + strings.Join(names, ", ")
	if f.OtherReleases > 0 {
		out += " and " + strconv.Itoa(f.OtherReleases) + " more"
	}

	out += in

	if f.ManifestDiffers {
		out += ", and the manifest of the backup names another release"
	}

	return out
}

// namedFindings returns the findings of manifest, as findingsOf does, with the
// files of the damaged list. The names come from the table files of the backup
// in target. A manifest with no damaged list reads nothing.
func namedFindings(ctx context.Context, target blob.Store, manifest Manifest) (BlobFindings, error) {
	found := findingsOf(manifest)
	if found.Empty() {
		return found, nil
	}

	files, err := liveFilesOf(ctx, portableOpener(ctx, target, manifest.ID, manifest.Attempt), manifest)
	if err != nil {
		return BlobFindings{}, fmt.Errorf("name the missing and damaged files of backup %s: %w", manifest.ID, err)
	}

	found.Files = files

	return found, nil
}

// unnamedFindings returns the findings of manifest with the IDs that the keys
// hold and no names.
func unnamedFindings(manifest Manifest) BlobFindings {
	found := findingsOf(manifest)
	found.Files = orderedLiveFiles(manifest.Damaged)

	for i := range found.Files {
		found.Files[i].NamesUnread = true
		found.Files[i].Text = found.Files[i].describe()
	}

	return found
}

// The classes of a file, in the order in which an answer names them.
const (
	classMissingState = iota
	classDamagedState
	classOther
)

// class returns the class of f.
func (f LiveFile) class() int {
	switch {
	case !f.Kind.isState():
		return classOther
	case f.State != DamageMissing:
		return classDamagedState
	default:
		return classMissingState
	}
}

// orderedLiveFiles returns the first MaxReportedLiveFiles files of damaged with
// no names: missing state first, then damaged state, then the other kinds, each
// in key order.
func orderedLiveFiles(damaged []DamagedBlob) []LiveFile {
	files := make([]LiveFile, 0, len(damaged))

	for _, entry := range damaged {
		files = append(files, liveFileOf(entry))
	}

	slices.SortStableFunc(files, func(a, b LiveFile) int {
		return cmp.Or(cmp.Compare(a.class(), b.class()), cmp.Compare(a.Kind.rank(), b.Kind.rank()))
	})

	return files[:min(len(files), MaxReportedLiveFiles)]
}

// liveFilesOf returns the files of the damaged list of manifest in the order of
// orderedLiveFiles, with the names that the rows of the backup give them.
func liveFilesOf(ctx context.Context, open PortableOpener, manifest Manifest) ([]LiveFile, error) {
	files := orderedLiveFiles(manifest.Damaged)

	if err := nameLiveFiles(ctx, open, manifest, files); err != nil {
		return nil, err
	}

	if err := nameRegistryFiles(ctx, open, manifest, files); err != nil {
		return nil, err
	}

	for i := range files {
		files[i].Text = files[i].describe()
	}

	return files, nil
}

// nameLiveFiles sets the names and the numbers of files from the tables of the
// backup. It reads a table only when a file needs it.
func nameLiveFiles(ctx context.Context, open PortableOpener, manifest Manifest, files []LiveFile) error {
	namespaces, err := readNamespaceNames(ctx, open, manifest)
	if err != nil {
		return err
	}

	for i := range files {
		files[i].Namespace = namespaces[files[i].NamespaceID]
	}

	unitID := func(f *LiveFile) string { return f.UnitID }
	version := func(f *LiveFile) string { return f.Version }

	for _, table := range []struct {
		id    func(f *LiveFile) string
		set   func(f *LiveFile, row namedRow)
		name  string
		kinds []LiveFileKind
	}{
		{
			name: "workspaces", kinds: []LiveFileKind{LiveFileState}, id: unitID,
			set: func(f *LiveFile, row namedRow) { f.Unit = row.text(portColName) },
		},
		{
			name: portTableStateVersions, kinds: []LiveFileKind{LiveFileState}, id: version,
			set: func(f *LiveFile, row namedRow) { f.Number = row.number("serial") },
		},
		{
			name: portTableStacks, kinds: []LiveFileKind{LiveFileCheckpoint, LiveFileJournal}, id: unitID,
			set: func(f *LiveFile, row namedRow) {
				f.Unit = row.text(portColProject) + "/" + row.text(portColName)
			},
		},
		{
			name: portTableUpdates, kinds: []LiveFileKind{LiveFileCheckpoint, LiveFileJournal}, id: version,
			set: func(f *LiveFile, row namedRow) { f.Number = row.number(portColVersion) },
		},
	} {
		wanted := map[string][]*LiveFile{}

		for i := range files {
			if slices.Contains(table.kinds, files[i].Kind) {
				wanted[table.id(&files[i])] = append(wanted[table.id(&files[i])], &files[i])
			}
		}

		if len(wanted) == 0 {
			continue
		}

		err := eachNamedRow(ctx, open, manifest, table.name, func(id string, row namedRow) {
			for _, file := range wanted[id] {
				table.set(file, row)
			}
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// nameRegistryFiles sets the release and the version of each registry file of
// files from the release rows of the backup, by the content hash in the key of
// the file. The manifest is not signed, so its release names are not facts: a
// name that no row gives the file only sets ManifestDiffers.
func nameRegistryFiles(ctx context.Context, open PortableOpener, manifest Manifest, files []LiveFile) error {
	namer := registryNamer{
		wanted: map[string]*LiveFile{}, agrees: map[string]bool{},
		listed: registryFileEntries(registryFileEntriesOf(manifest.RegistryFiles)),
	}

	for i := range files {
		if files[i].Kind == LiveFileRegistry {
			namer.wanted[files[i].Key] = &files[i]
		}
	}

	if len(namer.wanted) == 0 {
		return nil
	}

	table, file, err := portableTableOf(manifest, "registry_releases")
	if err != nil {
		return err
	}

	pos := columnIndex(table)

	err = ReadPortableTable(ctx, open, file, table, func(v []any) error {
		return namer.addRow(namedRow{values: v, pos: pos})
	})
	if err != nil {
		return err
	}

	for key, found := range namer.wanted {
		found.ManifestDiffers = !namer.agrees[key]
	}

	return nil
}

// registryNamer gives registry files the releases of the release rows.
type registryNamer struct {
	// wanted holds the files to name, by blob key.
	wanted map[string]*LiveFile
	// listed holds what the manifest says about each file, by blob key.
	listed map[string]RegistryFileEntry
	// agrees holds the keys for which a row and the manifest name one release.
	agrees map[string]bool
}

// addRow adds the release of row to each wanted file that the row names.
func (n registryNamer) addRow(row namedRow) error {
	keys, err := registryRowKeys(row)
	if err != nil {
		return err
	}

	release := FileRelease{Name: row.text(portColName), Version: row.text(portColVersion)}

	for _, key := range keys {
		found, ok := n.wanted[key]
		if !ok || found == nil {
			continue
		}

		found.addRelease(release)

		if entry := n.listed[key]; entry.Release == release.Name && entry.Version == release.Version {
			n.agrees[key] = true
		}
	}

	return nil
}

// addRelease adds one release that names f: the first one also sets Release
// and Version, and one after the limit only counts.
func (f *LiveFile) addRelease(release FileRelease) {
	if len(f.Releases) == 0 {
		f.Release, f.Version = release.Name, release.Version
	}

	if len(f.Releases) == MaxReleasesOfFile {
		f.OtherReleases++

		return
	}

	f.Releases = append(f.Releases, release)
}

// maxFilesOfReleaseRow is the most files of one release: its archives, the
// checksums file and the signature file.
const maxFilesOfReleaseRow = registry.MaxArchives + 2

// markCopies sets on each file of found whether restored, the manifest of the
// backup that a restore restores, lists a copy of it. It also counts the
// damaged files of manifest, the backup that made found, with such a copy. A
// manifest is not signed, so this only informs a person: each guard of the
// restore checks the bytes.
func markCopies(found *BlobFindings, manifest, restored Manifest) {
	held := make(map[string]bool, len(restored.Blobs))
	for i := range restored.Blobs {
		held[truncateKey(restored.Blobs[i].Key)] = true
	}

	for i := range found.Files {
		found.Files[i].RestoredBackup = CopyNotHeld
		if held[found.Files[i].Key] {
			found.Files[i].RestoredBackup = CopyHeld
		}
	}

	for _, entry := range manifest.Damaged {
		if entry.State != DamageMissing && held[truncateKey(entry.Key)] {
			found.DamagedHeld++
		}
	}
}

// registryRowKeys returns the blob keys of the files that a release row names,
// each key once.
func registryRowKeys(row namedRow) ([]string, error) {
	stored := row.text("stored_files_json")
	if stored == "" {
		return nil, nil
	}

	var docs []struct {
		SHA256 string `json:"sha256"`
	}

	if err := json.Unmarshal([]byte(stored), &docs); err != nil {
		return nil, fmt.Errorf("a registry release row holds stored files that do not decode: %w", ErrCorrupt)
	}

	if len(docs) > maxFilesOfReleaseRow {
		return nil, fmt.Errorf("a registry release row names %d files, more than %d: %w",
			len(docs), maxFilesOfReleaseRow, ErrCorrupt)
	}

	keys := make([]string, 0, len(docs))
	seen := make(map[string]bool, len(docs))

	for _, doc := range docs {
		key, err := RegistryFileBlobKey(row.text(portColNamespaceID), doc.SHA256)
		if err != nil {
			return nil, fmt.Errorf("a registry release row names a file with a hash that is not valid: %w", ErrCorrupt)
		}

		if !seen[key] {
			seen[key] = true

			keys = append(keys, key)
		}
	}

	return keys, nil
}

// namedRow is one row of a table file with the positions of its columns.
type namedRow struct {
	values []any
	pos    map[string]int
}

// text returns the text of column, or "" when the row holds none.
func (r namedRow) text(column string) string {
	if i, ok := r.pos[column]; ok {
		return textAt(r.values, i)
	}

	return ""
}

// number returns the integer of column, or 0 when the row holds none.
func (r namedRow) number(column string) int64 {
	if i, ok := r.pos[column]; ok {
		return numAt(r.values, i)
	}

	return 0
}

// eachNamedRow calls visit with the ID and the values of each row of the table
// name of the backup.
func eachNamedRow(
	ctx context.Context, open PortableOpener, manifest Manifest, name string, visit func(id string, row namedRow),
) error {
	table, file, err := portableTableOf(manifest, name)
	if err != nil {
		return err
	}

	pos := columnIndex(table)

	return ReadPortableTable(ctx, open, file, table, func(v []any) error {
		row := namedRow{values: v, pos: pos}
		visit(row.text("id"), row)

		return nil
	})
}

// lostStateTexts returns the texts of the first limit state files of found,
// missing state first, each with its state, and the count of the others. It
// returns "" when found names no state. found holds a bounded list of files, so
// the count is a lower bound when that list is not complete.
func lostStateTexts(found BlobFindings, limit int) string {
	var texts []string

	rest := 0

	for i := range found.Files {
		file := &found.Files[i]

		switch {
		case !file.Kind.isState():
		case len(texts) < limit:
			texts = append(texts, file.Text+" ("+string(file.State)+")")
		default:
			rest++
		}
	}

	out := strings.Join(texts, "; ")
	if rest == 0 {
		return out
	}

	out += "; and "
	if len(found.Files) < found.Missing+found.Damaged {
		out += "at least "
	}

	return out + strconv.Itoa(rest) + " more"
}

// errUnnamedRegistryFile reports a damaged registry file that the registry
// file section of the manifest does not name.
var errUnnamedRegistryFile = errors.New("the damaged list names a registry file with no release")

// checkDamagedRegistryFiles refuses a manifest whose damaged list names a
// registry file that no registry file section names. The section lists every
// registry file that the data names, also a damaged one, so a file that is
// missing there shows a manifest that no backup wrote.
//
// Defense in depth: the answer of a restore takes the release from the rows of
// the backup, and the stage step compares the keys of the manifest with these
// rows. This check does not rely on them.
func checkDamagedRegistryFiles(manifest Manifest) error {
	releases := registryFileEntries(registryFileEntriesOf(manifest.RegistryFiles))

	for i, entry := range manifest.Damaged {
		if _, ok := registryFileSHAOfKey(entry.Key); !ok {
			continue
		}

		if _, named := releases[entry.Key]; !named {
			return fmt.Errorf("damaged entry %d: %w", i, errUnnamedRegistryFile)
		}
	}

	return nil
}

// heldRegistryFiles returns the registry file section of the namespace nsID of
// manifest without the files of the damaged list. The backup holds no copy of
// those files: the restore leaves them out, and its answer names them.
func heldRegistryFiles(manifest Manifest, nsID string) RegistryFileSection {
	section := manifest.RegistryFiles[nsID]
	if len(manifest.Damaged) == 0 {
		return section
	}

	damaged := make(map[string]bool, len(manifest.Damaged))
	for _, entry := range manifest.Damaged {
		damaged[entry.Key] = true
	}

	held := make([]RegistryFileEntry, 0, len(section.Files))

	for _, file := range section.Files {
		// A hash that is not valid stays, so that the read of the files
		// refuses it.
		key, err := RegistryFileBlobKey(nsID, file.SHA256)
		if err != nil || !damaged[key] {
			held = append(held, file)
		}
	}

	return RegistryFileSection{Version: section.Version, Files: held}
}
