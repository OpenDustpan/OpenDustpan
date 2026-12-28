package storetest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/localuser/argon2id"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// AgreementStore is the store that RunAgreement checks: the port and the read
// of the audit log, which shows the entry of each change.
type AgreementStore interface {
	installation.AgreementStore
	List(ctx context.Context, scope namespace.Name, page audit.Page) (audit.Listing, error)
}

// AgreementFactory returns a fresh, empty store for one subtest of
// RunAgreement.
type AgreementFactory func(t *testing.T) AgreementStore

// RunAgreement executes the conformance suite of installation.AgreementStore
// against stores produced by newStore.
//
// records returns the replay records of a store of newStore.
func RunAgreement(
	t *testing.T, newStore AgreementFactory, records func(t *testing.T, s AgreementStore) idempotency.Store,
) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s AgreementStore)
		name string
	}{
		{name: "the first signing key is recorded with an entry", test: testAgreementFirstKey},
		{name: "a planned change of the signing key", test: testAgreementKeyChange},
		{name: "an unknown signing key is refused and changes nothing", test: testAgreementKeyRefused},
		{name: "two first starts with other keys record one", test: testAgreementKeyRace},
		{name: "delete a signing key", test: testAgreementKeyDelete},
		{name: "a refused start changes no part of the record", test: testAgreementAllOrNothing},
		{name: "a comparison of the first start writes nothing", test: testAgreementCompare},
		{name: "a comparison with recorded rows writes nothing", test: testAgreementCompareRecorded},
		{name: "a comparison refuses what a start refuses", test: testAgreementCompareRefuses},
		{name: "a verifier of the hasher agrees with itself", test: testAgreementHasher},
		{name: "the salt is stored with the first tokens and stays", test: testAgreementHashing},
		{name: "tokens are recorded by position with an entry", test: testAgreementTokens},
		{name: "a moved token is refused and changes nothing", test: testAgreementTokenMoved},
		{name: "two first starts with another order record one", test: testAgreementTokenRace},
		{name: "a full position drops its oldest token", test: testAgreementTokenDrop},
		{name: "delete a token", test: testAgreementTokenDelete},
		{name: "hostile values are refused", test: testAgreementHostile},
		{name: "an invalid entry changes nothing", test: testAgreementInvalidEntry},
		{name: "calls on a closed store are ErrUnavailable", test: testAgreementUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}

	t.Run("a delete stores the answer of its request", func(t *testing.T) {
		t.Parallel()

		s := newStore(t)
		testAgreementKeyedDelete(t, s, records(t, s))
	})
}

// agreementObject is the object of each entry of the suite.
const agreementObject = "agreement"

func agreementAt(offset int) time.Time {
	return time.UnixMilli(1_700_000_000_000).Add(time.Duration(offset) * time.Second).UTC()
}

func agreementEntry(offset int) audit.Entry {
	return ServerChange(agreementAt(offset), agreementObject)
}

// agreementKey returns the public key of a fixed test seed.
func agreementKey(seed byte) string {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))

	return base64.StdEncoding.EncodeToString(key[ed25519.SeedSize:])
}

func agreementKeyUse(seed byte, accepts ...byte) installation.SigningKeyUse {
	use := installation.SigningKeyUse{PublicKey: agreementKey(seed), Instance: "i-1", Accepts: nil}
	for _, other := range accepts {
		use.Accepts = append(use.Accepts, agreementKey(other))
	}

	return use
}

// agreementTokenUse returns a list of tokens with the salt of
// agreementHashing(1). Each name gives another verifier.
func agreementTokenUse(names ...string) installation.TokenUse {
	use := installation.TokenUse{Instance: "i-1", Verifiers: nil, Hashing: agreementHashing(1)}
	for _, name := range names {
		use.Verifiers = append(use.Verifiers, agreementVerifier(use.Hashing, name))
	}

	return use
}

// agreementVerifier returns a verifier in the form of the hasher: the salt and
// the cost of hashing, then the base64 text of a hash of 32 bytes. It takes no
// memory-hard hash, because the store does not read how the hash was made.
func agreementVerifier(hashing installation.TokenHashing, name string) string {
	hash := sha256.Sum256([]byte(name))

	return hashing.VerifierPrefix() + base64.RawStdEncoding.EncodeToString(hash[:])
}

// recordSigningKey runs a start that has only a signing key.
func recordSigningKey(
	ctx context.Context, s installation.AgreementStore, use installation.SigningKeyUse, e audit.Entry,
) (bool, error) {
	start := installation.StartUse{At: e.At, SigningKey: &use, Tokens: nil}

	plan, err := s.RecordStart(ctx, start, &installation.StartEntries{SigningKey: e, Tokens: e})

	return plan.SigningKey != nil, err
}

// recordBootstrapTokens runs a start that has only a list of tokens.
func recordBootstrapTokens(
	ctx context.Context, s installation.AgreementStore, use installation.TokenUse, e audit.Entry,
) (installation.TokenPlan, error) {
	start := installation.StartUse{At: e.At, SigningKey: nil, Tokens: &use}

	plan, err := s.RecordStart(ctx, start, &installation.StartEntries{SigningKey: e, Tokens: e})

	return plan.Tokens, err
}

