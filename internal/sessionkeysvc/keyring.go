package sessionkeysvc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// The session key ring. Each session key version is a random 256-bit key
// that the key-encryption key wraps in SQL. Each replica holds the versions
// that are not retired in memory, reads the store again each
// KeyReloadInterval, and is the only code that reads the bytes of a version:
// it seals cookies and derives purpose keys with them.

// Times and limits of the ring.
const (
	// KeyRetireAfter is the time from the SealsFrom of the successor of a
	// version to its retirement: the longest maximum length of a session and
	// one reload interval.
	KeyRetireAfter = session.MaxLengthBound + session.KeyReloadInterval
	// KeySealToRetire is the shortest time from the last seal or signing with
	// a version to its retirement.
	KeySealToRetire = session.MaxLengthBound
	// MaxRotationReason is the longest reason of a rotation, in characters.
	MaxRotationReason = 500
	// keyBytes is the length of a session key version.
	keyBytes = 32
	// keyWrapLabel starts the associated data of the wrap of a version.
	keyWrapLabel = "session-key"
	// staleLogEvery is the shortest time between two log records of a stale
	// ring.
	staleLogEvery = time.Minute
	// serverSubject is the subject of an entry that the ring writes by
	// itself.
	serverSubject = "server"
)

// Audit actions of the ring.
const (
	ActionKeyAdded    = "session:key-added"
	ActionKeyRetired  = "session:key-retired"
	ActionKeysRotated = "session:keys-rotated"
)

// KeyCause names why the ring added or retired a version.
type KeyCause string

// Causes of an add or a retirement.
const (
	KeyCauseFirstStart    KeyCause = "first-start"
	KeyCausePeriod        KeyCause = "period"
	KeyCauseSealCount     KeyCause = "seal-count"
	KeyCauseAdministrator KeyCause = "administrator"
	KeyCauseRestore       KeyCause = "restore"
	KeyCauseSuperseded    KeyCause = "superseded"
	KeyCauseRetireAll     KeyCause = "retire-all"
)

// KeyState is the state of a version in RingStatus.
type KeyState string

// States of a version.
const (
	// KeyOpening is a version that opens and does not seal yet.
	KeyOpening KeyState = "opening"
	// KeySealing is the version that seals now.
	KeySealing KeyState = "sealing"
	// KeySuperseded is a version that a later version replaced. It opens
	// until RetiresAt.
	KeySuperseded KeyState = "superseded"
)

// ErrKeyUnwrap reports a stored version that does not unwrap with the
// key-encryption key. The server does not start.
var ErrKeyUnwrap = errors.New("session key does not unwrap")

// errKeyUnknown is the internal error of a key ID that the ring does not
// hold or retired. Each caller turns it into the error of its port.
var errKeyUnknown = errors.New("unknown session key")

// RotationSetting is the effective value of the setting
// session.keyRotationDays and the layer that sets it.
type RotationSetting struct {
	// Layer is the settings layer, for example "default" or "database".
	Layer string
	// Days is the rotation period in days.
	Days int
}

// RingConfig holds the dependencies of a Ring. Each field is required.
type RingConfig struct {
	Store   session.KeyStore
	Wrapper secret.Wrapper
	Clock   func() time.Time
	// Setting reads session.keyRotationDays. A read that fails makes the
	// ring use DefaultKeyRotationDays.
	Setting func(ctx context.Context) (RotationSetting, error)
	Logger  *slog.Logger
	// SealCountLimit is the count of seals of one version on this replica
	// that adds a version. Zero is KeySealCountRotate. A value over
	// KeySealCountRotate is refused: a lower limit only adds versions
	// sooner.
	SealCountLimit uint64
}

// ringKey is one version that the ring holds in memory.
type ringKey struct {
	createdAt time.Time
	sealsFrom time.Time
	aead      cipher.AEAD
	id        string
	key       []byte
}

// Format writes the key ID only, so no verb prints the key.
func (k *ringKey) Format(f fmt.State, _ rune) {
	if _, err := fmt.Fprint(f, "session key "+k.id); err != nil {
		return
	}
}

// newer reports whether a is newer than b: a later creation, then a greater
// ID. The order is the order of creation, not of SealsFrom, so a version
// that a retire of each version adds seals at once and is the newest also
// while an earlier version waits for its SealsFrom.
func newer(a, b *ringKey) bool {
	if !a.createdAt.Equal(b.createdAt) {
		return a.createdAt.After(b.createdAt)
	}

	return a.id > b.id
}

// Ring is the session key ring of one replica. It implements Sealer,
// StateSealer and PurposeKeys, and gives no method that returns the bytes of
// a version.
type Ring struct {
	store    session.KeyStore
	wrapper  secret.Wrapper
	clock    func() time.Time
	setting  func(ctx context.Context) (RotationSetting, error)
	logger   *slog.Logger
	kick     chan struct{}
	reloadMu sync.Mutex

	mu           sync.Mutex
	keys         []*ringKey // newest first
	sealCounts   map[string]uint64
	sealLimit    uint64
	lastReload   time.Time
	lastOnDemand time.Time
	lastStaleOK  time.Time
	lastStaleLog time.Time
	// staleRead closes at the end of the read of a stale ring that runs now. It is
	// nil when none runs.
	staleRead chan struct{}
	// waiting is true while r holds no version because maintenance mode
	// refused the first one.
	waiting bool
	// waits holds the writes that maintenance mode refused in the last pass of
	// maintain.
	waits modeWaits
}

