package backuptest

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/principal"
)

// AgentRestoreStore is every port that the agent restore suite needs: the
// portable export and stage, both apply paths, and the principal store with
// the agent record.
type AgentRestoreStore interface {
	backup.PortableExporter
	backup.PortableStager
	backup.Applier
	backup.AccessKeepingApplier
	principal.Store
}

// AgentRestoreFactory returns a fresh store for one subtest.
type AgentRestoreFactory func(t *testing.T) AgentRestoreStore

// agentMaxSponsors is the most sponsors that a record may hold.
const agentMaxSponsors = 5

// RunAgentRestore runs the conformance suite of the agent record and its
// sponsors around a restore. Each case fails when its guard is removed:
// a table that a restore leaves behind, a keep that replaces an access
// table, and a staged check that accepts a record that the server would not
// have stored.
func RunAgentRestore(t *testing.T, newStore AgentRestoreFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, newStore AgentRestoreFactory)
		name string
	}{
		{
			name: "a restore that replaces access keeps each agent with its record and sponsors",
			test: testAgentRestoreReplacesAccess,
		},
		{
			name: "a restore without restore-access keeps the current agent record and sponsors",
			test: testAgentRestoreKeepsAccess,
		},
		{
			name: "a backup with a disabled sponsor is restored",
			test: testAgentRestoreKeepsDisabledSponsor,
		},
		{
			name: "a staged backup that separates an agent from its record or sponsors is refused",
			test: testAgentRestoreRefusesSeparatedRows,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore)
		})
	}
}

// testAgentRestoreReplacesAccess proves that a restore with
// server:restore-access brings back the agent principals of the backup with
// their records and sponsors, and leaves no record or sponsor of the target
// behind.
func testAgentRestoreReplacesAccess(t *testing.T, newStore AgentRestoreFactory) {
	t.Helper()

	src := newStore(t)
	srcAgent := seedAgentWithSponsors(t, src, "src", 1)

	files, sum, descs := exportAgentStore(t, src)

	dst := newStore(t)
	dstAgent := seedAgentWithSponsors(t, dst, "dst", 1)

	stageAgentBackup(t, dst, files, sum, descs)

	if err := dst.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply the backup that replaces access: %v", err)
	}

	checkAgentStored(t, dst, srcAgent.agentID, srcAgent.creatorID, 1)
	checkAgentGone(t, dst, dstAgent.agentID)
}

// testAgentRestoreKeepsAccess proves that a restore without
// server:restore-access keeps the current agent principal with its record
// and sponsors, and brings in no agent of the backup.
func testAgentRestoreKeepsAccess(t *testing.T, newStore AgentRestoreFactory) {
	t.Helper()

	src := newStore(t)
	srcAgent := seedAgentWithSponsors(t, src, "src", 1)

	files, sum, descs := exportAgentStore(t, src)

	dst := newStore(t)
	dstAgent := seedAgentWithSponsors(t, dst, "dst", 1)
	before, beforeSponsors := readAgentStored(t, dst, dstAgent.agentID)

	stageAgentBackup(t, dst, files, sum, descs)

	if _, err := dst.ApplyStagingKeepingAccess(t.Context()); err != nil {
		t.Fatalf("apply the backup that keeps access: %v", err)
	}

	checkAgentKept(t, dst, before, beforeSponsors)

	_, _, err := dst.GetAgentRecord(t.Context(), srcAgent.agentID)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("get the agent of the backup after a restore that keeps access: err = %v, want ErrNotFound", err)
	}
}

// testAgentRestoreKeepsDisabledSponsor proves that a backup that the server
// wrote after it disabled a sponsor is not refused: the restore stores the
// record and the sponsor.
func testAgentRestoreKeepsDisabledSponsor(t *testing.T, newStore AgentRestoreFactory) {
	t.Helper()

	src := newStore(t)
	srcAgent := seedAgentWithSponsors(t, src, "src", 1)

	files, sum, descs := exportAgentStore(t, src)

	rows := readAgentTable(t, files, backup.TablePrincipals)
	for _, row := range rows {
		if string(row["id"]) == `"`+srcAgent.sponsors[0]+`"` {
			row["disabled_at_ms"] = json.RawMessage("1")
		}
	}

	sum, descs = writeAgentTable(t, agentTable{
		files: files, descs: descs, sum: sum, table: backup.TablePrincipals, rows: rows,
	})

	dst := newStore(t)
	stageAgentBackup(t, dst, files, sum, descs)

	if err := dst.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply the backup with a disabled sponsor: %v", err)
	}

	checkAgentStored(t, dst, srcAgent.agentID, srcAgent.creatorID, 1)
}

