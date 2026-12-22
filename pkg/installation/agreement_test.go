package installation_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
)

func publicKey(seed byte) string {
	key := ed25519.NewKeyFromSeed([]byte(strings.Repeat(string(rune(seed)), ed25519.SeedSize)))

	return base64.StdEncoding.EncodeToString(key[ed25519.SeedSize:])
}

func signingKey(t *testing.T, seed byte) installation.SigningKey {
	t.Helper()

	use := installation.SigningKeyUse{PublicKey: publicKey(seed), Instance: "i-1", Accepts: nil}

	row, err := use.Row(time.UnixMilli(1))
	if err != nil {
		t.Fatalf("Row: %v", err)
	}

	return row
}

func token(id string, position int, verifier string, atMs int64) installation.StoredToken {
	return installation.StoredToken{
		RecordedAt: time.UnixMilli(atMs).UTC(), ID: id, RecordedBy: "i-1", Position: position,
		Verifier: verifier,
	}
}

func TestSigningKeyUseCheck(t *testing.T) {
	t.Parallel()

	first, second := signingKey(t, 1), signingKey(t, 2)

	for _, tc := range []struct {
		name     string
		accepts  []string
		recorded []installation.SigningKey
		signer   byte
		add      bool
	}{
		{name: "empty record", accepts: nil, recorded: nil, signer: 1, add: true},
		{name: "recorded signer", accepts: nil, recorded: []installation.SigningKey{first}, signer: 1, add: false},
		{
			name: "planned change", accepts: []string{publicKey(1)},
			recorded: []installation.SigningKey{first}, signer: 2, add: true,
		},
		{
			name: "earlier signer that knows the later one", accepts: []string{publicKey(2)},
			recorded: []installation.SigningKey{first, second}, signer: 1, add: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			use := installation.SigningKeyUse{PublicKey: publicKey(tc.signer), Instance: "i-2", Accepts: tc.accepts}

			add, err := use.Check(tc.recorded)
			if err != nil || add != tc.add {
				t.Errorf("Check = %v, %v, want %v, nil", add, err, tc.add)
			}
		})
	}
}

func TestSigningKeyUseCheckRefuses(t *testing.T) {
	t.Parallel()

	first, second, third := signingKey(t, 1), signingKey(t, 2), signingKey(t, 3)

	for _, tc := range []struct {
		name     string
		recorded []installation.SigningKey
		unknown  []installation.SigningKey
		signer   byte
	}{
		{
			name:     "new signer that does not know the record",
			recorded: []installation.SigningKey{first}, unknown: []installation.SigningKey{first}, signer: 2,
		},
		{
			name:     "earlier signer that does not know the later one",
			recorded: []installation.SigningKey{first, second}, unknown: []installation.SigningKey{second}, signer: 1,
		},
		{
			name:     "each missing key",
			recorded: []installation.SigningKey{first, second, third},
			unknown:  []installation.SigningKey{second, third}, signer: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			use := installation.SigningKeyUse{PublicKey: publicKey(tc.signer), Instance: "i-2", Accepts: nil}

			add, err := use.Check(tc.recorded)

			unknown, ok := errors.AsType[*installation.UnknownKeysError](err)
			if !ok || !errors.Is(err, installation.ErrSigningKeyUnknown) || add {
				t.Fatalf("Check = %v, %v, want an UnknownKeysError", add, err)
			}

			if !slices.Equal(unknown.Keys, tc.unknown) || !strings.Contains(err.Error(), tc.unknown[0].ID) {
				t.Errorf("Check = %v with the keys %+v, want %+v", err, unknown.Keys, tc.unknown)
			}
		})
	}
}

func TestTokenUsePlan(t *testing.T) {
	t.Parallel()

	two := []installation.StoredToken{token("bat-a", 1, "va", 1), token("bat-b", 2, "vb", 1)}

	full := make([]installation.StoredToken, 0, installation.MaxTokensPerPosition)
	for i := range installation.MaxTokensPerPosition {
		// The newest row comes first, so the test does not pass by the order of the rows.
		full = append(full, token(fmt.Sprintf("bat-%d", i), 1, fmt.Sprintf("old%d", i), int64(100-i)))
	}

	for _, tc := range []struct {
		name      string
		verifiers []string
		recorded  []installation.StoredToken
		added     []int
		dropped   []string
	}{
		{name: "empty record", verifiers: []string{"va", "vb"}, recorded: nil, added: []int{1, 2}, dropped: nil},
		{name: "same list", verifiers: []string{"va", "vb"}, recorded: two, added: nil, dropped: nil},
		{name: "replaced token", verifiers: []string{"va", "vc"}, recorded: two, added: []int{2}, dropped: nil},
		{
			name: "earlier token of the same position", verifiers: []string{"va", "vb"},
			recorded: append(slices.Clone(two), token("bat-c", 2, "vc", 2)), added: nil, dropped: nil,
		},
		{name: "last token removed", verifiers: []string{"va"}, recorded: two, added: nil, dropped: nil},
		{name: "full position", verifiers: []string{"new"}, recorded: full, added: []int{1}, dropped: []string{"bat-7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			at := time.UnixMilli(500).UTC()

			plan, err := installation.TokenUse{Instance: "i-2", Verifiers: tc.verifiers}.Plan(tc.recorded, at)
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}

			checkPlan(t, plan, tc.added, tc.dropped, at)
		})
	}
}

