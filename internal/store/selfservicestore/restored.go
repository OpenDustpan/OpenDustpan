package selfservicestore

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ActionRestoreEndRequest is the action of the audit entry of a revision that a
// restore ended. The server acts on its own here: the step has no caller. The
// audit entry of the restore names the person who asked for it.
const ActionRestoreEndRequest = "restore:end-self-service-revision"

// InFlightRow names a revision in flight, with the version of its request.
type InFlightRow struct {
	Ref     selfservice.RequestRef
	Number  int64
	Version int64
}

// RestoreTx is the transaction that puts restored data live. Its reads and
// writes see the restored rows and the durable operations that the restore
// keeps.
type RestoreTx interface {
	RequestTx
	// InFlight returns each revision in flight of every namespace.
	InFlight(ctx context.Context) ([]InFlightRow, error)
}

// EndRestored ends each revision in flight of the restored data as failed, with
// the reason selfservice.ReasonRestored, the message
// selfservice.RestoredMessage and one audit entry for each revision. It runs in
// the transaction that puts the data live, so no reader sees a restored
// revision in flight. An error fails the restore.
//
// A create starts its operation of KindQuota, as each other failed create does.
// The request keeps its unit and its quota keys, and the reservation stays open
// until that operation ends it. restore is the ID of the restore, or empty.
func EndRestored(ctx context.Context, tx RestoreTx, restore string) error {
	rows, err := tx.InFlight(ctx)
	if err != nil {
		return err
	}

	for i := range rows {
		if err := endRevision(ctx, tx, &rows[i], restore); err != nil {
			return fmt.Errorf("end the restored revision %d of %s: %w", rows[i].Number, rows[i].Ref, err)
		}
	}

	return nil
}

func endRevision(ctx context.Context, tx RequestTx, r *InFlightRow, restore string) error {
	c, err := readChange(ctx, tx, r.Ref, int(r.Number), r.Version)
	if err != nil {
		return err
	}

	c.quotaKey = selfservice.RestoredQuotaKey(c.rev.Key(), ident.NewID(""))

	was := c.rev.State

	rev, err := c.apply(ctx, tx, &selfservice.RevisionChange{
		Ref: r.Ref, To: selfservice.StateFailed, Job: "", JobVersion: 0, Reason: selfservice.ReasonRestored,
		Failures: []selfservice.Failure{{
			Input: "", Code: selfservice.FailureRestored, Message: selfservice.RestoredMessage,
		}},
		Applied: nil, Provision: nil, Unit: identity.Object{}, Number: int(r.Number), Version: r.Version,
	})
	if err != nil {
		return err
	}

	why := fmt.Sprintf("restored: revision %d was %s in the backup.", rev.Number, was)
	if restore != "" {
		why = fmt.Sprintf("restored: revision %d was %s in the backup of the restore %s.", rev.Number, was, restore)
	}

	return tx.Append(ctx, []audit.Entry{revisionEntry(c.now, &c, was, writer{
		subject: history.ServerSubject, kind: "", token: "", action: ActionRestoreEndRequest,
		version: "", job: "", reason: why + " " + selfservice.RestoredMessage,
	})})
}

// writer is who changes a revision, and why.
type writer struct {
	subject, kind, token string
	action               string
	version              string
	job                  string
	reason               string
}

// revisionEntry returns the audit entry of the change c of a revision that was
// in the state was. It names the request by its reference and its ID, and the
// revision by its number.
func revisionEntry(at time.Time, c *change, was selfservice.RevisionState, w writer) audit.Entry {
	old := string(was)

	changes := []audit.Change{
		{Key: "revision", Old: nil, New: strconv.FormatInt(c.row.Number, 10), Layer: "", TakesEffect: ""},
		{Key: "state", Old: &old, New: c.row.State, Layer: "", TakesEffect: ""},
	}
	if c.rev.Applied != nil {
		changes = append(changes, c.rev.Applied.Changes()...)
	}

	return audit.Entry{
		At: at, Namespace: c.ref().Namespace, Subject: w.subject, IDPSubject: "", TokenID: w.token,
		Action: w.action, Object: c.ref().String(), Version: w.version, ValuePath: "", ValueCount: nil,
		Changes: changes, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: c.req.ID, PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: w.kind, JobID: w.job, Reason: w.reason, Origin: nil,
	}
}
