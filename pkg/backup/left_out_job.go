package backup

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// LeftOutJobBody is the body that a backup writes for a job that ended and
// whose body the server cannot read. The row keeps its other columns, so the
// job history keeps the line of the job, and the backup holds no byte of the
// damaged body. No job that the server writes has this body, so the server
// lists such a row as a damaged job, before and after a restore.
const LeftOutJobBody = `{"leftOut":true}`

// MaxLeftOutJobs bounds the jobs that a LeftOutJobs names. Its count has no
// bound.
const MaxLeftOutJobs = 1000

// LeftOutJob is one ended job whose body a backup left out. A row of a backup
// is untrusted input, so each text is cut to a bound and has only printable
// ASCII characters.
type LeftOutJob struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	// UnitID is the unit ID of the row.
	UnitID string `json:"unitID"`
	State  string `json:"state"`
	// CreatedAt is the time of the job start.
	CreatedAt time.Time `json:"createdAt"`
	// EndedAt is the time of the last state change of the job.
	EndedAt time.Time `json:"endedAt"`
}

// LeftOutJobs names the ended jobs whose body a backup left out, in the order
// of the job table.
type LeftOutJobs struct {
	// Count is the number of the jobs.
	Count int `json:"count"`
	// Jobs holds the first MaxLeftOutJobs jobs.
	Jobs []LeftOutJob `json:"jobs"`
}

// Empty reports whether l names no job.
func (l LeftOutJobs) Empty() bool { return l.Count == 0 }

// Pointer returns l, or nil when it names no job, for an optional JSON key.
func (l LeftOutJobs) Pointer() *LeftOutJobs {
	if l.Empty() {
		return nil
	}

	return &l
}

// addLeftOut counts the job of row in l, and names it when the bound allows it.
func addLeftOut(l *LeftOutJobs, row *JobRow) {
	l.Count++

	if len(l.Jobs) >= MaxLeftOutJobs {
		return
	}

	l.Jobs = append(l.Jobs, LeftOutJob{
		ID: cleanJobField(row.ID), Namespace: cleanJobField(row.Namespace), UnitID: cleanJobField(row.UnitID),
		State: cleanJobField(row.State), CreatedAt: time.UnixMilli(row.CreatedMs).UTC(),
		EndedAt: time.UnixMilli(row.ChangedMs).UTC(),
	})
}

// sameLeftOut reports whether x and y name the same jobs.
func sameLeftOut(x, y LeftOutJobs) bool {
	return x.Count == y.Count && slices.EqualFunc(x.Jobs, y.Jobs, func(a, b LeftOutJob) bool {
		sameTimes := a.CreatedAt.Equal(b.CreatedAt) && a.EndedAt.Equal(b.EndedAt)
		a.CreatedAt, a.EndedAt = b.CreatedAt, b.EndedAt

		return sameTimes && a == b
	})
}

// noLeftOutJobs returns the value that names no job.
func noLeftOutJobs() LeftOutJobs { return LeftOutJobs{Count: 0, Jobs: nil} }

// jobBodyFilter is a PortableReader that leaves the body out of each ended job
// that a restore would refuse. It passes every other row as it is: a damaged
// job that did not end stays damaged in the backup, so a restore refuses it.
type jobBodyFilter struct {
	read    PortableReader
	checker JobRowChecker
	names   map[string]string
	left    LeftOutJobs
}

// newJobBodyFilter returns a filter over read for one export. checker applies
// the rules that a restore applies to the same rows.
func newJobBodyFilter(read PortableReader, checker JobRowChecker) *jobBodyFilter {
	return &jobBodyFilter{read: read, checker: checker, names: map[string]string{}, left: noLeftOutJobs()}
}

// readTable implements PortableReader. An export reads the namespaces before the
// jobs, so the filter knows the name of the namespace of each job.
func (f *jobBodyFilter) readTable(ctx context.Context, table PortableTable, emit func(values []any) error) error {
	switch table.Table {
	case portTableNamespaces:
		return f.read(ctx, table, func(values []any) error {
			row, err := portableRow(table, values)
			if err != nil {
				return err
			}

			pos := columnIndex(table)
			f.names[textAt(row, pos["id"])] = textAt(row, pos["name"])

			return emit(values)
		})
	case portTableJobs:
		return f.read(ctx, table, func(values []any) error {
			out, err := f.jobValues(table, values)
			if err != nil {
				return err
			}

			return emit(out)
		})
	default:
		return f.read(ctx, table, emit)
	}
}

// jobValues returns values, or a copy with LeftOutJobBody for an ended job
// whose body the server cannot read.
func (f *jobBodyFilter) jobValues(table PortableTable, values []any) ([]any, error) {
	normal, err := portableRow(table, values)
	if err != nil {
		return nil, err
	}

	pos := columnIndex(table)
	row := jobRowOf(normal, pos)

	name, ok := f.names[row.NamespaceID]
	if !ok {
		return values, nil
	}

	row.Namespace = name

	// A row that already has the short body came from an earlier restore. The
	// backup names it again.
	if row.Body != LeftOutJobBody && f.checker.CheckJobRow(row) == nil {
		return values, nil
	}

	row.Body = LeftOutJobBody
	if left, leftErr := checkJobRow(f.checker, &row); leftErr != nil || !left {
		// The restore refuses the row also with the short body, for example a
		// job that did not end. The row stays as it is, and the check of the
		// backup names it.
		return values, nil //nolint:nilerr // A refused row is not an error of the export.
	}

	addLeftOut(&f.left, &row)

	out := slices.Clone(values)
	out[pos[portColBody]] = LeftOutJobBody

	return out, nil
}