func TestTokenUsePlanRefuses(t *testing.T) {
	t.Parallel()

	two := []installation.StoredToken{token("bat-a", 1, "va", 1), token("bat-b", 2, "vb", 1)}
	want := installation.MovedTokenError{ID: "bat-b", Position: 1, Recorded: 2}

	for name, verifiers := range map[string][]string{
		"other order": {"vb", "va"}, "first token removed": {"vb"}, "new token next to it": {"vb", "new"},
	} {
		plan, err := installation.TokenUse{Instance: "i-2", Verifiers: verifiers}.Plan(two, time.UnixMilli(5))

		moved, ok := errors.AsType[*installation.MovedTokenError](err)
		if !ok || !errors.Is(err, installation.ErrTokenMoved) || *moved != want || !plan.Empty() {
			t.Fatalf("%s: Plan = %+v, %v, want %v", name, plan, err, &want)
		}

		if strings.Contains(err.Error(), "vb") {
			t.Errorf("%s: the error %q holds the verifier", name, err)
		}
	}
}

func checkPlan(t *testing.T, plan installation.TokenPlan, added []int, dropped []string, at time.Time) {
	t.Helper()

	positions := make([]int, 0, len(plan.Add))

	for _, row := range plan.Add {
		positions = append(positions, row.Position)

		if err := row.Validate(); err != nil || !row.RecordedAt.Equal(at) || row.RecordedBy != "i-2" {
			t.Errorf("new row %+v, err %v", row.RecordedToken, err)
		}
	}

	ids := make([]string, 0, len(plan.Drop))
	for _, row := range plan.Drop {
		ids = append(ids, row.ID)
	}

	if !slices.Equal(positions, added) || !slices.Equal(ids, dropped) {
		t.Errorf("plan adds %v and drops %v, want %v and %v", positions, ids, added, dropped)
	}

	checkPlanChanges(t, plan.Changes(), len(added)+len(dropped))
}

// checkPlanChanges fails the test when changes are not want rows, each with a
// key of its own and a subject.
func checkPlanChanges(t *testing.T, changes []audit.Change, want int) {
	t.Helper()

	if len(changes) != want {
		t.Errorf("changes = %+v, want %d", changes, want)
	}

	seen := make(map[string]bool, len(changes))
	for _, change := range changes {
		if !strings.HasPrefix(change.Key, "bootstrap-tokens/bat-") || seen[change.Key] {
			t.Errorf("the change %+v has no key of its own with the row ID", change)
		}

		seen[change.Key] = true

		if subject := change.New; subject != "" && !strings.HasPrefix(subject, "admin") {
			t.Errorf("the change %+v has a value that is no subject", change)
		}
	}
}