// modeWaits names the due writes of one pass of maintain that maintenance mode
// refused. Each one waits for the end of the mode.
type modeWaits struct {
	// rotation is the ID of the version whose rotation waits.
	rotation string
	// cause is the cause of that rotation.
	cause KeyCause
	// retire holds the IDs of the superseded versions whose retirement waits.
	retire []string
}

// NewRing builds the ring with BuildRing and loads it with Load.
func NewRing(ctx context.Context, c RingConfig) (*Ring, error) {
	r, err := BuildRing(c)
	if err != nil {
		return nil, err
	}

	if err := r.Load(ctx); err != nil {
		return nil, err
	}

	return r, nil
}

// BuildRing returns a ring that holds no version yet: it refuses each seal,
// open and purpose key with ErrRingStale until Load succeeds. It reads no
// store. It returns ErrInvalid for a nil field, also a nil Wrapper: with no
// key-encryption key the server does not start.
func BuildRing(c RingConfig) (*Ring, error) {
	if c.Store == nil || c.Wrapper == nil || c.Clock == nil || c.Setting == nil || c.Logger == nil {
		return nil, fmt.Errorf("%w: the session key ring needs a store, a key-encryption key, a clock, "+
			"a setting and a logger", session.ErrInvalid)
	}

	limit := c.SealCountLimit
	if limit == 0 {
		limit = session.KeySealCountRotate
	}

	if limit > session.KeySealCountRotate {
		return nil, fmt.Errorf("%w: the seal count limit is at most %d", session.ErrInvalid, session.KeySealCountRotate)
	}

	r := &Ring{
		store: c.Store, wrapper: c.Wrapper, clock: c.Clock, setting: c.Setting, logger: c.Logger,
		kick: make(chan struct{}, 1), reloadMu: sync.Mutex{}, staleRead: nil,
		mu: sync.Mutex{}, keys: nil,
		sealCounts: map[string]uint64{}, sealLimit: limit, lastReload: time.Time{},
		lastOnDemand: time.Time{}, lastStaleOK: time.Time{}, lastStaleLog: time.Time{},
		waiting: false, waits: modeWaits{rotation: "", cause: "", retire: nil},
	}

	return r, nil
}

// Load reads the ring for the first time: it makes the first version when
// none exists, with the cause first-start. In maintenance mode nothing makes
// a version: Load then succeeds with a ring that holds none, and Reload makes
// the first version after the mode. It returns an error that names the key ID
// and the wrapper ID when a version does not unwrap, and the server does not
// start then.
func (r *Ring) Load(ctx context.Context) error {
	return r.reloadWith(ctx, KeyCauseFirstStart)
}

// Format writes a fixed text, so no verb prints a version.
func (r *Ring) Format(f fmt.State, _ rune) {
	if _, err := fmt.Fprint(f, "session key ring"); err != nil {
		return
	}
}

// Sealer returns the cookie sealer of r.
func (r *Ring) Sealer() RingSealer { return RingSealer{r: r} }

// StateSealer returns the state sealer of r.
func (r *Ring) StateSealer() RingStateSealer { return RingStateSealer{r: r} }

// PurposeKeys returns the purpose keys of r.
func (r *Ring) PurposeKeys() RingPurposeKeys { return RingPurposeKeys{r: r} }

// Run reads the ring again each KeyReloadInterval, and at once when a seal
// count passes its limit, until ctx ends. A reload that fails is logged and
// tried again at the next interval. It returns nil when ctx ends.
func (r *Ring) Run(ctx context.Context) error {
	tick := time.NewTicker(session.KeyReloadInterval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-r.kick:
		}

		if err := r.Reload(ctx); err != nil && ctx.Err() == nil {
			r.logger.ErrorContext(ctx, "reload the session key ring", slog.String("error", err.Error()))
		}
	}
}

// Reload reads the ring from the store now: it drops each version that the
// store does not list, adds a version that seals at once when the store
// lists none (a restore), retires each superseded version after
// KeyRetireAfter, and adds a version at the end of the period or at the seal
// count. Run calls it each KeyReloadInterval. Maintenance mode refuses each
// add: a ring whose store lists no version then holds none, and refuses each
// seal, open and purpose key, and a ring with a due rotation keeps its
// version. The first Reload after the mode makes up for both.
func (r *Ring) Reload(ctx context.Context) error {
	return r.reloadWith(ctx, KeyCauseRestore)
}

// wrapAAD returns the associated data of the wrap of the version id, so a
// wrapped version moved to another ID does not unwrap.
func wrapAAD(id string) []byte {
	return []byte(keyWrapLabel + "\x00" + id)
}