// agentStagedChange changes the staged files of one hostile case.
type agentStagedChange func(t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary) (
	backup.Summary, []backup.PortableFile,
)

// testAgentRestoreRefusesSeparatedRows proves that a staged backup that
// separates an agent from its principal, its record or its sponsors is
// refused with ErrCorrupt, and changes no row of the store.
func testAgentRestoreRefusesSeparatedRows(t *testing.T, newStore AgentRestoreFactory) {
	t.Helper()

	for _, tc := range separatedRowCases() {
		t.Run(tc.name, func(t *testing.T) {
			src := newStore(t)
			seedAgentWithSponsors(t, src, "src", agentMaxSponsors)
			seedAgentPerson(t, src, "prn-extra-sponsor", "extra-sponsor@example.com")

			files, sum, descs := exportAgentStore(t, src)
			sum, descs = tc.change(t, files, descs, sum)

			dst := newStore(t)
			dstAgent := seedAgentWithSponsors(t, dst, "dst", 1)
			before, beforeSponsors := readAgentStored(t, dst, dstAgent.agentID)

			err := stageAgentBackupNoFatal(t, dst, files, sum, descs)
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("stage a backup that separates an agent: err = %v, want ErrCorrupt", err)
			}

			checkAgentKept(t, dst, before, beforeSponsors)
		})
	}
}

// separatedRowCase is one hostile change of a staged backup.
type separatedRowCase struct {
	change agentStagedChange
	name   string
}

// separatedRowCases returns the hostile changes of the staged agent rows.
func separatedRowCases() []separatedRowCase {
	return []separatedRowCase{
		{
			name:   "a record without its principal",
			change: removeAgentPrincipal,
		},
		{
			name:   "an agent principal without its record",
			change: removeAgentRecordAndSponsors,
		},
		{
			name: "a record with no sponsor",
			change: func(t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary) (
				backup.Summary, []backup.PortableFile,
			) {
				t.Helper()

				return replaceAgentSponsors(t, files, descs, sum, nil)
			},
		},
		{
			name: "a sponsor that is not a principal of the backup",
			change: func(t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary) (
				backup.Summary, []backup.PortableFile,
			) {
				t.Helper()

				return renameAgentSponsor(t, files, descs, sum, "prn-missing-person")
			},
		},
		{
			name: "a sponsor that is not a person",
			change: func(t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary) (
				backup.Summary, []backup.PortableFile,
			) {
				t.Helper()

				return renameAgentSponsor(t, files, descs, sum, "prn-src-agent")
			},
		},
		{
			name: "a sponsor row without its record",
			change: func(t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary) (
				backup.Summary, []backup.PortableFile,
			) {
				t.Helper()

				rows := readAgentTable(t, files, backup.TableAgentSponsor)
				rows[0]["principal_id"] = agentJSON(t, "prn-no-such-agent")

				return replaceAgentSponsors(t, files, descs, sum, rows)
			},
		},
		{
			name: "a record with six sponsors",
			change: func(t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary) (
				backup.Summary, []backup.PortableFile,
			) {
				t.Helper()

				rows := readAgentTable(t, files, backup.TableAgentSponsor)
				extra := maps.Clone(rows[0])
				extra["sponsor_id"] = agentJSON(t, "prn-extra-sponsor")

				return writeAgentTable(t, agentTable{
					files: files, descs: descs, sum: sum,
					table: backup.TableAgentSponsor, rows: append(rows, extra),
				})
			},
		},
	}
}

// agentSeed holds the IDs of a seeded agent, its creator and its sponsors.
type agentSeed struct {
	agentID   string
	creatorID string
	sponsors  []string
}