func TestAgreementHostile(t *testing.T) {
	t.Parallel()

	good := signingKey(t, 1)
	long := strings.Repeat("a", 300)
	hashing := func(salt int, memory, iterations uint32, lanes uint8) installation.TokenHashing {
		return installation.TokenHashing{
			Salt: make([]byte, salt), MemoryKiB: memory, Iterations: iterations, Parallelism: lanes,
		}
	}
	key := func(change func(*installation.SigningKey)) error {
		row := good
		change(&row)

		return row.Validate()
	}
	use := func(verifiers ...string) error {
		return installation.TokenUse{Instance: "i-1", Verifiers: verifiers}.Validate()
	}

	for name, err := range map[string]error{
		"key ID of another key":      key(func(k *installation.SigningKey) { k.ID = audit.KeyID(make([]byte, 32)) }),
		"short public key":           key(func(k *installation.SigningKey) { k.PublicKey = "AAAA" }),
		"public key with a new line": key(func(k *installation.SigningKey) { k.PublicKey += "\n" }),
		"public key that is no key":  key(func(k *installation.SigningKey) { k.PublicKey = "'; DROP TABLE x; --" }),
		"recorded by a new line":     key(func(k *installation.SigningKey) { k.RecordedBy = "i-1\nlevel=ERROR" }),
		"signer that is no key":      installation.SigningKeyUse{PublicKey: "x", Instance: "i-1", Accepts: nil}.Validate(),
		"accepted key that is no key": installation.SigningKeyUse{
			PublicKey: publicKey(1), Instance: "i-1", Accepts: []string{"x"},
		}.Validate(),
		"signer with no instance": installation.SigningKeyUse{
			PublicKey: publicKey(1), Instance: "", Accepts: nil,
		}.Validate(),
		"no tokens":                 use(),
		"too many tokens":           use(slices.Repeat([]string{"v"}, installation.MaxTokenPositions+1)...),
		"empty verifier":            use(""),
		"long verifier":             use(long),
		"verifier with a quote":     use("v'"),
		"repeated verifier":         use("v", "v"),
		"tokens of a bad instance":  installation.TokenUse{Instance: "a b", Verifiers: []string{"v"}}.Validate(),
		"row at position 0":         token("bat-a", 0, "v", 1).Validate(),
		"row after the last place":  token("bat-a", installation.MaxTokenPositions+1, "v", 1).Validate(),
		"row with a bad ID":         token("bat-A", 1, "v", 1).Validate(),
		"row with an empty hash":    token("bat-a", 1, "", 1).Validate(),
		"short salt":                hashing(installation.MinTokenSaltBytes-1, 1, 1, 1).Validate(),
		"long salt":                 hashing(installation.MaxTokenSaltBytes+1, 1, 1, 1).Validate(),
		"no memory":                 hashing(16, 0, 1, 1).Validate(),
		"no iterations":             hashing(16, 1, 0, 1).Validate(),
		"no lanes":                  hashing(16, 1, 1, 0).Validate(),
		"key ID in capitals":        installation.ValidKeyID("ABCDEF0123456789"),
		"short key ID":              installation.ValidKeyID("abc"),
		"key ID with a slash":       installation.ValidKeyID("abcdef01234567/9"),
		"record ID with no prefix":  installation.ValidRecordID("abc"),
		"record ID with a new line": installation.ValidRecordID("bat-a\nb"),
		"record ID of the prefix":   installation.ValidRecordID("bat-"),
		"long record ID":            installation.ValidRecordID("bat-" + long),
	} {
		if !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("%s: error = %v, want ErrInvalidAgreement", name, err)
		}
	}
}

// TestAgreementChangedRow gives the comparison a stored row that a person
// changed in the database.
func TestAgreementChangedRow(t *testing.T) {
	t.Parallel()

	row := signingKey(t, 1)
	row.PublicKey = publicKey(2)

	use := installation.SigningKeyUse{PublicKey: publicKey(2), Instance: "i-1", Accepts: nil}
	if add, err := use.Check([]installation.SigningKey{row}); !errors.Is(err, installation.ErrInvalidAgreement) || add {
		t.Errorf("Check = %v, %v, want ErrInvalidAgreement", add, err)
	}

	tokens := installation.TokenUse{Instance: "i-1", Verifiers: []string{"v"}}

	plan, err := tokens.Plan([]installation.StoredToken{token("bat-a", 99, "v", 1)}, time.UnixMilli(1))
	if !errors.Is(err, installation.ErrInvalidAgreement) || !plan.Empty() {
		t.Errorf("Plan = %+v, %v, want ErrInvalidAgreement", plan, err)
	}
}

// TestStoredTokenHashingHostile reads rows that a person changed. A cost
// outside the range of its field never becomes another cost.
func TestStoredTokenHashingHostile(t *testing.T) {
	t.Parallel()

	salt := make([]byte, installation.MinTokenSaltBytes)

	if _, err := installation.StoredTokenHashing(salt, 19456, 2, 1); err != nil {
		t.Fatalf("read a good row: %v", err)
	}

	cases := []struct {
		name                            string
		salt                            []byte
		memory, iterations, parallelism int64
	}{
		{name: "memory below 0", salt: salt, memory: -1, iterations: 2, parallelism: 1},
		{name: "memory over 32 bits", salt: salt, memory: 1<<32 + 19456, iterations: 2, parallelism: 1},
		{name: "iterations below 0", salt: salt, memory: 19456, iterations: -1, parallelism: 1},
		{name: "iterations over 32 bits", salt: salt, memory: 19456, iterations: 1<<32 + 2, parallelism: 1},
		{name: "parallelism below 0", salt: salt, memory: 19456, iterations: 2, parallelism: -1},
		{name: "parallelism over 8 bits", salt: salt, memory: 19456, iterations: 2, parallelism: 257},
		{name: "cost of 0", salt: salt, memory: 0, iterations: 2, parallelism: 1},
		{name: "short salt", salt: salt[1:], memory: 19456, iterations: 2, parallelism: 1},
	}

	for _, tc := range cases {
		_, err := installation.StoredTokenHashing(tc.salt, tc.memory, tc.iterations, tc.parallelism)
		if !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("%s: error = %v, want ErrInvalidAgreement", tc.name, err)
		}
	}
}