// portableRow returns values in the form that a table file gives them back.
func portableRow(table PortableTable, values []any) ([]any, error) {
	if len(values) != len(table.Columns) {
		return nil, fmt.Errorf("row of table %q has %d values for %d columns: %w",
			table.Table, len(values), len(table.Columns), ErrCoverage)
	}

	out := make([]any, len(values))

	for i, column := range table.Columns {
		v, err := portableValue(column, values[i])
		if err != nil {
			return nil, fmt.Errorf("column %q of table %q: %w", column.Name, table.Table, err)
		}

		out[i] = v
	}

	return out, nil
}

// checkJobRow applies checker to row. It reports whether the backup left out
// the body of the row.
func checkJobRow(checker JobRowChecker, row *JobRow) (bool, error) {
	if err := checker.CheckJobRow(*row); err != nil {
		return false, asDamagedJob(*row, err)
	}

	if row.Body != LeftOutJobBody {
		return false, nil
	}

	// Defense in depth: the checker refuses the short body of a job that did
	// not end. This check stays so that no checker lets a restore bring in a
	// job that can still run and that the server cannot read. It does not rely
	// on the checker.
	if !job.State(row.State).Terminal() {
		return false, NewDamagedJobError(row.ID, row.UnitID, ReasonLeftOutNotEnded)
	}

	return true, nil
}

// ReasonLeftOutNotEnded is the reason of a row that has the body of a job that
// a backup left out, and whose job did not end.
const ReasonLeftOutNotEnded = "the backup left out the body of a job that did not end"

// checkManifestLeftOut compares the jobs that the rows of a backup say it left
// out with the jobs that its manifest names. It returns ErrCorrupt when they
// differ, so the answers that show the manifest never hide such a job.
func checkManifestLeftOut(manifest Manifest, rows LeftOutJobs) error {
	named := noLeftOutJobs()
	if manifest.LeftOutJobs != nil {
		named = *manifest.LeftOutJobs
	}

	if !sameLeftOut(named, rows) {
		return fmt.Errorf("the manifest names %d jobs without a body, and the jobs table holds %d: %w",
			named.Count, rows.Count, ErrCorrupt)
	}

	return nil
}

// maxLeftOutTextBytes bounds one audit text of left out jobs. It is below the
// bound of a restore event.
const maxLeftOutTextBytes = 2000

// Texts returns the texts that name each job of l, for the audit log and for
// the output of a command. Each text is one line of printable ASCII after head,
// starts with head and holds as many jobs as fit into its bound. A last text
// gives the number of the jobs past MaxLeftOutJobs.
func (l LeftOutJobs) Texts(head string) []string {
	var (
		texts []string
		text  strings.Builder
	)

	flush := func() {
		if text.Len() > 0 {
			texts = append(texts, head+text.String())
			text.Reset()
		}
	}

	for i := range l.Jobs {
		one := leftOutText(&l.Jobs[i])

		if text.Len() > 0 {
			one = "; " + one
		}

		if len(head)+text.Len()+len(one) > maxLeftOutTextBytes {
			flush()

			one = strings.TrimPrefix(one, "; ")
		}

		text.WriteString(one)
	}

	flush()

	if more := l.Count - len(l.Jobs); more > 0 {
		texts = append(texts, head+strconv.Itoa(more)+" more jobs, which the job list of each namespace names")
	}

	return texts
}

// leftOutText names one job. Defense in depth: addLeftOut cleans each field. This
// function cleans them again at the point of use, because a manifest or a
// stored report can come from another writer.
func leftOutText(j *LeftOutJob) string {
	return "job " + cleanJobField(j.ID) + " of unit " + cleanJobField(j.UnitID) + " in namespace " +
		cleanJobField(j.Namespace) + ", " + cleanJobField(j.State) + " at " + j.EndedAt.UTC().Format(time.RFC3339)
}

// leftOutEntries returns the audit entries of backup id for the jobs of left.
// The server made the decision, so it is the subject.
func leftOutEntries(id ID, left LeftOutJobs, at time.Time) []audit.Entry {
	head := "backup " + id.String() + " left out the unreadable record of ended jobs: "
	texts := left.Texts(head)
	entries := make([]audit.Entry, 0, len(texts))

	for _, text := range texts {
		entries = append(entries, audit.Entry{
			At: at.UTC(), Namespace: audit.ServerScope, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
			Action: string(identity.ActionServerBackup), Object: text, Version: "", ValuePath: "", ValueCount: nil,
			Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
			Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
			FenceVersion: 0, Reason: "", PrincipalKind: audit.PrincipalKindService, JobID: "", Origin: nil,
		})
	}

	return entries
}
