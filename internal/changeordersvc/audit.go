package changeordersvc

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
)

// The keys of the changes of an entry of a change order.
const (
	keyChangeOrder = "changeOrder"
	keyRevision    = "revision"
	keyTitle       = "title"
	keyIdleDays    = "idleDays"
	// keyUnitPrefix starts the key of each unit: "unit." and the position of
	// the unit with three digits, so the keys sort in the order of the units.
	keyUnitPrefix = "unit."
)

// day is the unit of the idle time of an expiry entry.
const day = 24 * time.Hour

// UnitKey returns the change key of the unit at position i of a create
// entry: "unit." and i with three digits, for example "unit.007". The audit
// log sorts the changes of an entry by key, so the keys keep the order of the
// units.
func UnitKey(i int) string {
	return fmt.Sprintf("%s%03d", keyUnitPrefix, i)
}

// UnitValue returns the change value of the unit u of a create entry: the
// stable unit ID, one space and the unit reference.
func UnitValue(u identity.Object) string {
	return u.UnitID() + " " + u.String()
}

// change returns one change that records a value.
func change(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

// entry returns the template of an entry of the change order o: the subject,
// the action changeorder:author, the kind change, the outcome success and the
// namespace as the object. An entry never holds the description.
func entry(ctx context.Context, subject, tokenID string, kind identity.Kind, o changeorder.Order) audit.Entry {
	return audit.Entry{
		At: o.UpdatedAt(), Namespace: o.Namespace(), Subject: subject, IDPSubject: "", TokenID: tokenID,
		Action: string(identity.ActionChangeOrderAuthor), Object: identity.NamespaceObject(o.Namespace()).String(),
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelFrom(ctx), Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: requestid.FromContext(ctx), ObjectID: o.ID().String(),
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: string(kind), JobID: "",
		Reason: "", Origin: nil,
	}
}

// createEntry returns the entry of the create of o by p. The changes hold the
// ID, the revision 1, the title and one change for each unit, in the order of
// the units.
func (s *Service) createEntry(
	ctx context.Context, p identity.Principal, actor changeorder.Actor, o changeorder.Order,
) audit.Entry {
	e := entry(ctx, p.Subject, p.TokenID, actor.Kind, o)

	rev := o.Current()
	e.Changes = []audit.Change{
		change(keyChangeOrder, o.ID().String()),
		change(keyRevision, strconv.Itoa(rev.Number())),
		change(keyTitle, o.Title()),
	}

	units := rev.Units()
	for i := range units {
		e.Changes = append(e.Changes, change(UnitKey(i), UnitValue(units[i])))
	}

	return e
}

// closeEntry returns the entry of the close of o by p with reason. The time
// and the version are those of the close. The reason is in the field Reason.
func (s *Service) closeEntry(
	ctx context.Context, p identity.Principal, actor changeorder.Actor, o changeorder.Order, reason string,
) audit.Entry {
	e := entry(ctx, p.Subject, p.TokenID, actor.Kind, o)
	e.At = s.now().UTC().Truncate(time.Millisecond)
	e.Reason = reason
	e.Changes = []audit.Change{
		change(keyChangeOrder, o.ID().String()),
		change(keyRevision, strconv.Itoa(o.Current().Number())),
	}

	return e
}

// expireEntry returns the entry of the expiry of o at now. The subject is the
// instance that runs the schedule, of the kind service. The changes hold the
// whole days since the last write.
func (s *Service) expireEntry(ctx context.Context, o changeorder.Order, now time.Time) audit.Entry {
	e := entry(ctx, s.instance, "", identity.KindService, o)
	e.At = now.UTC().Truncate(time.Millisecond)
	e.Channel = audit.ChannelAPI
	e.Changes = []audit.Change{
		change(keyChangeOrder, o.ID().String()),
		change(keyRevision, strconv.Itoa(o.Current().Number())),
		change(keyIdleDays, strconv.Itoa(int(now.Sub(o.UpdatedAt())/day))),
	}

	return e
}
