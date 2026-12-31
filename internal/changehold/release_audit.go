package changehold

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// RecoveryFile is the disposition of one recovery file of a held job in the
// success audit entry of a release. Result is kept, lost or none. Disposition
// is stored, kept, lost or no-file. The entry holds no file content.
type RecoveryFile struct {
	Job           string `json:"job"`
	Attempt       string `json:"attempt,omitempty"`
	Invocation    string `json:"invocation,omitempty"`
	Step          string `json:"step,omitempty"`
	Result        string `json:"result"`
	Reason        string `json:"reason,omitempty"`
	Disposition   string `json:"disposition"`
	StoredVersion string `json:"storedVersion,omitempty"`
	Size          *int64 `json:"size,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
}

// Prepare returns the ends and the single success entry for an authorized
// release. The store supplies the current namespace fence, all the rows and
// database time from the same transaction. It must check competing writers
// and commit the state changes, ends and audit entry together. The append
// assigns the fence version and chain fields.
func (r *Release) Prepare(rows []Row, current namespace.Fence, now time.Time) ([]Hold, audit.Entry, error) {
	return r.PrepareWithRecovery(rows, current, now, nil)
}

// PrepareWithRecovery is Prepare with the recovery file dispositions read in
// the same transaction. The success entry records them with the jobs.
func (r *Release) PrepareWithRecovery(
	rows []Row, current namespace.Fence, now time.Time, files []RecoveryFile,
) ([]Hold, audit.Entry, error) {
	var none audit.Entry
	switch {
	case r == nil || strings.TrimSpace(r.Principal.Subject) == "":
		return nil, none, identity.ErrUnauthenticated
	case !ReleasePerson(r.Principal, &r.By):
		return nil, none, identity.ErrDenied
	case !r.Unit.IsUnit() || !KnownUnitID(r.Unit.UnitID()),
		current.Namespace == "" || r.Unit.Namespace() != current.Namespace:
		return nil, none, identity.ErrInvalidObject
	case current != r.Fence:
		return nil, none, namespace.ErrFenced
	}

	u := Unit{ID: r.Unit.UnitID(), Namespace: current.Namespace.String(), Name: r.Unit.UnitName(), Noun: ""}
	ends, err := r.Request.Prepare(rows, u, r.Principal.Subject, now)
	if err != nil {
		return nil, none, err
	}

	entry, err := r.successEntry(ends, now, files)
	if err != nil {
		return nil, none, err
	}

	return ends, entry, nil
}

func (r *Release) successEntry(ends []Hold, now time.Time, files []RecoveryFile) (audit.Entry, error) {
	// A job can have several phases. List it once, independent of the order
	// of the request and of the query. JSON keeps the IDs distinct.
	jobs := make([]string, len(ends))
	for i := range ends {
		jobs[i] = ends[i].Job
	}
	slices.Sort(jobs)
	encoded, err := json.Marshal(slices.Compact(jobs))
	if err != nil {
		return audit.Entry{}, fmt.Errorf("encode the jobs of the release: %w", err)
	}

	filesJSON, err := json.Marshal(files)
	if err != nil {
		return audit.Entry{}, fmt.Errorf("encode the recovery files of the release: %w", err)
	}
	if files == nil {
		filesJSON = []byte("[]")
	}

	var entry audit.Entry
	entry.At, entry.Namespace = now.UTC(), r.Fence.Namespace
	entry.Subject, entry.TokenID = r.Principal.Subject, r.Principal.TokenID
	entry.PrincipalKind = audit.PrincipalKindPerson
	entry.Action = string(identity.ActionUnitWriteForced)
	entry.Object, entry.ObjectID = r.Unit.String(), r.Unit.UnitID()
	entry.Outcome, entry.Kind, entry.Reason = audit.OutcomeSuccess, audit.KindChange, r.Request.Reason
	entry.SourceIP, entry.UserAgent, entry.RequestID = r.By.SourceIP, r.By.UserAgent, r.By.RequestID
	entry.Channel, entry.Origin = r.By.Channel, r.By.Origin
	entry.Changes = []audit.Change{
		{Key: "changeHold", Old: nil, New: string(EndReleased), Layer: "", TakesEffect: ""},
		{Key: "jobs", Old: nil, New: string(encoded), Layer: "", TakesEffect: ""},
		{Key: "recoveryFiles", Old: nil, New: string(filesJSON), Layer: "", TakesEffect: ""},
	}
	if err := entry.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("prepare the audit entry of the release: %w", err)
	}

	return entry, nil
}