// safeWrapperID returns id when it holds no hidden character and no more
// than 128 bytes, and a fixed text otherwise, so a stored row cannot write
// a line break into a log.
func safeWrapperID(id string) string {
	if id == "" || len(id) > 128 || !utf8.ValidString(id) || ident.HasHidden(id) || strings.ContainsAny(id, "\r\n") {
		return "(an ID that cannot be shown)"
	}

	return id
}

// createdAfter returns now at a whole millisecond, or one millisecond after
// latest when now is not later, so a new version is the newest of the
// versions that the caller listed.
func createdAfter(now, latest time.Time) time.Time {
	now = now.UTC().Truncate(time.Millisecond)
	if !now.After(latest) {
		return latest.Add(time.Millisecond)
	}

	return now
}

// latestCreated returns the latest CreatedAt of stored.
func latestCreated(stored []session.WrappedKey) time.Time {
	var out time.Time
	for i := range stored {
		if stored[i].CreatedAt.After(out) {
			out = stored[i].CreatedAt
		}
	}

	return out
}

// sealsUntil returns the end of the seal of the version at index i of keys,
// newest first: the earliest SealsFrom of a newer version. It returns false
// for the newest version.
func sealsUntil(keys []*ringKey, i int) (time.Time, bool) {
	if i == 0 {
		return time.Time{}, false
	}

	until := keys[0].sealsFrom
	for _, k := range keys[1:i] {
		if k.sealsFrom.Before(until) {
			until = k.sealsFrom
		}
	}

	return until, true
}

// retireAt returns when the version at index i of keys retires: the end of
// its seal and KeyRetireAfter. It returns false for the newest version,
// which never retires.
func retireAt(keys []*ringKey, i int) (time.Time, bool) {
	until, ok := sealsUntil(keys, i)
	if !ok {
		return time.Time{}, false
	}

	return until.Add(KeyRetireAfter), true
}

// retireChanges returns the changes of a retire entry.
func retireChanges(ids []string, cause KeyCause) []audit.Change {
	return []audit.Change{
		{Key: "key-ids", Old: nil, New: strings.Join(ids, "\n"), Layer: "", TakesEffect: ""},
		{Key: "cause", Old: nil, New: string(cause), Layer: "", TakesEffect: ""},
	}
}

// RingStatus is the state of the ring on this replica. It holds no key
// material.
type RingStatus struct {
	Rotation Rotation
	// Keys holds each version that is not retired, newest first.
	Keys     []KeyStatus
	Purposes []Purpose
}

// KeyStatus is one version in RingStatus.
type KeyStatus struct {
	CreatedAt time.Time
	SealsFrom time.Time
	// SealsUntil is zero while the version is the newest.
	SealsUntil time.Time
	// RetiresAt is zero while the version is the newest.
	RetiresAt time.Time
	ID        string
	State     KeyState
}

// Rotation holds the effective rotation values of the ring.
type Rotation struct {
	NextRotationAt    time.Time
	LastReloadAt      time.Time
	PeriodLayer       string
	PeriodDays        int
	SealCountLimit    uint64
	SealCountInstance uint64
	SealDelay         time.Duration
	ReloadInterval    time.Duration
	OnDemandReloadMin time.Duration
	RetireAfter       time.Duration
	SealToRetire      time.Duration
	StaleAfter        time.Duration
}

// Status reads the ring again and returns its state on this replica.
func (r *Ring) Status(ctx context.Context) (RingStatus, error) {
	if err := r.Reload(ctx); err != nil {
		var none RingStatus

		return none, err
	}

	rot := r.rotationSetting(ctx)
	now := r.clock()

	r.mu.Lock()
	defer r.mu.Unlock()

	sealing := ""

	for _, k := range r.keys {
		if !k.sealsFrom.After(now) {
			sealing = k.id

			break
		}
	}

	out := RingStatus{
		Keys: make([]KeyStatus, 0, len(r.keys)), Purposes: Purposes(),
		Rotation: Rotation{
			NextRotationAt: time.Time{}, LastReloadAt: r.lastReload, PeriodLayer: rot.Layer, PeriodDays: rot.Days,
			SealCountLimit: r.sealLimit, SealCountInstance: r.sealCounts[sealing], SealDelay: session.KeySealDelay,
			ReloadInterval: session.KeyReloadInterval, OnDemandReloadMin: session.KeyOnDemandReloadEvery,
			RetireAfter: KeyRetireAfter, SealToRetire: KeySealToRetire, StaleAfter: session.RingStaleAfter,
		},
	}

	if len(r.keys) > 0 {
		out.Rotation.NextRotationAt = r.keys[0].sealsFrom.Add(time.Duration(rot.Days) * 24 * time.Hour)
	}

	for i, k := range r.keys {
		s := KeyStatus{
			CreatedAt: k.createdAt, SealsFrom: k.sealsFrom, SealsUntil: time.Time{}, RetiresAt: time.Time{},
			ID: k.id, State: KeySuperseded,
		}

		switch {
		case k.id == sealing:
			s.State = KeySealing
		case k.sealsFrom.After(now):
			s.State = KeyOpening
		default:
			s.State = KeySuperseded
		}

		if until, ok := sealsUntil(r.keys, i); ok {
			s.SealsUntil = until
			s.RetiresAt = until.Add(KeyRetireAfter)
		}

		out.Keys = append(out.Keys, s)
	}

	return out, nil
}

