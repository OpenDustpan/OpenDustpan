package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/blob"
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
	Key   string       `json:"key"`
	// Text names the file in one line, for example `state of workspace "net"
	// in namespace "acme", version sv-1 (serial 3)`.
	Text        string `json:"text"`
	NamespaceID string `json:"namespaceId,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
	// UnitID and Unit are the ID and the name of the workspace or the stack.
	// The name of a stack is <project>/<stack>.
	UnitID string `json:"unitId,omitempty"`
	Unit   string `json:"unit,omitempty"`
	// Release is the name of the registry release.
	Release string `json:"release,omitempty"`
	// Version is the ID of the state version or of the update, or the version
	// of the release.
	Version string `json:"version,omitempty"`
	// Number is the serial of the state version or the version number of the
	// update.
	Number int64 `json:"number,omitempty"`
	// ItemID is the ID of the job or of the item key.
	ItemID string `json:"itemId,omitempty"`
}

// liveFileOf returns the file of entry with the IDs that its key names. The
// key decides the kind: a key of any other form is LiveFileOther.
func liveFileOf(entry DamagedBlob) LiveFile {
	file := LiveFile{
		Kind: LiveFileOther, State: entry.State, Key: truncateKey(entry.Key), Text: "", NamespaceID: "",
		Namespace: "", UnitID: "", Unit: "", Release: "", Version: "", Number: 0, ItemID: "",
	}

	parts := strings.Split(entry.Key, "/")
	if len(parts) < 5 || parts[0] != "namespaces" {
		return file
	}

	file.NamespaceID = parts[1]

	switch family, rest := parts[2], parts[3:]; {
	case family == "tofu" && len(rest) == 3:
		file.Kind, file.UnitID, file.Version = LiveFileState, rest[0], rest[1]
	case family == "pulumi" && len(rest) == 3:
		file.Kind, file.UnitID, file.Version = LiveFileCheckpoint, rest[0], rest[1]
	case family == "pulumi" && len(rest) == 4 && rest[2] == "journal":
		file.Kind, file.UnitID, file.Version = LiveFileJournal, rest[0], rest[1]
	case family == "item-keys" && len(rest) == 2:
		file.Kind, file.ItemID = LiveFileItemKey, rest[0]
	case family == "job" && len(rest) == 4 && rest[1] == "plan":
		file.Kind, file.ItemID = LiveFilePlan, rest[0]
	case family == "job" && len(rest) == 4 && rest[1] == "log":
		file.Kind, file.ItemID = LiveFileJobLog, rest[0]
	case family == "registry" && len(rest) == 2 && rest[0] == "sha256":
		file.Kind = LiveFileRegistry
	}

	return file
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
		return fmt.Sprintf("file of registry release %s version %s%s",
			quote(f.Release, ""), quote(version, ""), in)
	case LiveFileOther:
	}

	return "file of an unknown kind"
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

// liveFilesOf returns the first MaxReportedLiveFiles files of the damaged list
// of manifest: state first, then the other kinds, each in key order.
func liveFilesOf(ctx context.Context, open PortableOpener, manifest Manifest) ([]LiveFile, error) {
	files := make([]LiveFile, 0, len(manifest.Damaged))
	releases := registryFileEntries(registryFileEntriesOf(manifest.RegistryFiles))

	for _, entry := range manifest.Damaged {
		file := liveFileOf(entry)

		if release, ok := releases[entry.Key]; ok {
			file.Release, file.Version = release.Release, release.Version
		}

		files = append(files, file)
	}

	slices.SortStableFunc(files, func(a, b LiveFile) int {
		return cmp.Compare(a.Kind.rank(), b.Kind.rank())
	})

	files = files[:min(len(files), MaxReportedLiveFiles)]

	if err := nameLiveFiles(ctx, open, manifest, files); err != nil {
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
			name: "state_versions", kinds: []LiveFileKind{LiveFileState}, id: version,
			set: func(f *LiveFile, row namedRow) { f.Number = row.number("serial") },
		},
		{
			name: "stacks", kinds: []LiveFileKind{LiveFileCheckpoint, LiveFileJournal}, id: unitID,
			set: func(f *LiveFile, row namedRow) {
				f.Unit = row.text(portColProject) + "/" + row.text(portColName)
			},
		},
		{
			name: "updates", kinds: []LiveFileKind{LiveFileCheckpoint, LiveFileJournal}, id: version,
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

// liveFileTexts returns the texts of the first limit files that keep accepts,
// joined, with the count of the others, or "" when keep accepts none.
func liveFileTexts(files []LiveFile, limit int, keep func(f LiveFile) bool) string {
	var texts []string

	rest := 0

	for _, file := range files {
		switch {
		case !keep(file):
		case len(texts) < limit:
			texts = append(texts, file.Text)
		default:
			rest++
		}
	}

	out := strings.Join(texts, "; ")
	if rest > 0 {
		out += "; and " + strconv.Itoa(rest) + " more"
	}

	return out
}

// errUnnamedRegistryFile reports a damaged registry file that the registry
// file section of the manifest does not name.
var errUnnamedRegistryFile = errors.New("the damaged list names a registry file with no release")

// checkDamagedRegistryFiles refuses a manifest whose damaged list names a
// registry file that no registry file section names. A restore leaves a
// damaged file out and names its release, so a file with no release would be
// left out with no word about the release that needs it.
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
