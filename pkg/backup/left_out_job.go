package backup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// LeftOutJobBody is the body that a backup writes for a job that ended and
// whose body the server cannot read. The row keeps its other columns, so the
// job history keeps the line of the job, and the backup holds no byte of the
// damaged body. No job that the server writes has this body, so the server
// lists such a row as a damaged job, before and after a restore.
const LeftOutJobBody = `{"leftOut":true}`

// The reasons why the server cannot read the body of a job row. The job store
// answers one of them for each damaged row.
const (
	ReasonBodyJSON         = "the body is not JSON"
	ReasonBodyValue        = "the body holds a value that this version does not know"
	ReasonBodyUnit         = "the body holds a unit reference that this version does not know"
	ReasonBodyTrigger      = "the body holds a trigger reference that is not valid"
	ReasonBodyVerification = "the body holds a verification note that is not valid"
	ReasonBodyCleanup      = "the body holds a delivery intent, a record of no push or a cleanup that is not valid"
	ReasonRowUnit          = "the body names another namespace or unit than its row"
	ReasonBodyDecode       = "the body does not decode"
	// ReasonLeftOutBefore is the reason of a job whose body an earlier backup
	// left out, before a restore brought the row to this server.
	ReasonLeftOutBefore = "a backup left out the body, because the server could not read it"
	// ReasonLeftOutValue and ReasonLeftOutUnit stand for ReasonBodyValue and
	// ReasonBodyUnit in the list of a backup. A newer version can have written
	// such a body, and a backup by that version then keeps it.
	ReasonLeftOutValue = ReasonBodyValue + leftOutRerun
	ReasonLeftOutUnit  = ReasonBodyUnit + leftOutRerun
	// ReasonNotKnown stands for each other reason.
	ReasonNotKnown = "a reason that this version does not know"
)

// leftOutRerun tells the operator what helps when a newer version wrote the
// body.
const leftOutRerun = "; if a newer version wrote it, run the backup again when each server has that version"

// knownLeftOutReason returns reason when it is one of the fixed reasons, with
// the help for a body that a newer version can have written, and
// ReasonNotKnown for each other text. No check can prove the reason of a
// manifest, so a free text could name a job that the backup does not hold. A
// reason of a newer version is not an error: this version still restores the
// backup.
func knownLeftOutReason(reason string) string {
	switch reason {
	case ReasonBodyValue:
		return ReasonLeftOutValue
	case ReasonBodyUnit:
		return ReasonLeftOutUnit
	case ReasonBodyJSON, ReasonBodyTrigger, ReasonBodyCleanup, ReasonBodyVerification, ReasonRowUnit, ReasonBodyDecode,
		ReasonLeftOutBefore, ReasonLeftOutValue, ReasonLeftOutUnit:
		return reason
	default:
		return ReasonNotKnown
	}
}

// MaxLeftOutJobs bounds the jobs that a LeftOutJobs names. Its count has no
// bound.
const MaxLeftOutJobs = 1000

// LeftOutJob is one ended job whose body a backup left out. A row of a backup
// is untrusted input, so each text is cut to a bound, and each name has only
// the characters of an ID.
type LeftOutJob struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	// UnitID is the unit ID of the row.
	UnitID string `json:"unitID"`
	State  string `json:"state"`
	// Reason says why the server that made the backup could not read the body.
	// The rows of the backup do not hold it, so no check can prove it.
	Reason string `json:"reason"`
	// CreatedAt is the time of the job start. It is not set when the row holds
	// a time outside the range of leftOutTime.
	CreatedAt time.Time `json:"createdAt,omitzero"`
	// EndedAt is the time of the last state change of the job. It is not set
	// when the row holds a time outside the range of leftOutTime.
	EndedAt time.Time `json:"endedAt,omitzero"`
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

// maxLeftOutMs is the last millisecond of the year 9999, the last year that a
// JSON time can hold.
const maxLeftOutMs = 253402300799999

// leftOutTime returns the time ms of a row. A row with a damaged body can hold
// a damaged time too, and a time that JSON refuses would stop each backup. A
// time that is not after 1970 and in the range of JSON becomes the zero time,
// which the answers omit and which the texts name as unknown.
func leftOutTime(ms int64) time.Time {
	if ms <= 0 || ms > maxLeftOutMs {
		return time.Time{}
	}

	return time.UnixMilli(ms).UTC()
}

// cleanLeftOutName cuts s to the longest name of the server and replaces each
// character that no ID and no namespace name holds. A row then cannot imitate
// the text around its name.
func cleanLeftOutName(s string) string {
	var b strings.Builder

	n := 0

	for _, r := range s {
		if n == namespace.MaxNameLength {
			b.WriteString("...")

			break
		}

		// The "x" is here because an ID does not start with "." or "-".
		if c := "x" + string(r); !ident.Valid(c, len(c)) {
			r = '?'
		}

		b.WriteRune(r)

		n++
	}

	return b.String()
}

// addLeftOut counts the job of row in l, and names it with reason when the
// bound allows it.
func addLeftOut(l *LeftOutJobs, row *JobRow, reason string) {
	l.Count++

	if len(l.Jobs) >= MaxLeftOutJobs {
		return
	}

	l.Jobs = append(l.Jobs, LeftOutJob{
		ID: cleanLeftOutName(row.ID), Namespace: cleanLeftOutName(row.Namespace),
		UnitID: cleanLeftOutName(row.UnitID), State: cleanLeftOutName(row.State), Reason: knownLeftOutReason(reason),
		CreatedAt: leftOutTime(row.CreatedMs), EndedAt: leftOutTime(row.ChangedMs),
	})
}