func recordAgreementKey(t *testing.T, s AgreementStore, use installation.SigningKeyUse, offset int) bool {
	t.Helper()

	added, err := recordSigningKey(t.Context(), s, use, agreementEntry(offset))
	if err != nil {
		t.Fatalf("record signing key: %v", err)
	}

	return added
}

func recordAgreementTokens(t *testing.T, s AgreementStore, offset int, verifiers ...string) installation.TokenPlan {
	t.Helper()

	plan, err := recordBootstrapTokens(t.Context(), s, agreementTokenUse(verifiers...), agreementEntry(offset))
	if err != nil {
		t.Fatalf("record tokens: %v", err)
	}

	return plan
}

// requireAgreementKeys fails the test when the recorded public keys are not
// the keys of seeds.
func requireAgreementKeys(t *testing.T, s AgreementStore, seeds ...byte) []installation.SigningKey {
	t.Helper()

	rows, err := s.ListSigningKeys(t.Context())
	if err != nil {
		t.Fatalf("list signing keys: %v", err)
	}

	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.PublicKey)

		if err := row.Validate(); err != nil {
			t.Errorf("recorded key %+v: %v", row, err)
		}
	}

	want := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		want = append(want, agreementKey(seed))
	}

	if !slices.Equal(got, want) {
		t.Fatalf("recorded keys = %v, want %v", got, want)
	}

	return rows
}

// requireAgreementPositions fails the test when the positions of the recorded
// tokens are not want.
func requireAgreementPositions(t *testing.T, s AgreementStore, want ...int) []installation.RecordedToken {
	t.Helper()

	rows, err := s.ListBootstrapTokens(t.Context())
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}

	got := make([]int, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.Position)
	}

	if !slices.Equal(got, want) {
		t.Fatalf("recorded positions = %v, want %v", got, want)
	}

	return rows
}

// agreementEntries returns the entries of the suite, newest first.
func agreementEntries(t *testing.T, s AgreementStore) []audit.Entry {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	// A new store holds the entries of its housekeeping grants. The suite
	// counts only its own entries.
	return slices.DeleteFunc(listing.Entries, func(e audit.Entry) bool { return e.Object != agreementObject })
}

func requireAgreementEntries(t *testing.T, s AgreementStore, want int) []audit.Entry {
	t.Helper()

	entries := agreementEntries(t, s)
	if len(entries) != want {
		t.Fatalf("entries of the installation = %d, want %d", len(entries), want)
	}

	return entries
}

func testAgreementFirstKey(t *testing.T, s AgreementStore) {
	t.Helper()

	requireAgreementKeys(t, s)

	if !recordAgreementKey(t, s, agreementKeyUse(1), 0) {
		t.Error("the first key is not reported as added")
	}

	if recordAgreementKey(t, s, agreementKeyUse(1), 1) {
		t.Error("the same key is reported as added again")
	}

	row := requireAgreementKeys(t, s, 1)[0]
	if !row.RecordedAt.Equal(agreementAt(0)) || row.RecordedAt.Location() != time.UTC || row.RecordedBy != "i-1" {
		t.Errorf("row = %+v, want the time of the entry and the instance", row)
	}

	entry := requireAgreementEntries(t, s, 1)[0]
	if len(entry.Changes) != 1 || entry.Changes[0].New != row.ID {
		t.Errorf("changes of the entry = %+v, want the key ID %s", entry.Changes, row.ID)
	}
}

func testAgreementKeyChange(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)

	if !recordAgreementKey(t, s, agreementKeyUse(2, 1), 1) {
		t.Error("the new key is not reported as added")
	}

	if recordAgreementKey(t, s, agreementKeyUse(1, 2), 2) {
		t.Error("the earlier key is reported as added again")
	}

	requireAgreementKeys(t, s, 1, 2)
	requireAgreementEntries(t, s, 2)
}

func testAgreementKeyRefused(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)

	added, err := recordSigningKey(t.Context(), s, agreementKeyUse(2, 3), agreementEntry(1))

	unknown, ok := errors.AsType[*installation.UnknownKeysError](err)
	if !ok || added || len(unknown.Keys) != 1 || unknown.Keys[0].PublicKey != agreementKey(1) {
		t.Fatalf("record = %v, %v, want an UnknownKeysError with the recorded public key", added, err)
	}

	requireAgreementKeys(t, s, 1)
	requireAgreementEntries(t, s, 1)
}

// raceAgreement runs both calls at the same time and fails the test when not
// exactly one of them succeeds or the other error is not want.
func raceAgreement(t *testing.T, want error, calls ...func() error) {
	t.Helper()

	errs := make(chan error, len(calls))
	start := make(chan struct{})

	for _, call := range calls {
		go func() {
			<-start

			errs <- call()
		}()
	}

	close(start)

	passed := 0

	for range calls {
		err := <-errs
		if err == nil {
			passed++
		} else if !errors.Is(err, want) {
			t.Errorf("a refused start = %v, want %v", err, want)
		}
	}

	if passed != 1 {
		t.Errorf("%d starts passed, want 1", passed)
	}
}

