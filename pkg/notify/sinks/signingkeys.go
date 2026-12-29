package sinks

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The refusals of a change of the signing keys of a sink.
var (
	// ErrNoSigningKeys reports a sink whose kind has no signing keys.
	ErrNoSigningKeys = errors.New("only a webhook destination has signing keys")
	// ErrSigningKeyLimit reports an added key on a sink that has
	// notify.MaxSigningSecrets keys.
	ErrSigningKeyLimit = errors.New("the notification destination has two signing keys")
	// ErrSigningKeyLast reports a delete of the only key of a sink.
	ErrSigningKeyLast = errors.New("a webhook destination needs one signing key")
	// ErrSigningKeyNotFound reports a key ID that the sink does not have.
	ErrSigningKeyNotFound = errors.New("signing key not found")
)

// AddedSigningKey is a signing key that AddSigningKey made. Value is set
// once, here, and no other call answers it.
type AddedSigningKey struct {
	Sink  notify.Sink
	ID    string
	Value string
}

// AddSigningKey makes a second signing key for the webhook sink id in ns. From
// then on, each request to the receiver has one signature of each key, so the
// receiver can move to the new key at any time. The subscriptions of the sink
// keep sending. It returns ErrNoSigningKeys, ErrSigningKeyLimit,
// notify.ErrNotFound, notify.ErrConflict when another write changed the sink
// at the same time, namespace.ErrNotFound, namespace.ErrNotHome or
// namespace.ErrFenced.
func (s *Service) AddSigningKey(
	ctx context.Context, c *Caller, ns namespace.Name, id string,
) (AddedSigningKey, error) {
	next, err := s.keyedSink(ctx, ns, id)
	if err != nil {
		return AddedSigningKey{}, err
	}

	// Defense in depth: notify.Sink.Validate and notify.Sign refuse a third key
	// too. This check stays so that the caller gets the reason.
	if len(next.SigningKeyIDs()) >= notify.MaxSigningSecrets {
		return AddedSigningKey{}, fmt.Errorf("add a signing key to sink %s: %w", id, ErrSigningKeyLimit)
	}

	key, err := NewSigningKey()
	if err != nil {
		return AddedSigningKey{}, err
	}

	ref := ident.NewID("itm-")
	next.SecretRefs = append(slices.Clone(next.SecretRefs), ref)

	sealed, err := s.sealer.Seal(ctx, next, []notify.SinkSecret{{Ref: ref, Value: key}})
	if err != nil {
		return AddedSigningKey{}, fmt.Errorf("add a signing key: %w", err)
	}

	next, err = s.putKeys(ctx, c, ns, keyChange{sink: next, sealed: sealed, verb: "add-signing-key", key: ref})
	if err != nil {
		return AddedSigningKey{}, err
	}

	return AddedSigningKey{Sink: next, ID: ref, Value: string(key)}, nil
}

// DeleteSigningKey deletes the signing key keyID of the webhook sink id in ns.
// A request that starts after the delete has no signature of that key. A request
// that the server prepared before the delete can still have one. It returns
// ErrNoSigningKeys, ErrSigningKeyNotFound, ErrSigningKeyLast, and the errors of
// the sink and of the namespace that AddSigningKey returns.
func (s *Service) DeleteSigningKey(ctx context.Context, c *Caller, ns namespace.Name, id, keyID string) error {
	next, err := s.keyedSink(ctx, ns, id)
	if err != nil {
		return err
	}

	keys := next.SigningKeyIDs()

	switch {
	// Only the keys are searched, so the ID of the URL item is not found and a
	// caller cannot delete the URL here.
	case !slices.Contains(keys, keyID):
		return fmt.Errorf("delete a signing key of sink %s: %w", id, ErrSigningKeyNotFound)
	// Defense in depth: notify.Sink.Validate refuses a webhook sink with no key
	// too. This check stays so that the caller gets the reason.
	case len(keys) == 1:
		return fmt.Errorf("delete a signing key of sink %s: %w", id, ErrSigningKeyLast)
	}

	next.SecretRefs = slices.DeleteFunc(slices.Clone(next.SecretRefs), func(ref string) bool { return ref == keyID })

	_, err = s.putKeys(ctx, c, ns, keyChange{sink: next, sealed: nil, verb: "delete-signing-key", key: keyID})

	return err
}

// keyedSink returns the webhook sink id of ns, or ErrNoSigningKeys for a sink
// of another kind, or notify.ErrNoURL for a sink that needs a new URL before
// any other write.
func (s *Service) keyedSink(ctx context.Context, ns namespace.Name, id string) (notify.Sink, error) {
	sink, err := s.Get(ctx, ns, id)
	if err != nil {
		return notify.Sink{}, err
	}

	if sink.Kind != notify.SinkWebhook {
		return notify.Sink{}, fmt.Errorf("sink %s: %w", id, ErrNoSigningKeys)
	}

	// The store refuses each write of a sink whose stored host fails the
	// allowlist of today. This check stays so that the caller learns that the
	// URL comes first, and not that a field of the request is wrong.
	if sink.HostNeedsUpdate() {
		return notify.Sink{}, fmt.Errorf("sink %s: %w", id, notify.ErrNoURL)
	}

	return sink, nil
}

// keyChange is one change of the signing keys of a sink. sink holds the
// version that the service read, so a change that another write overtook is
// notify.ErrConflict and never undoes that write.
type keyChange struct {
	sink   notify.Sink
	sealed []notify.SealedSecret
	verb   string
	key    string
}

// putKeys stores ch with an audit entry that names the key by its ID, and
// returns the stored sink.
func (s *Service) putKeys(ctx context.Context, c *Caller, ns namespace.Name, ch keyChange) (notify.Sink, error) {
	fence, err := s.fence(ctx, ns)
	if err != nil {
		return notify.Sink{}, err
	}

	e := s.entryWith(c, ns, ch.sink.ID, ch.verb, audit.OutcomeSuccess)
	e.Reason = "signing key: " + ch.key

	if err = s.store.PutSink(ctx, ch.sink, ch.sealed, fence, e); err != nil {
		return notify.Sink{}, fmt.Errorf("change the signing keys: %w", err)
	}

	next := ch.sink
	next.Version++

	return next, nil
}