// sameLeftOut reports whether x and y name the same jobs. It does not compare
// the reasons, because the rows of a backup do not hold them.
func sameLeftOut(x, y LeftOutJobs) bool {
	return x.Count == y.Count && slices.EqualFunc(x.Jobs, y.Jobs, func(a, b LeftOutJob) bool {
		sameTimes := a.CreatedAt.Equal(b.CreatedAt) && a.EndedAt.Equal(b.EndedAt)
		a.CreatedAt, a.EndedAt, a.Reason = b.CreatedAt, b.EndedAt, b.Reason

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
	reason := ReasonLeftOutBefore

	if row.Body != LeftOutJobBody {
		readErr := f.checker.CheckJobRow(row)
		if readErr == nil {
			return values, nil
		}

		reason = damagedReason(readErr)
	}

	row.Body = LeftOutJobBody
	if !f.accepts(&row) {
		// The restore refuses the row also with the short body, for example a
		// job that did not end. The row stays as it is, and the check of the
		// backup names it.
		return values, nil
	}

	addLeftOut(&f.left, &row, reason)

	out := slices.Clone(values)
	out[pos[portColBody]] = LeftOutJobBody

	return out, nil
}

// accepts reports whether a restore accepts row, which has the short body.
func (f *jobBodyFilter) accepts(row *JobRow) bool {
	left, err := checkJobRow(f.checker, row)

	return err == nil && left
}

// damagedReason returns the reason of err when it is a *DamagedJobError. Any
// other error has no text that is safe to show.
func damagedReason(err error) string {
	if damaged, ok := errors.AsType[*DamagedJobError](err); ok && damaged != nil {
		return damaged.Reason()
	}

	return ReasonNotKnown
}

// portableRow returns values with the types that a table file gives them back.
// A table file also replaces invalid UTF-8, and this function does not.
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

// ReasonLeftOutRowID is the reason of a row that has the body of a job that a
// backup left out, and whose job ID or unit ID is not a stable ID.
const ReasonLeftOutRowID = "the backup left out the body of a job whose row holds an ID that is not valid"

// errLeftOutList reports a list of left out jobs that no backup writes.
var errLeftOutList = errors.New("the list of the jobs without a body is not valid")

// validLeftOut checks the list of a manifest that a target holds: the count and
// the number of the jobs agree, each job ended, and each text is clean. An
// answer shows the manifest before a check compares it with the rows, so a
// changed manifest never brings a control character or a list without a bound into
// an answer.
func validLeftOut(l *LeftOutJobs) error {
	if l == nil {
		return nil
	}

	if l.Count < 1 || len(l.Jobs) != min(l.Count, MaxLeftOutJobs) {
		return fmt.Errorf("%w: %d jobs with a count of %d", errLeftOutList, len(l.Jobs), l.Count)
	}

	for i := range l.Jobs {
		j := &l.Jobs[i]

		clean := j.ID == cleanLeftOutName(j.ID) && j.Namespace == cleanLeftOutName(j.Namespace) &&
			j.UnitID == cleanLeftOutName(j.UnitID) && j.Reason == cleanJobField(j.Reason)
		if !clean {
			return fmt.Errorf("%w: job %d holds a text that is not clean", errLeftOutList, i)
		}

		if !job.State(j.State).Terminal() {
			return fmt.Errorf("%w: job %d did not end", errLeftOutList, i)
		}
	}

	return nil
}

// checkManifestLeftOut compares the jobs that the rows of a backup say it left
// out with the jobs that its manifest names, and returns the jobs of the
// manifest, which also hold the reasons. It returns ErrCorrupt when they
// differ. Only this comparison proves the list of a manifest: an answer that
// shows a manifest without a check can hide or invent a job when somebody
// changed the backup target.
func checkManifestLeftOut(manifest Manifest, rows LeftOutJobs) (LeftOutJobs, error) {
	named := noLeftOutJobs()
	if manifest.LeftOutJobs != nil {
		named = *manifest.LeftOutJobs
	}

	if !sameLeftOut(named, rows) {
		return noLeftOutJobs(), fmt.Errorf("the manifest names %d jobs without a body, and the jobs table holds %d: %w",
			named.Count, rows.Count, ErrCorrupt)
	}

	// The list of the caller goes to the audit log and to the answers, so it
	// holds no free text.
	named.Jobs = slices.Clone(named.Jobs)
	for i := range named.Jobs {
		named.Jobs[i].Reason = knownLeftOutReason(named.Jobs[i].Reason)
	}

	return named, nil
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
	at := "an unknown time"
	if !j.EndedAt.IsZero() {
		at = j.EndedAt.UTC().Format(time.RFC3339)
	}

	return "job " + cleanLeftOutName(j.ID) + " of unit " + cleanLeftOutName(j.UnitID) + " in namespace " +
		cleanLeftOutName(j.Namespace) + ", " + cleanLeftOutName(j.State) + " at " + at +
		" (" + knownLeftOutReason(j.Reason) + ")"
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