func testAgreementKeyRace(t *testing.T, s AgreementStore) {
	t.Helper()

	record := func(seed byte) func() error {
		return func() error {
			_, err := recordSigningKey(t.Context(), s, agreementKeyUse(seed), agreementEntry(int(seed)))

			return err
		}
	}

	raceAgreement(t, installation.ErrSigningKeyUnknown, record(1), record(2), record(3), record(4))
	requireAgreementEntries(t, s, 1)
}

func testAgreementKeyDelete(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)

	id := requireAgreementKeys(t, s, 1)[0].ID

	if err := s.DeleteSigningKey(t.Context(), id, agreementEntry(1)); err != nil {
		t.Fatalf("delete signing key: %v", err)
	}

	err := s.DeleteSigningKey(t.Context(), id, agreementEntry(2))
	if !errors.Is(err, installation.ErrSigningKeyNotFound) {
		t.Errorf("delete a missing key = %v, want ErrSigningKeyNotFound", err)
	}

	requireAgreementKeys(t, s)
	requireAgreementEntries(t, s, 2)
	recordAgreementKey(t, s, agreementKeyUse(2), 3)
}

func agreementHashing(fill byte) installation.TokenHashing {
	return installation.TokenHashing{
		Salt: bytes.Repeat(
			[]byte{fill},
			installation.MinTokenSaltBytes,
		),
		MemoryKiB:   19456,
		Iterations:  2,
		Parallelism: 1,
	}
}

// testAgreementAllOrNothing starts with one part that agrees and one part that
// does not. The part that agrees must not stay in the record: with a new
// signing key in it, each other instance would refuse to start.
func testAgreementAllOrNothing(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 1, "va", "vb")

	start := func(key installation.SigningKeyUse, tokens installation.TokenUse) error {
		plan, err := s.RecordStart(t.Context(),
			installation.StartUse{At: agreementAt(2), SigningKey: &key, Tokens: &tokens},
			&installation.StartEntries{SigningKey: agreementEntry(2), Tokens: agreementEntry(2)})
		if err != nil && (plan.SigningKey != nil || plan.Hashing != nil || !plan.Tokens.Empty()) {
			t.Errorf("plan of a refused start = %+v, want none", plan)
		}

		return err
	}

	if err := start(agreementKeyUse(2, 1), agreementTokenUse("vb", "va")); !errors.Is(err, installation.ErrTokenMoved) {
		t.Errorf("a new key with a moved token = %v, want ErrTokenMoved", err)
	}

	err := start(agreementKeyUse(2), agreementTokenUse("va", "vc"))
	if !errors.Is(err, installation.ErrSigningKeyUnknown) {
		t.Errorf("a new token with an unknown key = %v, want ErrSigningKeyUnknown", err)
	}

	stale := agreementStaleUse()

	if err := start(agreementKeyUse(2, 1), stale); !errors.Is(err, installation.ErrTokenHashingStale) {
		t.Errorf("a new key with another salt = %v, want ErrTokenHashingStale", err)
	}

	requireAgreementKeys(t, s, 1)
	requireAgreementPositions(t, s, 1, 2)
	requireAgreementEntries(t, s, 2)

	if err := start(agreementKeyUse(2, 1), agreementTokenUse("va", "vc")); err != nil {
		t.Fatalf("a start that agrees: %v", err)
	}

	requireAgreementKeys(t, s, 1, 2)
	requireAgreementPositions(t, s, 1, 2, 2)
	requireAgreementEntries(t, s, 4)
}

// agreementStaleUse returns a list whose salt is not the one of
// agreementTokenUse.
func agreementStaleUse() installation.TokenUse {
	hashing := agreementHashing(2)

	return installation.TokenUse{
		Instance: "i-1", Verifiers: []string{agreementVerifier(hashing, "va")}, Hashing: hashing,
	}
}

func compareAgreement(
	t *testing.T, s AgreementStore, key installation.SigningKeyUse, tokens installation.TokenUse,
) (installation.StartPlan, error) {
	t.Helper()

	return s.CompareStart(t.Context(), installation.StartUse{At: agreementAt(9), SigningKey: &key, Tokens: &tokens})
}

// requireNoTokenHashing fails the test when the record has a salt.
func requireNoTokenHashing(t *testing.T, s AgreementStore) {
	t.Helper()

	if _, err := s.GetTokenHashing(t.Context()); !errors.Is(err, installation.ErrNoTokenHashing) {
		t.Errorf("salt of the record = %v, want ErrNoTokenHashing", err)
	}
}

// testAgreementCompare compares the first start. The plan is the one of a start,
// and nothing of it is in the record.
func testAgreementCompare(t *testing.T, s AgreementStore) {
	t.Helper()

	plan, err := compareAgreement(t, s, agreementKeyUse(1), agreementTokenUse("va", "vb"))
	if err != nil || plan.SigningKey == nil || plan.Hashing == nil || len(plan.Tokens.Add) != 2 {
		t.Fatalf("comparison with an empty record = %+v, %v, want a key, a salt and two tokens", plan, err)
	}

	requireAgreementKeys(t, s)
	requireAgreementPositions(t, s)
	requireAgreementEntries(t, s, 0)
	requireNoTokenHashing(t, s)
}

