package ipallow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errNoAppender = errors.New("the store cannot record an IP allowlist lock")

// RecordLock records a change of the static lock at startup. The store
// compares and appends under the audit lock of the namespace.
func RecordLock(ctx context.Context, store audit.ConditionalAppender, fence namespace.Fence, on bool) error {
	if store == nil {
		return errNoAppender
	}
	rec := LockEntry(on, fence.Namespace)
	if _, _, err := store.AppendIfNewestDiffers(ctx, fence, rec.Entry, rec.Differs); err != nil {
		return fmt.Errorf("record the IP allowlist lock of %q: %w", fence.Namespace, err)
	}
	return nil
}

// LockEntry builds the conditional entry for startup or the create transaction.
// A lock to on needs a record only after a lock to off.
func LockEntry(on bool, name namespace.Name) audit.Conditional {
	state := map[bool]string{true: "on", false: "off"}[on]
	entry := audit.Entry{
		At:         time.Now().UTC(),
		Namespace:  name,
		Subject:    "server",
		IDPSubject: "",
		TokenID:    "",
		Action:     "ip-allowlist.lock-applied",
		Object:     "namespace:" + name.String(),
		ObjectID:   "",
		Version:    "",
		ValuePath:  SettingEnabled,
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: "state", Old: nil, New: state, Layer: "static", TakesEffect: ""},
		},
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelStartup,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "the static layer locks the IP allowlists " + state,
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
	return audit.Conditional{Entry: entry, Differs: func(newest audit.Entry, found bool) bool {
		if !found {
			return !on
		}
		return len(newest.Changes) != 1 || newest.Changes[0].Key != "state" || newest.Changes[0].New != state
	}}
}