// ValidRotationReason returns ErrInvalid for an empty reason, one over
// MaxRotationReason characters, or one that audit.ValidateReason refuses.
func ValidRotationReason(reason string) error {
	if strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > MaxRotationReason {
		return fmt.Errorf(
			"%w: the rotation needs a reason of 1 to %d characters",
			session.ErrInvalid,
			MaxRotationReason,
		)
	}

	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: %w", session.ErrInvalid, err)
	}

	return nil
}

// RotateRequest is a rotation by an administrator.
type RotateRequest struct {
	// Reason is the reason of the rotation, 1 to MaxRotationReason
	// characters.
	Reason string
	// RetireAll retires each earlier version at once.
	RetireAll bool
}

// Rotate adds a version and writes session:keys-rotated with the reason and
// the actor of e, the template of the entry. A rotation without retireAll
// adds a version that seals after KeySealDelay. With retireAll the version
// seals at once, and each earlier version retires with the entry
// session:key-retired, so each cookie and each purpose value of an earlier
// version stops at once on this replica and within one reload interval on
// each other replica. It returns ErrInvalid for a reason that
// ValidRotationReason refuses. It returns ErrKeyUnwrap, and stores nothing,
// when the store holds a version that the key-encryption key does not open: a
// new version would then leave no key-encryption key that opens all of them.
func (r *Ring) Rotate(ctx context.Context, req RotateRequest, e audit.Entry) (RingStatus, error) {
	retireAll := req.RetireAll
	var none RingStatus

	if err := ValidRotationReason(req.Reason); err != nil {
		return none, err
	}

	r.reloadMu.Lock()

	now := r.clock()

	stored, err := r.listOwn(ctx)
	if err != nil {
		r.reloadMu.Unlock()

		return none, err
	}

	earlier := make([]string, 0, len(stored))
	for i := range stored {
		earlier = append(earlier, stored[i].ID)
	}

	created := createdAfter(now, latestCreated(stored))

	// With no earlier version, no other version can seal in the delay.
	delay := session.KeySealDelay
	if retireAll || len(stored) == 0 {
		delay = 0
	}

	e = rotationEntry(e, now, req, earlier)

	id, err := r.addKey(ctx, created, delay, KeyCauseAdministrator, e)
	if err != nil {
		r.reloadMu.Unlock()

		return none, err
	}

	if retireAll && len(earlier) > 0 {
		re := e
		re.Action = ActionKeyRetired
		re.Object = "session-keys"
		re.Changes = retireChanges(earlier, KeyCauseRetireAll)

		if err := r.store.RetireKeys(ctx, earlier, now, re); err != nil {
			r.reloadMu.Unlock()

			return none, fmt.Errorf("retire the session keys before %s: run the rotation again: %w", id, err)
		}
	}

	r.reloadMu.Unlock()

	return r.Status(ctx)
}

// listOwn lists the store and returns an error when a version does not unwrap.
func (r *Ring) listOwn(ctx context.Context) ([]session.WrappedKey, error) {
	stored, err := r.store.ListKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the session keys: %w", err)
	}

	if _, err := r.unwrapAll(ctx, stored); err != nil {
		return nil, err
	}

	return stored, nil
}

// reloadWith is Reload with the cause of an add to an empty store.
func (r *Ring) reloadWith(ctx context.Context, emptyCause KeyCause) error {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()

	if err := r.readStore(ctx, emptyCause); err != nil {
		return err
	}

	changed, err := r.maintain(ctx)
	if err != nil {
		return err
	}

	if changed {
		return r.readStore(ctx, emptyCause)
	}

	return nil
}

// errRingEmptied reports a store that lost its versions during a load.
var errRingEmptied = errors.New("the store lost its session keys during the load")

// holdNone drops each version of r, because the store lists none and
// maintenance mode refuses the first one. The read of the store succeeded, so
// it counts as a reload: r is not stale, it is empty, and it refuses each
// seal, open and purpose key. It logs once, until a version exists again.
func (r *Ring) holdNone(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.keys = nil
	r.lastReload = r.clock()
	clear(r.sealCounts)

	if r.waiting {
		return
	}

	r.waiting = true
	r.logger.WarnContext(ctx, "the installation is in maintenance mode and has no session key: "+
		"the server seals no cookie and signs no URL, and it makes a session key after maintenance mode ends")
}

// listStored lists the store. When the store lists no version, it adds one
// that seals at once and lists the store again. In maintenance mode that add
// fails with maintenance.ErrInMaintenance.
func (r *Ring) listStored(ctx context.Context, emptyCause KeyCause) ([]session.WrappedKey, error) {
	stored, err := r.store.ListKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the session keys: %w", err)
	}

	if len(stored) > 0 {
		return stored, nil
	}

	if addErr := r.addFirstKey(ctx, emptyCause); addErr != nil {
		return nil, addErr
	}

	if stored, err = r.store.ListKeys(ctx); err != nil {
		return nil, fmt.Errorf("list the session keys: %w", err)
	}

	if len(stored) == 0 {
		return nil, errRingEmptied
	}

	return stored, nil
}