// testAgreementCompareRecorded does the same with a record that has rows.
func testAgreementCompareRecorded(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 1, "va", "vb")

	plan, err := compareAgreement(t, s, agreementKeyUse(1), agreementTokenUse("va", "vb"))
	if err != nil || plan.SigningKey != nil || plan.Hashing != nil || !plan.Tokens.Empty() {
		t.Errorf("comparison of the same start = %+v, %v, want no change", plan, err)
	}

	plan, err = compareAgreement(t, s, agreementKeyUse(2, 1), agreementTokenUse("va", "vc"))
	if err != nil || plan.SigningKey == nil || len(plan.Tokens.Add) != 1 {
		t.Errorf("comparison of a planned change = %+v, %v, want a key and a token", plan, err)
	}

	requireAgreementKeys(t, s, 1)
	requireAgreementPositions(t, s, 1, 2)
	requireAgreementEntries(t, s, 2)
}

// testAgreementCompareRefuses compares starts that do not agree, and values that
// are not allowed.
func testAgreementCompareRefuses(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 1, "va", "vb")

	badKey := agreementKeyUse(1)
	badKey.PublicKey = "'; DROP TABLE audit_signing_keys; --"

	badTokens := agreementTokenUse()
	badTokens.Verifiers = []string{badTokens.Hashing.VerifierPrefix() + "' OR '1'='1"}

	for _, tc := range []*struct {
		want   error
		name   string
		key    installation.SigningKeyUse
		tokens installation.TokenUse
	}{
		{
			name: "unknown key", key: agreementKeyUse(2), tokens: agreementTokenUse("va", "vb"),
			want: installation.ErrSigningKeyUnknown,
		},
		{
			name: "moved token", key: agreementKeyUse(1), tokens: agreementTokenUse("vb", "va"),
			want: installation.ErrTokenMoved,
		},
		{
			name: "another salt", key: agreementKeyUse(1), tokens: agreementStaleUse(),
			want: installation.ErrTokenHashingStale,
		},
		{name: "bad key", key: badKey, tokens: agreementTokenUse("va"), want: installation.ErrInvalidAgreement},
		{name: "bad verifier", key: agreementKeyUse(1), tokens: badTokens, want: installation.ErrInvalidAgreement},
	} {
		plan, err := compareAgreement(t, s, tc.key, tc.tokens)
		if !errors.Is(err, tc.want) || plan.SigningKey != nil || plan.Hashing != nil || !plan.Tokens.Empty() {
			t.Errorf("%s: comparison = %+v, %v, want %v and no plan", tc.name, plan, err, tc.want)
		}
	}

	requireAgreementKeys(t, s, 1)
	requireAgreementPositions(t, s, 1, 2)
	requireAgreementEntries(t, s, 2)
}

// testAgreementHasher records the verifier that the hasher of the server makes.
// The other tests use the same form with a fast hash.
func testAgreementHasher(t *testing.T, s AgreementStore) {
	t.Helper()

	budget, err := argon2id.NewBudget(localuser.DefaultHashMemoryBudgetKiB)
	if err != nil {
		t.Fatalf("new budget: %v", err)
	}

	hasher, err := argon2id.New(budget)
	if err != nil {
		t.Fatalf("new hasher: %v", err)
	}

	hashing := agreementHashing(1)

	verifier, err := hasher.HashWithSalt(t.Context(), "digest", hashing.Salt, localuser.HashParams{
		Algorithm: localuser.AlgorithmArgon2id, MemoryKiB: hashing.MemoryKiB, Iterations: hashing.Iterations,
		Parallelism: hashing.Parallelism, SaltBytes: installation.MinTokenSaltBytes,
		KeyBytes: localuser.DefaultKeyBytes,
	})
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	use := installation.TokenUse{Instance: "i-1", Verifiers: []string{string(verifier)}, Hashing: hashing}

	for i, added := range []int{1, 0} {
		plan, err := recordBootstrapTokens(t.Context(), s, use, agreementEntry(i))
		if err != nil || len(plan.Add) != added {
			t.Errorf("start %d = %+v, %v, want %d new tokens", i+1, plan, err, added)
		}
	}
}

func testAgreementHashing(t *testing.T, s AgreementStore) {
	t.Helper()

	requireNone := func(step string) {
		t.Helper()

		if _, err := s.GetTokenHashing(t.Context()); !errors.Is(err, installation.ErrNoTokenHashing) {
			t.Fatalf("%s: get token hashing = %v, want ErrNoTokenHashing", step, err)
		}
	}

	requireNone("empty record")
	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	requireNone("signing key only")
	recordAgreementTokens(t, s, 1, "va")

	other := agreementHashing(1)
	other.MemoryKiB = 65536

	for _, hashing := range []installation.TokenHashing{agreementHashing(2), other} {
		use := installation.TokenUse{
			Instance: "i-1", Verifiers: []string{agreementVerifier(hashing, "vb")}, Hashing: hashing,
		}

		_, err := recordBootstrapTokens(t.Context(), s, use, agreementEntry(2))
		if !errors.Is(err, installation.ErrTokenHashingStale) {
			t.Errorf("record with another salt or cost = %v, want ErrTokenHashingStale", err)
		}
	}

	requireAgreementHashing(t, s)
	requireAgreementPositions(t, s, 1)
}