// seedAgentWithSponsors seeds one person for each sponsor and one agent
// record of the prefix with that many sponsors.
func seedAgentWithSponsors(t *testing.T, s principal.Store, prefix string, sponsors int) agentSeed {
	t.Helper()

	at := agentNow()

	creator := seedAgentPerson(t, s, "prn-"+prefix+"-creator", prefix+"-creator@example.com")

	ids := make([]string, 0, sponsors)
	for i := range sponsors {
		id := fmt.Sprintf("prn-%s-sponsor-%d", prefix, i)
		seedAgentPerson(t, s, id, fmt.Sprintf("%s-sponsor-%d@example.com", prefix, i))
		ids = append(ids, id)
	}

	agentID := "prn-" + prefix + "-agent"

	p := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          agentID,
		Subject:     principal.AgentSubject,
		DisplayName: principal.AgentSubject,
		Kind:        principal.KindAgent,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	record := principal.AgentRecord{
		PrincipalID:     agentID,
		FallbackGroupID: "",
		CreatorID:       creator.ID,
		CreatedAt:       at,
	}

	rows := make([]principal.AgentSponsor, 0, sponsors)

	for _, id := range ids {
		rows = append(rows, principal.AgentSponsor{
			PrincipalID: agentID,
			SponsorID:   id,
			AddedBy:     creator.ID,
			AddedAt:     at,
		})
	}

	if err := s.CreateAgentRecord(t.Context(), p, rows, record, agentChange(at, principal.Ref(agentID))); err != nil {
		t.Fatalf("create agent %q: %v", agentID, err)
	}

	return agentSeed{agentID: agentID, creatorID: creator.ID, sponsors: ids}
}

// seedAgentPerson seeds one person of the ID and the subject.
func seedAgentPerson(t *testing.T, s principal.Store, id, subject string) principal.Principal {
	t.Helper()

	at := agentNow()
	p := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          id,
		Subject:     subject,
		DisplayName: subject,
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := s.CreatePrincipal(t.Context(), p, agentChange(at, principal.Ref(id))); err != nil {
		t.Fatalf("create person %q: %v", id, err)
	}

	return p
}

// agentNow returns the time of the writes of the suite, at millisecond
// precision, which the stores keep.
func agentNow() time.Time {
	return time.Now().UTC().Truncate(time.Millisecond)
}