// readStore lists the store with listStored, unwraps each version that r does
// not hold yet, and swaps the versions of r. In maintenance mode an empty store
// stays empty and r holds none. A version that does not unwrap fails the load,
// so the ring keeps its earlier versions and goes stale.
func (r *Ring) readStore(ctx context.Context, emptyCause KeyCause) error {
	stored, err := r.listStored(ctx, emptyCause)
	if errors.Is(err, maintenance.ErrInMaintenance) {
		r.holdNone(ctx)

		return nil
	}

	if err != nil {
		return err
	}

	keys, err := r.unwrapAll(ctx, stored)
	if err != nil {
		return err
	}

	slices.SortFunc(keys, func(a, b *ringKey) int {
		if newer(a, b) {
			return -1
		}

		return 1
	})

	r.mu.Lock()
	defer r.mu.Unlock()

	r.keys = keys
	r.lastReload = r.clock()

	if r.waiting && len(keys) > 0 {
		r.waiting = false
		r.logger.InfoContext(ctx, "the session key ring has a session key again: "+
			"the server seals cookies and signs URLs", slog.String("key_id", keys[0].id))
	}

	for id := range r.sealCounts {
		if !slices.ContainsFunc(keys, func(k *ringKey) bool { return k.id == id }) {
			delete(r.sealCounts, id)
		}
	}

	return nil
}

// unwrapAll returns the versions of stored: the one that r holds, or the
// one that unwraps. A version that does not unwrap fails the call.
func (r *Ring) unwrapAll(ctx context.Context, stored []session.WrappedKey) ([]*ringKey, error) {
	held := r.heldByID()
	keys := make([]*ringKey, 0, len(stored))

	for i := range stored {
		if k, ok := held[stored[i].ID]; ok {
			keys = append(keys, k)

			continue
		}

		k, err := r.unwrap(ctx, &stored[i])
		if err != nil {
			return nil, err
		}

		keys = append(keys, k)
	}

	return keys, nil
}

// heldByID returns the versions of r by ID.
func (r *Ring) heldByID() map[string]*ringKey {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make(map[string]*ringKey, len(r.keys))
	for _, k := range r.keys {
		out[k.id] = k
	}

	return out
}

// unwrap unwraps the stored version w. The error names the key ID and the
// wrapper ID, never a part of the key.
func (r *Ring) unwrap(ctx context.Context, w *session.WrappedKey) (*ringKey, error) {
	// Defense in depth: the store checks the key ID at each add. This check
	// stays so that a row that another version wrote cannot reach the
	// associated data or a log.
	if session.ValidKeyID(w.ID) != nil {
		return nil, fmt.Errorf("%w: a stored session key has an ID outside its form", ErrKeyUnwrap)
	}

	key, err := secret.UnwrapStored(ctx, r.wrapper, w.WrapperID, w.Ciphertext, wrapAAD(w.ID))
	if err != nil || len(key) != keyBytes {
		return nil, fmt.Errorf("session key %s does not unwrap with key-encryption key %s: "+
			"start the server with the key-encryption key that wrapped it: %w",
			w.ID, safeWrapperID(w.WrapperID), ErrKeyUnwrap)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: session key %s", ErrKeyUnwrap, w.ID)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: session key %s", ErrKeyUnwrap, w.ID)
	}

	return &ringKey{createdAt: w.CreatedAt, sealsFrom: w.SealsFrom, aead: aead, id: w.ID, key: key}, nil
}

// addKey makes a random version created at now that seals delay after now,
// wraps it, and stores it with e. It returns the key ID.
func (r *Ring) addKey(
	ctx context.Context, now time.Time, delay time.Duration, cause KeyCause, e audit.Entry,
) (string, error) {
	w, e, err := r.newKey(ctx, now, delay, cause, e)
	if err != nil {
		return "", err
	}

	if err := r.store.AddKey(ctx, w, e); err != nil {
		return "", fmt.Errorf("store the session key %s: %w", w.ID, err)
	}

	return w.ID, nil
}

// addFirstKey adds a version that seals at once, only while the store holds
// none. When another instance added its version first, it changes nothing and
// returns no error: the caller lists the store again.
func (r *Ring) addFirstKey(ctx context.Context, cause KeyCause) error {
	now := createdAfter(r.clock(), time.Time{})

	w, e, err := r.newKey(ctx, now, 0, cause, r.serverEntry(now))
	if err != nil {
		return err
	}

	stored, err := r.store.AddFirstKey(ctx, w, e)
	if err != nil {
		return fmt.Errorf("store the session key %s: %w", w.ID, err)
	}

	if !stored {
		r.logger.InfoContext(
			ctx, "another instance stored the first session key: this instance uses that key",
			slog.String("cause", string(cause)),
		)
	}

	return nil
}