// requireAgreementHashing fails the test when the stored salt and cost are not
// the first ones.
func requireAgreementHashing(t *testing.T, s AgreementStore) {
	t.Helper()

	got, err := s.GetTokenHashing(t.Context())
	if err != nil {
		t.Fatalf("get token hashing: %v", err)
	}

	if want := agreementHashing(1); got.VerifierPrefix() != want.VerifierPrefix() {
		t.Errorf("stored hashing = %+v, want %+v", got, want)
	}
}

func testAgreementTokens(t *testing.T, s AgreementStore) {
	t.Helper()

	requireAgreementPositions(t, s)

	if plan := recordAgreementTokens(t, s, 0, "VA", "VB"); len(plan.Add) != 2 {
		t.Errorf("first plan = %+v, want two new tokens", plan)
	}

	if plan := recordAgreementTokens(t, s, 1, "VA", "VB"); !plan.Empty() {
		t.Errorf("second plan = %+v, want no change", plan)
	}

	recordAgreementTokens(t, s, 2, "VA", "VC")

	// The instance that still has the earlier token of the position starts.
	if plan := recordAgreementTokens(t, s, 3, "VA", "VB"); !plan.Empty() {
		t.Errorf("plan of the earlier list = %+v, want no change", plan)
	}

	rows := requireAgreementPositions(t, s, 1, 2, 2)
	if !rows[2].RecordedAt.Equal(agreementAt(2)) || rows[2].RecordedBy != "i-1" {
		t.Errorf("row = %+v, want the time of the entry and the instance", rows[2])
	}

	entries := requireAgreementEntries(t, s, 2)
	if len(entries[0].Changes) != 1 || entries[0].Changes[0].Key != "bootstrap-tokens/"+rows[2].ID {
		t.Errorf("changes of the newest entry = %+v, want the row %s", entries[0].Changes, rows[2].ID)
	}

	for i := range entries {
		text := fmt.Sprintf("%+v", entries[i])
		for _, verifier := range agreementTokenUse("VA", "VB", "VC").Verifiers {
			if hash := verifier[strings.LastIndex(verifier, "$")+1:]; strings.Contains(text, hash) {
				t.Errorf("the entry %s holds a verifier", text)
			}
		}
	}
}

func testAgreementTokenMoved(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementTokens(t, s, 0, "va", "vb")

	id := requireAgreementPositions(t, s, 1, 2)[1].ID

	// The new token at position 2 must not stay after the refusal.
	plan, err := recordBootstrapTokens(t.Context(), s, agreementTokenUse("vb", "vc"), agreementEntry(1))

	moved, ok := errors.AsType[*installation.MovedTokenError](err)
	if !ok || !plan.Empty() || *moved != (installation.MovedTokenError{ID: id, Position: 1, Recorded: 2}) {
		t.Fatalf("record = %+v, %v, want a MovedTokenError", plan, err)
	}

	requireAgreementPositions(t, s, 1, 2)
	requireAgreementEntries(t, s, 1)
}

func testAgreementTokenRace(t *testing.T, s AgreementStore) {
	t.Helper()

	record := func(verifiers ...string) func() error {
		return func() error {
			_, err := recordBootstrapTokens(t.Context(), s, agreementTokenUse(verifiers...), agreementEntry(0))

			return err
		}
	}

	raceAgreement(t, installation.ErrTokenMoved, record("va", "vb"), record("vb", "va"))
	requireAgreementPositions(t, s, 1, 2)
	requireAgreementEntries(t, s, 1)
}

func testAgreementTokenDrop(t *testing.T, s AgreementStore) {
	t.Helper()

	for i := range installation.MaxTokensPerPosition {
		recordAgreementTokens(t, s, i, fmt.Sprintf("v%d", i))
	}

	full := slices.Repeat([]int{1}, installation.MaxTokensPerPosition)
	oldest := requireAgreementPositions(t, s, full...)[0]

	plan := recordAgreementTokens(t, s, 100, "new")
	if len(plan.Drop) != 1 || plan.Drop[0].ID != oldest.ID {
		t.Errorf("dropped = %+v, want %+v", plan.Drop, oldest)
	}

	if first := requireAgreementPositions(t, s, full...)[0]; first.ID == oldest.ID {
		t.Error("the oldest token stays")
	}
}

func testAgreementTokenDelete(t *testing.T, s AgreementStore) {
	t.Helper()

	recordAgreementTokens(t, s, 0, "va")

	id := requireAgreementPositions(t, s, 1)[0].ID

	if err := s.DeleteBootstrapToken(t.Context(), id, agreementEntry(1)); err != nil {
		t.Fatalf("delete token: %v", err)
	}

	err := s.DeleteBootstrapToken(t.Context(), id, agreementEntry(2))
	if !errors.Is(err, installation.ErrTokenRecordNotFound) {
		t.Errorf("delete a missing token = %v, want ErrTokenRecordNotFound", err)
	}

	requireAgreementPositions(t, s)
	requireAgreementEntries(t, s, 2)

	// A deleted record lets the token take another position.
	recordAgreementTokens(t, s, 3, "vb", "va")
}