// agentChange returns the audit entry of a principal write at at.
func agentChange(at time.Time, object string) audit.Entry {
	return audit.Entry{
		At:            at,
		Namespace:     audit.ServerScope,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "server:manage-principals",
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "backuptest",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// readAgentStored reads the record and the sponsors of the agent ID, and
// fails when the store holds none.
func readAgentStored(
	t *testing.T, s principal.Store, id string,
) (principal.AgentRecord, []principal.AgentSponsor) {
	t.Helper()

	record, sponsors, err := s.GetAgentRecord(t.Context(), id)
	if err != nil {
		t.Fatalf("get the agent record of %q: %v", id, err)
	}

	return record, sponsors
}

// checkAgentStored proves that the agent ID holds a record of the creator
// with the number of sponsors.
func checkAgentStored(t *testing.T, s principal.Store, id, creator string, sponsors int) {
	t.Helper()

	record, rows := readAgentStored(t, s, id)

	if record.PrincipalID != id || record.CreatorID != creator {
		t.Fatalf("agent record = %+v, want the principal %q of the creator %q", record, id, creator)
	}

	if len(rows) != sponsors {
		t.Fatalf("agent %q holds %d sponsors, want %d", id, len(rows), sponsors)
	}
}

// checkAgentGone proves that the agent ID holds no record and no sponsor,
// so a restore that replaced the principals left no child row behind.
func checkAgentGone(t *testing.T, s principal.Store, id string) {
	t.Helper()

	record, sponsors, err := s.GetAgentRecord(t.Context(), id)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("get the agent record of %q after a restore that replaced access: err = %v, want ErrNotFound",
			id, err)
	}

	empty := principal.AgentRecord{PrincipalID: "", FallbackGroupID: "", CreatorID: "", CreatedAt: time.Time{}}
	if record != empty || sponsors != nil {
		t.Fatalf("agent record of %q = %+v, %+v, want no row", id, record, sponsors)
	}
}

// checkAgentKept proves that the record and the sponsors of the store are
// the ones of before.
func checkAgentKept(
	t *testing.T, s principal.Store, want principal.AgentRecord, wantSponsors []principal.AgentSponsor,
) {
	t.Helper()

	record, sponsors := readAgentStored(t, s, want.PrincipalID)

	if record.PrincipalID != want.PrincipalID || record.CreatorID != want.CreatorID ||
		record.FallbackGroupID != want.FallbackGroupID {
		t.Fatalf("agent record = %+v, want %+v", record, want)
	}

	if len(sponsors) != len(wantSponsors) {
		t.Fatalf("agent %q holds %d sponsors, want %d", want.PrincipalID, len(sponsors), len(wantSponsors))
	}

	for i := range sponsors {
		if sponsors[i].SponsorID != wantSponsors[i].SponsorID || sponsors[i].AddedBy != wantSponsors[i].AddedBy {
			t.Fatalf("agent sponsor %d = %+v, want %+v", i, sponsors[i], wantSponsors[i])
		}
	}
}

// agentSink holds the bytes of each portable file in memory, by path.
type agentSink struct {
	files map[string]*bytes.Buffer
}

// open implements backup.PortableSink.
func (s *agentSink) open(path string) (io.WriteCloser, error) {
	buf := &bytes.Buffer{}
	s.files[path] = buf

	return agentWriter{Buffer: buf}, nil
}

// agentWriter is the writer of one file of agentSink.
type agentWriter struct {
	*bytes.Buffer
}

// Close does nothing: the buffer stays in the sink.
func (agentWriter) Close() error {
	return nil
}

// exportAgentStore exports the portable data of s into memory, and returns
// the files by path with the summary and the descriptors.
func exportAgentStore(
	t *testing.T, s backup.PortableExporter,
) (map[string][]byte, backup.Summary, []backup.PortableFile) {
	t.Helper()

	sink := &agentSink{files: map[string]*bytes.Buffer{}}

	sum, files, err := s.ExportPortable(t.Context(), sink.open)
	if err != nil {
		t.Fatalf("export portable: %v", err)
	}

	out := make(map[string][]byte, len(sink.files))
	for path, buf := range sink.files {
		out[path] = buf.Bytes()
	}

	return out, sum, files
}

// agentOpener returns a backup.PortableOpener that reads files.
func agentOpener(files map[string][]byte) backup.PortableOpener {
	return func(path string) (io.ReadCloser, error) {
		data, ok := files[path]
		if !ok {
			return nil, fs.ErrNotExist
		}

		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

// stageAgentBackup claims the kind production and stages the backup, and
// fails when the stage refuses it.
func stageAgentBackup(
	t *testing.T, s AgentRestoreStore, files map[string][]byte, sum backup.Summary, descs []backup.PortableFile,
) {
	t.Helper()

	if err := stageAgentBackupNoFatal(t, s, files, sum, descs); err != nil {
		t.Fatalf("stage the backup: %v", err)
	}
}

// stageAgentBackupNoFatal claims the kind production and stages the backup.
func stageAgentBackupNoFatal(
	t *testing.T, s AgentRestoreStore, files map[string][]byte, sum backup.Summary, descs []backup.PortableFile,
) error {
	t.Helper()

	if claimer, ok := s.(installation.KindStore); ok {
		if _, err := claimer.ClaimKind(t.Context(), installation.KindProduction); err != nil {
			t.Fatalf("claim the installation kind: %v", err)
		}
	}

	opts := backup.StageOptions{
		BackupKind: installation.KindProduction,
		AllowDev:   false,
		RestoreAt:  agentNow(),
	}

	_, err := s.StagePortable(t.Context(), agentOpener(files), backup.WantOf(sum), descs, opts)

	return err
}

// readAgentTable decodes the rows of one table file of the export.
func readAgentTable(t *testing.T, files map[string][]byte, table string) []map[string]json.RawMessage {
	t.Helper()

	path := backup.PortablePath(table)

	data, ok := files[path]
	if !ok {
		t.Fatalf("the export holds no file of table %q", table)
	}

	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("open gzip of %q: %v", path, err)
	}

	defer func() {
		if closeErr := zr.Close(); closeErr != nil {
			t.Errorf("close gzip of %q: %v", path, closeErr)
		}
	}()

	dec := json.NewDecoder(zr)

	var rows []map[string]json.RawMessage

	for {
		var row map[string]json.RawMessage

		if err := dec.Decode(&row); err != nil {
			if errors.Is(err, io.EOF) {
				return rows
			}

			t.Fatalf("decode a row of %q: %v", path, err)
		}

		rows = append(rows, row)
	}
}

// agentTable is one table of a staged export: the files, their descriptors,
// the summary and the rows that the test writes to the table.
type agentTable struct {
	files map[string][]byte
	descs []backup.PortableFile
	sum   backup.Summary
	table string
	rows  []map[string]json.RawMessage
}

// writeAgentTable writes the rows to the table file, and updates the
// descriptor and the summary of the table.
func writeAgentTable(t *testing.T, tab agentTable) (backup.Summary, []backup.PortableFile) {
	t.Helper()

	var payload bytes.Buffer

	for _, row := range tab.rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode a row of table %q: %v", tab.table, err)
		}

		payload.Write(line)
		payload.WriteByte('\n')
	}

	var data bytes.Buffer

	zw := gzip.NewWriter(&data)
	if _, err := zw.Write(payload.Bytes()); err != nil {
		t.Fatalf("write gzip of table %q: %v", tab.table, err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close gzip of table %q: %v", tab.table, err)
	}

	path := backup.PortablePath(tab.table)
	tab.files[path] = data.Bytes()

	digest := sha256.Sum256(data.Bytes())

	out := make([]backup.PortableFile, len(tab.descs))
	copy(out, tab.descs)

	for i := range out {
		if out[i].Table == tab.table {
			out[i].Rows = int64(len(tab.rows))
			out[i].Size = int64(data.Len())
			out[i].SHA256 = hex.EncodeToString(digest[:])
		}
	}

	sum := tab.sum
	sum.RowCounts = maps.Clone(sum.RowCounts)
	sum.RowCounts[tab.table] = int64(len(tab.rows))

	return sum, out
}

// agentJSON encodes one text value of a portable row.
func agentJSON(t *testing.T, value string) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %q: %v", value, err)
	}

	return raw
}

