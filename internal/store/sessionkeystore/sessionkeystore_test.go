package sessionkeystore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/store/sessionkeystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// errWrite reports a write that the case did not expect.
var errWrite = errors.New("the write reached the transaction")

// refuseTx is a Tx that fails each call, so a case proves that a check
// refused the input before any write.
type refuseTx struct{}

func (refuseTx) Insert(context.Context, session.WrappedKey) (bool, error) { return false, errWrite }

func (refuseTx) List(context.Context) ([]session.WrappedKey, error) { return nil, errWrite }

func (refuseTx) RetiredAt(context.Context, string) (time.Time, bool, error) {
	return time.Time{}, false, errWrite
}

func (refuseTx) Retire(context.Context, string, time.Time) (int64, error) { return 0, errWrite }

func (refuseTx) SetSealsUntil(context.Context, string, time.Time) error { return errWrite }

func (refuseTx) Append(context.Context, audit.Entry) error { return errWrite }

// fixedTime is the time of the entries and the versions of the cases.
func fixedTime() time.Time {
	return time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
}

// entry returns a valid entry of the scope @server.
func entry() audit.Entry {
	return audit.Entry{
		At: fixedTime(), Namespace: audit.ServerScope, Subject: "server", IDPSubject: "", TokenID: "",
		Action: sessionkeysvc.ActionKeyAdded, Object: "session-key:x", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelStartup, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// key returns a valid version.
func key() session.WrappedKey {
	now := fixedTime()

	return session.WrappedKey{
		CreatedAt: now, SealsFrom: now, SealsUntil: time.Time{}, RetiredAt: time.Time{},
		ID: "sk-aaaaaaaaaaaaaaaaaaaa", WrapperID: "builtin-0", Ciphertext: []byte{1},
	}
}

// TestHostileInputNeverReachesTheTransaction sends each hostile input
// straight to the shared writes, as if the adapter had not checked it.
func TestHostileInputNeverReachesTheTransaction(t *testing.T) {
	t.Parallel()

	otherScope := entry()
	otherScope.Namespace = "acme"

	noSubject := entry()
	noSubject.Subject = ""

	quoted := key()
	quoted.ID = "sk-a';drop table x;--aa"

	early := key()
	early.SealsFrom = early.CreatedAt.Add(-time.Millisecond)

	adds := map[string]struct {
		k    session.WrappedKey
		e    audit.Entry
		want error
	}{
		"an ID with a quote":             {k: quoted, e: entry(), want: session.ErrInvalid},
		"a seal before the creation":     {k: early, e: entry(), want: session.ErrInvalid},
		"an entry of another scope":      {k: key(), e: otherScope, want: audit.ErrInvalidEntry},
		"an entry that fails validation": {k: key(), e: noSubject, want: audit.ErrInvalidEntry},
	}

	for name, c := range adds {
		if err := sessionkeystore.Add(t.Context(), refuseTx{}, c.k, c.e); !errors.Is(err, c.want) {
			t.Errorf("Add with %s = %v, want %v", name, err, c.want)
		}

		if _, err := sessionkeystore.AddFirst(t.Context(), refuseTx{}, c.k, c.e); !errors.Is(err, c.want) {
			t.Errorf("AddFirst with %s = %v, want %v", name, err, c.want)
		}
	}

	retires := map[string]struct {
		e    audit.Entry
		at   time.Time
		ids  []string
		want error
	}{
		"no ID":            {ids: nil, at: fixedTime(), e: entry(), want: session.ErrInvalid},
		"a zero time":      {ids: []string{key().ID}, at: time.Time{}, e: entry(), want: session.ErrInvalid},
		"an ID with a ';'": {ids: []string{quoted.ID}, at: fixedTime(), e: entry(), want: session.ErrInvalid},
		"a bad entry":      {ids: []string{key().ID}, at: fixedTime(), e: noSubject, want: audit.ErrInvalidEntry},
	}

	for name, c := range retires {
		if err := sessionkeystore.Retire(t.Context(), refuseTx{}, c.ids, c.at, c.e); !errors.Is(err, c.want) {
			t.Errorf("Retire with %s = %v, want %v", name, err, c.want)
		}
	}
}