func testAgreementHostile(t *testing.T, s AgreementStore) {
	t.Helper()

	ctx := t.Context()
	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 1, "va")

	for _, id := range []string{"", "%", "' OR '1'='1", "bat-' OR '1'='1", "bat-\x00", "../x", strings.Repeat("a", 300)} {
		if err := s.DeleteSigningKey(ctx, id, agreementEntry(2)); !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("delete signing key %q = %v, want ErrInvalidAgreement", id, err)
		}

		err := s.DeleteBootstrapToken(ctx, id, agreementEntry(2))
		if !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("delete token %q = %v, want ErrInvalidAgreement", id, err)
		}
	}

	short := agreementHashing(1)
	short.Salt = short.Salt[1:]
	prefix := agreementHashing(1).VerifierPrefix()

	for _, use := range []installation.TokenUse{
		agreementTokenUse(), agreementTokenUse("vz", "vz"),
		{Instance: "i-1", Verifiers: []string{prefix + "' OR '1'='1"}, Hashing: agreementHashing(1)},
		{Instance: "i-1", Verifiers: []string{prefix + "vz"}, Hashing: agreementHashing(1)},
		{Instance: "i-1\nlevel=ERROR", Verifiers: agreementTokenUse("vz").Verifiers, Hashing: agreementHashing(1)},
		{Instance: "i-1", Verifiers: agreementTokenUse("vz").Verifiers, Hashing: agreementHashing(2)},
		{Instance: "i-1", Verifiers: agreementTokenUse("vz").Verifiers, Hashing: short},
	} {
		_, err := recordBootstrapTokens(ctx, s, use, agreementEntry(2))
		if !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("record tokens %+v = %v, want ErrInvalidAgreement", use, err)
		}
	}

	badKey := agreementKeyUse(1)
	badKey.PublicKey = "'; DROP TABLE audit_signing_keys; --"

	_, err := recordSigningKey(ctx, s, badKey, agreementEntry(2))
	if !errors.Is(err, installation.ErrInvalidAgreement) {
		t.Errorf("record a bad key = %v, want ErrInvalidAgreement", err)
	}

	requireAgreementKeys(t, s, 1)
	requireAgreementPositions(t, s, 1)
	requireAgreementEntries(t, s, 2)
}

// testAgreementInvalidEntry proves that no change commits without its entry.
func testAgreementInvalidEntry(t *testing.T, s AgreementStore) {
	t.Helper()

	ctx := t.Context()
	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 1, "va")

	bad := agreementEntry(2)
	bad.Namespace = "acme"

	_, keyErr := recordSigningKey(ctx, s, agreementKeyUse(2, 1), bad)
	_, tokenErr := recordBootstrapTokens(ctx, s, agreementTokenUse("va", "vb"), bad)

	for name, err := range map[string]error{
		"record signing key": keyErr,
		"record tokens":      tokenErr,
		"delete signing key": s.DeleteSigningKey(ctx, requireAgreementKeys(t, s, 1)[0].ID, bad),
		"delete token":       s.DeleteBootstrapToken(ctx, requireAgreementPositions(t, s, 1)[0].ID, bad),
	} {
		if !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("%s with an entry of another scope = %v, want ErrInvalidEntry", name, err)
		}
	}

	requireAgreementKeys(t, s, 1)
	requireAgreementPositions(t, s, 1)
	requireAgreementEntries(t, s, 2)
}

func testAgreementUnavailable(t *testing.T, s AgreementStore) {
	t.Helper()

	ctx := t.Context()
	closeStore(t, s)

	_, keyErr := recordSigningKey(ctx, s, agreementKeyUse(1), agreementEntry(0))
	_, listErr := s.ListSigningKeys(ctx)
	_, hashErr := s.GetTokenHashing(ctx)
	_, tokenErr := recordBootstrapTokens(ctx, s, agreementTokenUse("va"), agreementEntry(0))
	_, compareErr := compareAgreement(t, s, agreementKeyUse(1), agreementTokenUse("va"))
	_, tokensErr := s.ListBootstrapTokens(ctx)

	for name, err := range map[string]error{
		"record signing key": keyErr, "list signing keys": listErr, "get token hashing": hashErr,
		"record tokens": tokenErr, "list tokens": tokensErr, "compare start": compareErr,
		"delete signing key": s.DeleteSigningKey(ctx, "0123456789abcdef", agreementEntry(0)),
		"delete token":       s.DeleteBootstrapToken(ctx, "bat-a", agreementEntry(0)),
	} {
		if !errors.Is(err, installation.ErrUnavailable) {
			t.Errorf("%s on a closed store = %v, want ErrUnavailable", name, err)

			continue
		}

		for _, text := range []string{"sql: database is closed", "closed pool", "SQLITE", "sqlite3", "pgx"} {
			if strings.Contains(err.Error(), text) {
				t.Errorf("%s on a closed store: error %q holds driver text %q", name, err, text)
			}
		}
	}
}