// removeAgentPrincipal removes the agent principal row from the principals
// file, so the record names no principal of the backup.
func removeAgentPrincipal(
	t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary,
) (backup.Summary, []backup.PortableFile) {
	t.Helper()

	rows := readAgentTable(t, files, backup.TablePrincipals)
	kept := make([]map[string]json.RawMessage, 0, len(rows))

	for _, row := range rows {
		if string(row["kind"]) == `"agent"` {
			continue
		}

		kept = append(kept, row)
	}

	return writeAgentTable(t, agentTable{
		files: files, descs: descs, sum: sum, table: backup.TablePrincipals, rows: kept,
	})
}

// removeAgentRecordAndSponsors removes the record and the sponsor rows, so
// an agent principal of the backup has no record.
func removeAgentRecordAndSponsors(
	t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary,
) (backup.Summary, []backup.PortableFile) {
	t.Helper()

	sum, descs = writeAgentTable(t, agentTable{
		files: files, descs: descs, sum: sum, table: backup.TableAgentRecord, rows: nil,
	})
	sum, descs = writeAgentTable(t, agentTable{
		files: files, descs: descs, sum: sum, table: backup.TableAgentSponsor, rows: nil,
	})

	return sum, descs
}

// renameAgentSponsor makes the first sponsor row name sponsorID, so the
// record keeps its count of sponsors.
func renameAgentSponsor(
	t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary, sponsorID string,
) (backup.Summary, []backup.PortableFile) {
	t.Helper()

	rows := readAgentTable(t, files, backup.TableAgentSponsor)
	if len(rows) == 0 {
		t.Fatalf("the staged export has no row of %q", backup.TableAgentSponsor)
	}

	rows[0]["sponsor_id"] = agentJSON(t, sponsorID)

	return replaceAgentSponsors(t, files, descs, sum, rows)
}

// replaceAgentSponsors replaces the sponsor rows of the backup with rows:
// none, or six.
func replaceAgentSponsors(
	t *testing.T, files map[string][]byte, descs []backup.PortableFile, sum backup.Summary,
	rows []map[string]json.RawMessage,
) (backup.Summary, []backup.PortableFile) {
	t.Helper()

	return writeAgentTable(t, agentTable{
		files: files, descs: descs, sum: sum, table: backup.TableAgentSponsor, rows: rows,
	})
}