// newKey returns a new wrapped version and its audit entry. It stores
// nothing.
func (r *Ring) newKey(
	ctx context.Context, now time.Time, delay time.Duration, cause KeyCause, e audit.Entry,
) (session.WrappedKey, audit.Entry, error) {
	id := ident.NewID(session.KeyIDPrefix)
	sealsFrom := now.Add(delay)

	key := make([]byte, keyBytes)
	_, _ = rand.Read(key)

	wrapped, err := r.wrapper.Wrap(ctx, key, wrapAAD(id))
	if err != nil {
		return session.WrappedKey{}, audit.Entry{}, fmt.Errorf("wrap the session key %s: %w", id, err)
	}

	if e.Action == "" {
		e.Action = ActionKeyAdded
	}

	e.Object = "session-key:" + id
	e.Changes = append(
		e.Changes,
		audit.Change{Key: "key-id", Old: nil, New: id, Layer: "", TakesEffect: ""},
		audit.Change{
			Key:         "seals-from",
			Old:         nil,
			New:         sealsFrom.UTC().Format(time.RFC3339),
			Layer:       "",
			TakesEffect: "",
		},
		audit.Change{Key: "cause", Old: nil, New: string(cause), Layer: "", TakesEffect: ""},
	)

	w := session.WrappedKey{
		CreatedAt: now, SealsFrom: sealsFrom, SealsUntil: time.Time{}, RetiredAt: time.Time{}, ID: id,
		WrapperID: r.wrapper.ID(), Ciphertext: wrapped,
	}

	return w, e, nil
}

// serverEntry returns the template of an entry that the ring writes by
// itself.
func (r *Ring) serverEntry(at time.Time) audit.Entry {
	return audit.Entry{
		At: at.UTC().Truncate(time.Millisecond), Namespace: audit.ServerScope, Subject: serverSubject,
		IDPSubject: "", TokenID: "", Action: "", Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelStartup, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// maintain retires each superseded version past its time, and adds a
// version at the end of the period or at the seal count. It reports whether
// it wrote. A write that maintenance mode refuses waits for a later pass.
func (r *Ring) maintain(ctx context.Context) (bool, error) {
	var waits modeWaits

	wrote, err := r.maintainPass(ctx, &waits)
	r.noteWaits(ctx, waits)

	return wrote, err
}

// noteWaits keeps the waits of this pass, and logs each kind of wait that the
// pass before did not have. So a stay in maintenance mode gives one line for
// each kind, and a pass after the mode forgets both, also when another replica
// made the writes.
func (r *Ring) noteWaits(ctx context.Context, waits modeWaits) {
	r.mu.Lock()
	defer r.mu.Unlock()

	before := r.waits
	r.waits = waits

	if waits.rotation != "" && before.rotation == "" {
		r.logger.WarnContext(ctx, "the installation is in maintenance mode, so the due rotation of the session key "+
			"waits: the server keeps the session key and rotates it after maintenance mode ends",
			slog.String("key_id", waits.rotation), slog.String("cause", string(waits.cause)))
	}

	if len(waits.retire) > 0 && len(before.retire) == 0 {
		r.logger.WarnContext(ctx, "the installation is in maintenance mode, so the retirement of superseded session "+
			"keys waits: the server does not use these keys and retires them after maintenance mode ends",
			slog.String("key_ids", strings.Join(waits.retire, ",")))
	}
}

// maintainPass is one pass of maintain. It sets in waits each write that
// maintenance mode refused.
func (r *Ring) maintainPass(ctx context.Context, waits *modeWaits) (bool, error) {
	now := r.clock()

	r.mu.Lock()
	keys := slices.Clone(r.keys)
	var count uint64
	if len(keys) > 0 {
		count = r.sealCounts[keys[0].id]
	}
	limit := r.sealLimit
	r.mu.Unlock()

	if len(keys) == 0 {
		return false, nil
	}

	wrote := r.retireDue(ctx, keys, now, waits)

	newest := keys[0]
	if newest.sealsFrom.After(now) {
		// A version waits to seal: no other add.
		return wrote, nil
	}

	period := r.period(ctx)

	var cause KeyCause

	switch {
	case count > limit:
		cause = KeyCauseSealCount
	case !now.Before(newest.sealsFrom.Add(period)):
		cause = KeyCausePeriod
	default:
		return wrote, nil
	}

	created := createdAfter(now, newest.createdAt)

	_, err := r.addKey(ctx, created, session.KeySealDelay, cause, r.serverEntry(now))
	if errors.Is(err, maintenance.ErrInMaintenance) {
		waits.rotation, waits.cause = newest.id, cause

		return wrote, nil
	}

	if err != nil {
		return wrote, err
	}

	return true, nil
}

// retireDue retires each version of keys past its retire time at now, and
// reports whether it wrote. The ring refuses each due version in memory
// whatever the result of the write, and tries the write again at the next
// reload. It sets in waits the versions that maintenance mode keeps.
func (r *Ring) retireDue(ctx context.Context, keys []*ringKey, now time.Time, waits *modeWaits) bool {
	var due []string

	for i, k := range keys {
		if at, ok := retireAt(keys, i); ok && !now.Before(at) {
			due = append(due, k.id)
		}
	}

	if len(due) == 0 {
		return false
	}

	e := r.serverEntry(now)
	e.Action = ActionKeyRetired
	e.Object = "session-keys"
	e.Changes = retireChanges(due, KeyCauseSuperseded)

	err := r.store.RetireKeys(ctx, due, now, e)
	if errors.Is(err, maintenance.ErrInMaintenance) {
		waits.retire = due

		return false
	}

	if err != nil {
		r.logger.ErrorContext(ctx, "retire the superseded session keys",
			slog.String("key_ids", strings.Join(due, ",")), slog.String("error", err.Error()))

		return false
	}

	return true
}

// rotationSetting returns the effective rotation setting. A read that fails,
// or a value outside its bounds, gives the default.
func (r *Ring) rotationSetting(ctx context.Context) RotationSetting {
	s, err := r.setting(ctx)
	if err != nil {
		r.logger.ErrorContext(ctx, "cannot read the key rotation setting",
			slog.String("setting", session.SettingKeyRotationDays), slog.String("error", err.Error()))

		return RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}
	}

	// Defense in depth: the setting declaration refuses a value outside the
	// bounds at the write. This check stays so that a row that another
	// version wrote cannot make the period longer than the seal budget.
	if s.Days < session.MinKeyRotationDays || s.Days > session.MaxKeyRotationDays {
		return RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}
	}

	return s
}