// CheckAgreementRestore proves that a restore keeps the live record: stage
// stages a backup of s, and apply puts it in the place of the live database.
// Without it, a restore could bring a removed key back or forget a new one.
func CheckAgreementRestore(t *testing.T, s AgreementStore, stage, apply func()) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 0, "a", "b")

	stage()

	recordAgreementKey(t, s, agreementKeyUse(2, 1), 1)
	recordAgreementTokens(t, s, 1, "a", "b", "c")

	apply()

	requireAgreementKeys(t, s, 1, 2)
	requireAgreementPositions(t, s, 1, 2, 3)

	requireAgreementHashing(t, s)
}

// AgreementRowCase is one row that the schema itself must refuse or take.
type AgreementRowCase struct {
	Name string
	// Insert is a statement that needs no placeholder in both dialects.
	Insert string
	OK     bool
}

// AgreementRowCases returns rows that a caller writes past every check of the
// store, in order. Only the constraints of the tables are left to refuse them.
func AgreementRowCases() []AgreementRowCase {
	key := func(id, public string) string {
		return "INSERT INTO audit_signing_keys (key_id, public_key, recorded_at_ms, recorded_by) VALUES ('" +
			id + "', '" + public + "', 1, 'server-a')"
	}
	token := func(id, position, verifier string) string {
		return "INSERT INTO bootstrap_tokens (id, position, verifier, recorded_at_ms, recorded_by) VALUES ('" +
			id + "', " + position + ", '" + verifier + "', 1, 'server-a')"
	}
	va, vb := agreementVerifier(agreementHashing(1), "va"), agreementVerifier(agreementHashing(1), "vb")
	idA, idB := strings.Repeat("a", 16), strings.Repeat("b", 16)
	public, other := strings.Repeat("A", 44), strings.Repeat("B", 44)

	return []AgreementRowCase{
		{Name: "a signing key", Insert: key(idA, public), OK: true},
		{Name: "the same key ID again", Insert: key(idA, other), OK: false},
		{Name: "the same public key again", Insert: key(idB, public), OK: false},
		{Name: "a short key ID", Insert: key("ab", other), OK: false},
		{Name: "a short public key", Insert: key(idB, "AB"), OK: false},
		{Name: "a token", Insert: token("bat-1", "1", va), OK: true},
		{Name: "the same token at another position", Insert: token("bat-2", "2", va), OK: false},
		{Name: "position 0", Insert: token("bat-3", "0", vb), OK: false},
		{Name: "position 33", Insert: token("bat-4", "33", vb), OK: false},
		{Name: "an empty verifier", Insert: token("bat-5", "1", ""), OK: false},
	}
}

// AgreementRepair is one statement of the guide that repairs the record in the
// database.
type AgreementRepair struct {
	// Statement is the text of the guide.
	Statement string
	repair    agreementRepairKind
}

type agreementRepairKind int

const (
	repairTokenRow agreementRepairKind = iota
	repairKeyRow
	repairSalt
	repairTokens
	repairKeys
)

// IDs of the rows that the guide deletes as an example.
const (
	repairTokenID = "bat-0123456789abcdef"
	repairKeyID   = "0123456789abcdef"
)

// AgreementRepairs returns the statements of the guide "Run several
// instances". schema is the qualified prefix of the control tables, for
// example public_control. with its dot, or empty for SQLite. The salt comes
// before the tokens: a start between the two statements then finds tokens with
// no salt and refuses. In the other order it records its tokens, and the second
// statement deletes their salt.
func AgreementRepairs(schema string) []AgreementRepair {
	return []AgreementRepair{
		{
			repair:    repairTokenRow,
			Statement: "DELETE FROM " + schema + "bootstrap_tokens WHERE id = '" + repairTokenID + "';",
		},
		{
			repair:    repairKeyRow,
			Statement: "DELETE FROM " + schema + "audit_signing_keys WHERE key_id = '" + repairKeyID + "';",
		},
		{repair: repairSalt, Statement: "DELETE FROM " + schema + "bootstrap_token_hashing;"},
		{repair: repairTokens, Statement: "DELETE FROM " + schema + "bootstrap_tokens;"},
		{repair: repairKeys, Statement: "DELETE FROM " + schema + "audit_signing_keys;"},
	}
}

// AgreementGuideSchema is the prefix of the tables in the statements of the
// guide for PostgreSQL. SQLite has no prefix.
const AgreementGuideSchema = "public_control."

// CheckAgreementGuide fails the test when the text of the guide does not hold
// each statement for schema, in the order of AgreementRepairs.
func CheckAgreementGuide(t *testing.T, guide, schema string) {
	t.Helper()

	last := -1

	for _, repair := range AgreementRepairs(schema) {
		at := strings.Index(guide, "\n"+repair.Statement+"\n")
		if at < 0 {
			t.Errorf("the guide does not hold the line %q", repair.Statement)

			continue
		}

		if at < last {
			t.Errorf("the guide has the line %q before an earlier step of the repair", repair.Statement)
		}

		last = at
	}
}

