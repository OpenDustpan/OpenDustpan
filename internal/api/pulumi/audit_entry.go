package pulumi

import (
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// changeAudit holds the facts of one audit entry for a change of a unit: the
// request, the caller, the unit and the action that the route declares.
type changeAudit struct {
	request   *http.Request
	principal identity.Principal
	object    identity.Object
	action    identity.Action
}

// auditDetail is what one audit entry of a request records beyond the
// request and the caller: the time, the action, the state version, the
// value path, the value count, the kind and the outcome.
type auditDetail struct {
	at         time.Time
	action     string
	version    string
	valuePath  string
	valueCount *int64
	kind       audit.Kind
	outcome    audit.Outcome
}

// requestEntry returns the audit entry of the request r by the principal p on
// obj, with detail. It is the one place that fills the facts of the request:
// the address, the user agent, the channel and the request ID of ctx. The
// store assigns the sequence, the previous hash and the hash on append.
func requestEntry(
	r *http.Request, p identity.Principal, obj identity.Object, detail auditDetail,
) audit.Entry {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	return audit.Entry{
		At:            detail.at,
		Namespace:     obj.Namespace(),
		Subject:       p.Subject,
		IDPSubject:    "",
		TokenID:       p.TokenID,
		Action:        detail.action,
		Object:        obj.String(),
		Version:       detail.version,
		ValuePath:     detail.valuePath,
		ValueCount:    detail.valueCount,
		Changes:       nil,
		SourceIP:      facts.SourceIP(),
		UserAgent:     facts.UserAgent(),
		Channel:       facts.Channel(),
		Kind:          detail.kind,
		Outcome:       detail.outcome,
		RequestID:     facts.RequestID(),
		ObjectID:      obj.UnitID(),
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: string(p.Kind),
		JobID:         p.JobID,
		Origin:        nil,
	}
}

// changeEntry returns the audit entry of the kind change for a. The store
// appends it in the transaction of the change, so the change and its entry
// commit together or not at all (fail closed). The service stamps the time of
// the change on it.
func changeEntry(a changeAudit) audit.Entry {
	return requestEntry(a.request, a.principal, a.object, auditDetail{
		at:         time.Time{},
		action:     string(a.action),
		version:    "",
		valuePath:  "",
		valueCount: nil,
		kind:       audit.KindChange,
		outcome:    audit.OutcomeSuccess,
	})
}

// gateDecisionChange is the key of the change that names the decision record
// of the state.write gates in the audit entry of a restore.
const gateDecisionChange = "gate-decision"

// restoreEntry returns the template of the audit entry of a restore of the
// stack obj by the principal p: an entry of the kind change for unit:write,
// with the facts of the request r. When the state.write gates wrote the
// decision record that allowed the restore, the change gate-decision names
// it. The update service adds the time, the stack ID, the new version and the
// versions of the restore.
func restoreEntry(r *http.Request, p identity.Principal, obj identity.Object, record gate.RecordID) audit.Entry {
	e := changeEntry(changeAudit{request: r, principal: p, object: obj, action: identity.ActionUnitWrite})
	if record != "" {
		e.Changes = []audit.Change{
			{Key: gateDecisionChange, Old: nil, New: string(record), Layer: "", TakesEffect: ""},
		}
	}

	return e
}
