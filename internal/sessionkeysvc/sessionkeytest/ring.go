package sessionkeytest

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// Clock is a clock that a case moves.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a clock at now.
func NewClock(now time.Time) *Clock {
	return &Clock{mu: sync.Mutex{}, now: now}
}

// Now returns the time of c.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

// Advance moves c by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// RingHarness is a ring over a MemKeyStore with a clock that a case moves.
// Days sets the rotation period that each ring of the harness reads, and
// Logs holds the log records of each ring of the harness.
type RingHarness struct {
	Ring    *sessionkeysvc.Ring
	Store   *MemKeyStore
	Clock   *Clock
	Wrapper secret.Wrapper
	Days    *int
	Logs    *LogBuffer
}

// LogBuffer keeps log records in memory, safe for concurrent writes.
type LogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write implements io.Writer.
func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write a log record: %w", err)
	}

	return n, nil
}

// String returns the records so far.
func (b *LogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// harnessStart() is the time of the clock of a new harness.
func harnessStart() time.Time {
	return time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
}

// NewRingHarness returns a ring over a new MemKeyStore, with a new
// key-encryption key and a clock at a fixed time. The rotation setting is
// the default until a case sets Days.
func NewRingHarness(t *testing.T) RingHarness {
	t.Helper()

	key := make([]byte, 32)
	_, _ = rand.Read(key)

	w, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		t.Fatalf("NewBuiltinWrapper: %v", err)
	}

	h := RingHarness{
		Ring: nil, Store: NewMemKeyStore(), Clock: NewClock(harnessStart()), Wrapper: w, Days: new(int),
		Logs: &LogBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}},
	}
	*h.Days = session.DefaultKeyRotationDays
	h.Ring = h.NewReplica(t, h.Clock, 0)

	return h
}

// NewReplica returns another ring over the store and the key-encryption key
// of h, with clock and a seal count limit (0 for the default).
func (h RingHarness) NewReplica(t *testing.T, clock *Clock, limit uint64) *sessionkeysvc.Ring {
	t.Helper()

	days := h.Days

	r, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: h.Store, Wrapper: h.Wrapper, Clock: clock.Now,
		Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: *days}, nil
		},
		Logger: slog.New(slog.NewJSONHandler(h.Logs, nil)), SealCountLimit: limit,
	})
	if err != nil {
		t.Fatalf("NewRing: %v", err)
	}

	return r
}

// Advance moves the clock of h by d, and reloads the ring.
func (h RingHarness) Advance(t *testing.T, d time.Duration) {
	t.Helper()

	h.Clock.Advance(d)

	if err := h.Ring.Reload(t.Context()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
}

// Rotate moves the clock of h by one millisecond, rotates the ring of h as
// an administrator, and returns the ID of the new version. The new version
// seals KeySealDelay after the new time of the clock, or at once with
// retireAll.
func (h RingHarness) Rotate(t *testing.T, retireAll bool) string {
	t.Helper()

	h.Clock.Advance(time.Millisecond)

	st, err := h.Ring.Rotate(
		t.Context(),
		sessionkeysvc.RotateRequest{Reason: "a test rotation", RetireAll: retireAll},
		AdminEntry(h.Clock.Now()),
	)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	return st.Keys[0].ID
}

// NewestID returns the ID of the newest version of the ring of h.
func (h RingHarness) NewestID(t *testing.T) string {
	t.Helper()

	st, err := h.Ring.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	return st.Keys[0].ID
}

// AdminEntry returns the entry template of an administrator at at.
func AdminEntry(at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "user:admin", IDPSubject: "", TokenID: "",
		Action: "session:keys-rotated", Object: "session-keys", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// PlantedKey is a version that a case knows the bytes of, so that it can
// seal a hostile plaintext in the documented format.
type PlantedKey struct {
	aead cipher.AEAD
	ID   string
	key  []byte
}

// PlantKey moves the clock of h by one millisecond, stores a version with
// known bytes that is the newest and seals at once, and reloads the ring.
func (h RingHarness) PlantKey(t *testing.T) PlantedKey {
	t.Helper()

	key := make([]byte, 32)
	_, _ = rand.Read(key)

	id := ident.NewID(session.KeyIDPrefix)

	wrapped, err := h.Wrapper.Wrap(t.Context(), key, []byte("session-key\x00"+id))
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}

	h.Clock.Advance(time.Millisecond)

	now := h.Clock.Now()
	h.Store.Put(session.WrappedKey{
		CreatedAt: now, SealsFrom: now, SealsUntil: time.Time{},
		RetiredAt: time.Time{}, ID: id, WrapperID: h.Wrapper.ID(), Ciphertext: wrapped,
	})

	if reloadErr := h.Ring.Reload(t.Context()); reloadErr != nil {
		t.Fatalf("Reload: %v", reloadErr)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("NewGCM: %v", err)
	}

	return PlantedKey{aead: aead, ID: id, key: key}
}

// Seal seals plain as a value of kind in the documented format:
// "v1.<key ID>.<base64url(nonce, ciphertext)>", with the associated data
// "v1", kind, the key ID and extra, separated by zero bytes.
func (p PlantedKey) Seal(kind string, plain []byte, extra ...string) string {
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)

	aad := strings.Join(append([]string{"v1", kind, p.ID}, extra...), "\x00")

	return "v1." + p.ID + "." + base64.RawURLEncoding.EncodeToString(p.aead.Seal(nonce, nonce, plain, []byte(aad)))
}

// rawMAC returns the HMAC-SHA-256 of in under the version itself.
func (p PlantedKey) rawMAC(in []byte) []byte {
	m := hmac.New(sha256.New, p.key)
	m.Write(in)

	return m.Sum(nil)
}

// defaultSetting answers the default rotation period.
func defaultSetting(context.Context) (sessionkeysvc.RotationSetting, error) {
	return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
}

// discardLogger returns a logger that writes nothing.
func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}