// period returns the rotation period.
func (r *Ring) period(ctx context.Context) time.Duration {
	return time.Duration(r.rotationSetting(ctx).Days) * 24 * time.Hour
}

// fresh returns ErrRingStale when the last reload of r is older than
// RingStaleAfter at now. The caller holds r.mu.
func (r *Ring) freshLocked(ctx context.Context, now time.Time) error {
	if now.Sub(r.lastReload) <= session.RingStaleAfter {
		return nil
	}

	if now.Sub(r.lastStaleLog) >= staleLogEvery {
		r.lastStaleLog = now
		r.logger.ErrorContext(ctx, "the session key ring did not reload within its bound: "+
			"each seal, open and purpose key is refused until a reload succeeds",
			slog.Time("last_reload", r.lastReload))
	}

	return session.ErrRingStale
}

// staleReadLimit bounds the read of a stale ring and the wait for it. It is
// shorter than KeyOnDemandReloadEvery, so a slow store never has two of these
// reads, and no request waits for a second one.
const staleReadLimit = session.KeyOnDemandReloadEvery / 2

// reloadIfStale reads the ring again when its last reload is older than
// RingStaleAfter or when waiting for the first version, at most once each KeyOnDemandReloadEvery on the clock of
// the ring. Run reloads on the system clock; this read covers a ring whose
// clock moved further than Run saw. A caller that finds the ring stale while
// another caller reads it waits for the end of that read, and starts no read
// of its own. Without the wait, the ring refuses a request that the read would
// let pass. A reload that fails changes nothing: the stale check after it still
// refuses.
func (r *Ring) reloadIfStale(ctx context.Context) {
	// A caller that is gone must not use the one read of the interval.
	if ctx.Err() != nil {
		return
	}

	read, mine := r.joinStaleRead()

	switch {
	case read == nil:
		return
	case mine:
		r.readStale(ctx, read)
	default:
		t := time.NewTimer(staleReadLimit)
		defer t.Stop()

		select {
		case <-read:
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// joinStaleRead returns the read of the stale ring that the caller waits for,
// and true when the caller must do that read. It returns nil when the ring is
// not stale, or when the last read is too recent.
func (r *Ring) joinStaleRead() (chan struct{}, bool) {
	now := r.clock()

	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.waiting && now.Sub(r.lastReload) <= session.RingStaleAfter {
		return nil, false
	}

	if r.staleRead != nil {
		return r.staleRead, false
	}

	if !now.Before(r.lastStaleOK) && now.Sub(r.lastStaleOK) < session.KeyOnDemandReloadEvery {
		return nil, false
	}

	r.lastStaleOK = now
	r.staleRead = make(chan struct{})

	return r.staleRead, true
}

// readStale reads the ring for each caller that waits for read. The end of the
// request of ctx does not end the read, because the others need it.
func (r *Ring) readStale(ctx context.Context, read chan struct{}) {
	defer func() {
		r.mu.Lock()
		r.staleRead = nil
		r.mu.Unlock()
		close(read)
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), staleReadLimit)
	defer cancel()

	if err := r.Reload(ctx); err != nil {
		r.logger.ErrorContext(ctx, "reload a stale session key ring", slog.String("error", err.Error()))
	}
}

// sealingKey returns the version that seals now: the newest version whose
// SealsFrom is not after now.
func (r *Ring) sealingKey(ctx context.Context) (*ringKey, error) {
	r.reloadIfStale(ctx)

	now := r.clock()

	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.freshLocked(ctx, now); err != nil {
		return nil, err
	}

	for i, k := range r.keys {
		if k.sealsFrom.After(now) {
			continue
		}

		// Defense in depth: a newer version that seals makes this one
		// superseded, so the loop stops before a retired one. This check
		// stays so that a version past its retire time never seals.
		if at, ok := retireAt(r.keys, i); ok && !now.Before(at) {
			return nil, session.ErrNoSealingKey
		}

		return k, nil
	}

	if r.waiting {
		return nil, fmt.Errorf("%w: the installation has no session key, and the server makes one after "+
			"maintenance mode ends", session.ErrNoSealingKey)
	}

	return nil, session.ErrNoSealingKey
}

// lookupLocked returns the version id when r holds it and it is not past its
// retire time at now. The caller holds r.mu.
func (r *Ring) lookupLocked(id string, now time.Time) (*ringKey, bool) {
	for i, k := range r.keys {
		if k.id != id {
			continue
		}

		if at, ok := retireAt(r.keys, i); ok && !now.Before(at) {
			return nil, false
		}

		return k, true
	}

	return nil, false
}

// openingKey returns the version id to open a value or verify a MAC. An
// unknown ID reads the store again at most once each KeyOnDemandReloadEvery.
// It returns errKeyUnknown or ErrRingStale.
func (r *Ring) openingKey(ctx context.Context, id string) (*ringKey, error) {
	// Defense in depth: each caller checks the form of the key ID first.
	// This check stays so that no ID of another form starts a reload.
	if session.ValidKeyID(id) != nil {
		return nil, errKeyUnknown
	}

	r.reloadIfStale(ctx)

	now := r.clock()

	r.mu.Lock()

	if err := r.freshLocked(ctx, now); err != nil {
		r.mu.Unlock()

		return nil, err
	}

	if k, ok := r.lookupLocked(id, now); ok {
		r.mu.Unlock()

		return k, nil
	}

	held := slices.ContainsFunc(r.keys, func(k *ringKey) bool { return k.id == id })
	onDemand := !held && now.Sub(r.lastOnDemand) >= session.KeyOnDemandReloadEvery

	if onDemand {
		r.lastOnDemand = now
	}

	r.mu.Unlock()

	if !onDemand {
		return nil, errKeyUnknown
	}

	if err := r.Reload(ctx); err != nil {
		r.logger.ErrorContext(ctx, "reload the session key ring for an unknown key ID",
			slog.String("error", err.Error()))

		return nil, errKeyUnknown
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if k, ok := r.lookupLocked(id, r.clock()); ok {
		return k, nil
	}

	return nil, errKeyUnknown
}

// countSeal adds one seal of the version id, and asks Run for a reload when
// the count passes the limit.
func (r *Ring) countSeal(id string) {
	r.mu.Lock()
	r.sealCounts[id]++
	over := r.sealCounts[id] > r.sealLimit
	r.mu.Unlock()

	if over {
		select {
		case r.kick <- struct{}{}:
		default:
		}
	}
}

// rotationEntry returns the entry session:keys-rotated of req at now from the
// template e. earlier holds the versions that a retire of each version
// retires.
func rotationEntry(e audit.Entry, now time.Time, req RotateRequest, earlier []string) audit.Entry {
	e.At = now.UTC().Truncate(time.Millisecond)
	e.Namespace = audit.ServerScope
	e.Action = ActionKeysRotated
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Reason = req.Reason
	e.Changes = []audit.Change{
		{Key: "retire-all", Old: nil, New: strconv.FormatBool(req.RetireAll), Layer: "", TakesEffect: ""},
	}

	if req.RetireAll {
		e.Changes = append(
			e.Changes,
			audit.Change{
				Key:         "retired-key-ids",
				Old:         nil,
				New:         strings.Join(earlier, "\n"),
				Layer:       "",
				TakesEffect: "",
			},
		)
	}

	return e
}

// RingPurposeKeys is the PurposeKeys of a Ring. Only Ring.PurposeKeys
// makes one.
type RingPurposeKeys struct {
	r *Ring
}

// SigningKey implements PurposeKeys.
func (p RingPurposeKeys) SigningKey(ctx context.Context, purpose Purpose) (PurposeKey, error) {
	none := PurposeKey{purpose: Purpose{label: ""}, keyID: "", key: nil}

	if err := validPurpose(purpose); err != nil {
		return none, err
	}

	k, err := p.r.sealingKey(ctx)
	if err != nil {
		return none, err
	}

	return derivePurposeKey(purpose, k.id, k.key)
}

// VerifyingKey implements PurposeKeys.
func (p RingPurposeKeys) VerifyingKey(ctx context.Context, purpose Purpose, keyID string) (PurposeKey, error) {
	none := PurposeKey{purpose: Purpose{label: ""}, keyID: "", key: nil}

	if err := validPurpose(purpose); err != nil {
		return none, err
	}

	if err := session.ValidKeyID(keyID); err != nil {
		return none, err
	}

	k, err := p.r.openingKey(ctx, keyID)
	if err != nil {
		if errors.Is(err, errKeyUnknown) {
			return none, session.ErrPurposeKeyUnknown
		}

		return none, err
	}

	return derivePurposeKey(purpose, k.id, k.key)
}

// SealToRetire implements PurposeKeys.
func (RingPurposeKeys) SealToRetire() time.Duration {
	return KeySealToRetire
}