// CheckAgreementRepair damages the record past the port, proves that a start
// refuses and names the table and the row, and repairs the record with the
// statements of the guide. exec runs one statement on the database of s.
func CheckAgreementRepair(t *testing.T, s AgreementStore, schema string, exec func(statement string)) {
	t.Helper()

	run := func(name string, kinds ...agreementRepairKind) {
		left := len(kinds)

		for _, repair := range AgreementRepairs(schema) {
			if !slices.Contains(kinds, repair.repair) {
				continue
			}

			exec(repair.Statement)

			left--

			if left > 0 {
				requireStartInRepair(t, s, name)
			}
		}
	}
	token := func(id string) string {
		return "INSERT INTO " + schema + "bootstrap_tokens (id, position, verifier, recorded_at_ms, recorded_by) " +
			"VALUES ('" + id + "', 1, 'bad verifier', 1, 'i-1')"
	}
	key := func(id string) string {
		return "INSERT INTO " + schema + "audit_signing_keys (key_id, public_key, recorded_at_ms, recorded_by) " +
			"VALUES ('" + id + "', '" + agreementKey(9) + "', 1, 'i-1')"
	}
	hashing := schema + "bootstrap_token_hashing"
	damaged, lost := installation.ErrInvalidAgreement, installation.ErrTokenHashingLost

	for i, tc := range []struct {
		want    error
		name    string
		damage  string
		repairs []agreementRepairKind
		text    []string
	}{
		{
			name: "damaged token row", damage: token(repairTokenID), want: damaged,
			text: []string{"bootstrap_tokens", repairTokenID}, repairs: []agreementRepairKind{repairTokenRow},
		},
		{
			name: "damaged key row", damage: key(repairKeyID), want: damaged,
			text: []string{"audit_signing_keys", repairKeyID}, repairs: []agreementRepairKind{repairKeyRow},
		},
		{
			name: "token row with a hostile ID", damage: token("bat-a\nlevel=ERROR"), want: damaged,
			text:    []string{"bootstrap_tokens", "ID is not allowed"},
			repairs: []agreementRepairKind{repairSalt, repairTokens},
		},
		{
			name: "key row with a hostile ID", damage: key("0123456789\nabcde"), want: damaged,
			text: []string{"audit_signing_keys", "ID is not allowed"}, repairs: []agreementRepairKind{repairKeys},
		},
		{
			name: "no salt", damage: "DELETE FROM " + hashing, want: lost,
			text:    []string{"bootstrap_tokens", "bootstrap_token_hashing", "has none"},
			repairs: []agreementRepairKind{repairSalt, repairTokens},
		},
		{
			name: "another cost", damage: "UPDATE " + hashing + " SET iterations = iterations + 1", want: lost,
			text:    []string{"the row bat-", "bootstrap_tokens", "another salt or cost", "bootstrap_token_hashing"},
			repairs: []agreementRepairKind{repairSalt, repairTokens},
		},
	} {
		if err := agreementStart(t, s, i); err != nil {
			t.Fatalf("%s: start before the damage: %v", tc.name, err)
		}

		exec(tc.damage)

		_, compareErr := compareAgreement(t, s, agreementKeyUse(1), agreementTokenUse("va", "vb"))
		requireDamagedStart(t, tc.name+" (comparison)", compareErr, tc.want, tc.text)
		requireDamagedStart(t, tc.name, agreementStart(t, s, i), tc.want, tc.text)
		run(tc.name, tc.repairs...)

		if err := agreementStart(t, s, i); err != nil {
			t.Errorf("%s: start after the repair: %v", tc.name, err)
		}
	}
}

// requireStartInRepair runs a start between two statements of one repair. An
// instance that a supervisor restarts does this. The start must refuse and write
// nothing: a token that it records loses its salt at the next statement.
func requireStartInRepair(t *testing.T, s AgreementStore, name string) {
	t.Helper()

	before := len(agreementEntries(t, s))

	if err := agreementStart(t, s, 0); err == nil {
		t.Errorf("%s: a start between the statements of the repair passed, want a refusal", name)
	}

	if after := len(agreementEntries(t, s)); after != before {
		t.Errorf("%s: a start between the statements wrote %d entries, want 0", name, after-before)
	}

	requireNoTokenHashing(t, s)
}

// agreementStart runs a start with one signing key and two tokens.
func agreementStart(t *testing.T, s AgreementStore, offset int) error {
	t.Helper()

	key, tokens := agreementKeyUse(1), agreementTokenUse("va", "vb")

	_, err := s.RecordStart(t.Context(),
		installation.StartUse{At: agreementAt(offset), SigningKey: &key, Tokens: &tokens},
		&installation.StartEntries{SigningKey: agreementEntry(offset), Tokens: agreementEntry(offset)})

	return err
}

func requireDamagedStart(t *testing.T, name string, err, want error, texts []string) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s: start = %v, want %v", name, err, want)

		return
	}

	for _, text := range texts {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("%s: the error %q does not hold %q", name, err, text)
		}
	}

	if strings.ContainsAny(err.Error(), "\n\x1b") || strings.Contains(err.Error(), "bad verifier") {
		t.Errorf("%s: the error %q holds the damaged value", name, err)
	}
}
