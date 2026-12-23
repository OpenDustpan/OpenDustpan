package installation_test

import (
	"bytes"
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

// verifierOf returns a verifier in the form of the hasher, with the salt and the
// cost of hashing. Each name gives another hash of 32 bytes.
func verifierOf(hashing installation.TokenHashing, name string) string {
	hash := sha256.Sum256([]byte(name))

	return hashing.VerifierPrefix() + base64.RawStdEncoding.EncodeToString(hash[:])
}

// verifiersOf returns the verifiers of names with the salt of testHashing(1).
func verifiersOf(names ...string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, verifierOf(testHashing(1), name))
	}

	return out
}

// token returns a row with the verifier of name and the salt of testHashing(1).
func token(id string, position int, name string, atMs int64) installation.StoredToken {
	return tokenRow(id, position, verifierOf(testHashing(1), name), atMs)
}

func tokenRow(id string, position int, verifier string, atMs int64) installation.StoredToken {
	return installation.StoredToken{
		RecordedAt: time.UnixMilli(atMs).UTC(), ID: id, RecordedBy: "i-1", Position: position,
		Verifier: verifier,
	}
}

// testHashing returns a salt and a cost. fill is each byte of the salt.
func testHashing(fill byte) installation.TokenHashing {
	return installation.TokenHashing{
		Salt: slices.Repeat([]byte{fill}, installation.MinTokenSaltBytes), MemoryKiB: 19456, Iterations: 2,
		Parallelism: 1,
	}
}

// tokenUse returns a list of the tokens in names with the salt of
// testHashing(1).
func tokenUse(names ...string) installation.TokenUse {
	return installation.TokenUse{Instance: "i-2", Verifiers: verifiersOf(names...), Hashing: testHashing(1)}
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

			plan, err := tokenUse(tc.verifiers...).Plan(tc.recorded, at)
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
		plan, err := tokenUse(verifiers...).Plan(two, time.UnixMilli(5))

		moved, ok := errors.AsType[*installation.MovedTokenError](err)
		if !ok || !errors.Is(err, installation.ErrTokenMoved) || *moved != want || !plan.Empty() {
			t.Fatalf("%s: Plan = %+v, %v, want %v", name, plan, err, &want)
		}

		if strings.Contains(err.Error(), "argon2id") {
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
		return installation.TokenUse{Instance: "i-1", Verifiers: verifiers, Hashing: testHashing(1)}.Validate()
	}
	good32 := verifierOf(testHashing(1), "v")
	otherSalt := verifierOf(testHashing(2), "v")
	badInstance := tokenUse("v")
	badInstance.Instance = "a b"
	badSalt := tokenUse()
	badSalt.Hashing.Salt = nil
	badSalt.Verifiers = []string{verifierOf(badSalt.Hashing, "v")}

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
		"too many tokens":           use(slices.Repeat([]string{good32}, installation.MaxTokenPositions+1)...),
		"empty verifier":            use(""),
		"verifier with no salt":     use(good32[strings.LastIndex(good32, "$")+1:]),
		"verifier of another salt":  use(otherSalt),
		"verifier with more parts":  use(testHashing(1).VerifierPrefix() + "x$" + good32[strings.LastIndex(good32, "$")+1:]),
		"list with a bad salt":      badSalt.Validate(),
		"long verifier":             use(good32 + long),
		"verifier with a quote":     use(good32[:len(good32)-1] + "'"),
		"repeated verifier":         use(good32, good32),
		"tokens of a bad instance":  badInstance.Validate(),
		"row at position 0":         token("bat-a", 0, "v", 1).Validate(),
		"row after the last place":  token("bat-a", installation.MaxTokenPositions+1, "v", 1).Validate(),
		"row with a bad ID":         token("bat-A", 1, "v", 1).Validate(),
		"row with an empty hash":    tokenRow("bat-a", 1, "", 1).Validate(),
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

// TestVerifierHashHostile gives each layer a verifier whose hash no start can
// make. A stored one would match no token, so each start would record its token
// as a replacement.
func TestVerifierHashHostile(t *testing.T) {
	t.Parallel()

	prefix := testHashing(1).VerifierPrefix()
	raw := bytes.Repeat([]byte{0xff}, 32)
	good := base64.RawStdEncoding.EncodeToString(raw)

	for name, hash := range map[string]string{
		"no hash":                     "",
		"text that is no base64":      strings.Repeat("$", 43),
		"31 bytes":                    base64.RawStdEncoding.EncodeToString(raw[:31]),
		"33 bytes":                    base64.RawStdEncoding.EncodeToString(append(slices.Clone(raw), 1)),
		"padding":                     base64.StdEncoding.EncodeToString(raw),
		"URL alphabet":                base64.RawURLEncoding.EncodeToString(raw),
		"bits after the last byte":    good[:len(good)-1] + "9",
		"line break in the hash":      good[:10] + "\n" + good[10:],
		"line break after the hash":   good + "\n",
		"carriage return in the hash": good[:10] + "\r" + good[10:],
	} {
		use := installation.TokenUse{Instance: "i-1", Verifiers: []string{prefix + hash}, Hashing: testHashing(1)}
		if err := use.Validate(); !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("%s: list = %v, want ErrInvalidAgreement", name, err)
		}

		if err := tokenRow("bat-a", 1, prefix+hash, 1).Validate(); !errors.Is(err, installation.ErrInvalidAgreement) {
			t.Errorf("%s: row = %v, want ErrInvalidAgreement", name, err)
		}
	}

	use := installation.TokenUse{Instance: "i-1", Verifiers: []string{prefix + good}, Hashing: testHashing(1)}
	if err := use.Validate(); err != nil {
		t.Errorf("a good verifier = %v, want no error", err)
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

	plan, err := tokenUse("v").Plan([]installation.StoredToken{token("bat-a", 99, "v", 1)}, time.UnixMilli(1))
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

// TestTokenUsePlanOlder proves that the plan names each listed token that has a
// newer token at its position.
func TestTokenUsePlanOlder(t *testing.T) {
	t.Parallel()

	recorded := []installation.StoredToken{
		token("bat-a", 1, "va", 1), token("bat-c", 2, "vc", 9), token("bat-b", 2, "vb", 1),
	}

	for _, tc := range []struct {
		name string
		list []string
		want []string
	}{
		{name: "newest tokens", list: []string{"va", "vc"}, want: nil},
		{name: "older token", list: []string{"va", "vb"}, want: []string{"bat-b"}},
		{name: "new token", list: []string{"va", "vd"}, want: nil},
	} {
		plan, err := tokenUse(tc.list...).Plan(recorded, time.UnixMilli(20))
		if err != nil {
			t.Fatalf("%s: Plan: %v", tc.name, err)
		}

		var got []string
		for _, row := range plan.Older {
			got = append(got, row.ID)
		}

		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: older rows = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// startUse returns a start with the signing key of seed 2, which knows the key
// of seed 1, and the tokens in names with the salt of testHashing(1).
func startUse(names ...string) installation.StartUse {
	key := installation.SigningKeyUse{PublicKey: publicKey(2), Instance: "i-2", Accepts: []string{publicKey(1)}}
	tokens := tokenUse(names...)

	return installation.StartUse{At: time.UnixMilli(5).UTC(), SigningKey: &key, Tokens: &tokens}
}

func TestStartUsePlan(t *testing.T) {
	t.Parallel()

	first, err := startUse("va").Plan(installation.StartRecord{Hashing: nil, SigningKeys: nil, Tokens: nil})
	if err != nil || first.SigningKey == nil || first.Hashing == nil || len(first.Tokens.Add) != 1 {
		t.Fatalf("plan of the first start = %+v, %v, want a key, a salt and a token", first, err)
	}

	requirePlanEntries(t, first, "keys", "tokens")

	stored := testHashing(1)

	second, err := startUse("va").Plan(installation.StartRecord{
		Hashing: &stored, SigningKeys: []installation.SigningKey{*first.SigningKey}, Tokens: first.Tokens.Add,
	})
	if err != nil || second.SigningKey != nil || second.Hashing != nil || !second.Tokens.Empty() {
		t.Errorf("plan of the same start = %+v, %v, want no change", second, err)
	}

	requirePlanEntries(t, second)
}

// requirePlanEntries fails the test when the entries of the plan do not have
// the objects in want, with one change each.
func requirePlanEntries(t *testing.T, plan installation.StartPlan, want ...string) {
	t.Helper()

	entries := new(installation.StartEntries)
	entries.SigningKey.Object, entries.Tokens.Object = "keys", "tokens"

	planned := plan.Entries(entries)
	got := make([]string, 0, len(planned))

	for i := range planned {
		got = append(got, planned[i].Object)

		if len(planned[i].Changes) != 1 {
			t.Errorf("entry %s has %d changes, want 1", planned[i].Object, len(planned[i].Changes))
		}
	}

	if !slices.Equal(got, want) {
		t.Errorf("entries of the plan = %v, want %v", got, want)
	}
}

// TestStartUsePlanRefuses gives the comparison one part that does not agree. The
// start has a new signing key, and the plan must not hold it.
func TestStartUsePlanRefuses(t *testing.T) {
	t.Parallel()

	stored, otherSalt, otherCost := testHashing(1), testHashing(2), testHashing(1)
	otherCost.Iterations++

	row := func(hashing installation.TokenHashing, id string) []installation.StoredToken {
		return []installation.StoredToken{tokenRow(id, 2, verifierOf(hashing, "va"), 1)}
	}

	for _, tc := range []struct {
		want    error
		hashing *installation.TokenHashing
		name    string
		tokens  []installation.StoredToken
		text    []string
	}{
		{
			name: "moved token", hashing: &stored, tokens: row(stored, "bat-a"), want: installation.ErrTokenMoved,
			text: []string{"position 1", "position 2", "bat-a"},
		},
		{
			name: "tokens with no salt", hashing: nil, tokens: row(stored, "bat-a"),
			want: installation.ErrTokenHashingLost, text: []string{"bootstrap_tokens", "bootstrap_token_hashing"},
		},
		{
			name: "tokens of another salt", hashing: &stored, tokens: row(otherSalt, "bat-a"),
			want: installation.ErrTokenHashingLost, text: []string{"the row bat-a", "another salt or cost"},
		},
		{
			name: "tokens of another cost", hashing: &stored, tokens: row(otherCost, "bat-a"),
			want: installation.ErrTokenHashingLost, text: []string{"the row bat-a", "another salt or cost"},
		},
		{
			name: "row with one part more", hashing: &stored,
			tokens: []installation.StoredToken{tokenRow("bat-a", 2, stored.VerifierPrefix()+"x$"+
				strings.TrimPrefix(verifierOf(stored, "va"), stored.VerifierPrefix()), 1)},
			want: installation.ErrTokenHashingLost, text: []string{"the row bat-a", "another salt or cost"},
		},
		{
			name: "salt of another first start", hashing: &otherSalt, tokens: row(otherSalt, "bat-a"),
			want: installation.ErrTokenHashingStale, text: nil,
		},
		{
			name: "damaged row", hashing: &stored, tokens: []installation.StoredToken{token("bat-a", 99, "v", 1)},
			want: installation.ErrInvalidAgreement, text: []string{"the row bat-a of the table bootstrap_tokens"},
		},
		{
			name: "damaged row with a hostile ID", hashing: nil,
			tokens: []installation.StoredToken{token("bat-\x1b[31m\n", 1, "v", 1)},
			want:   installation.ErrInvalidAgreement, text: []string{"bootstrap_tokens", "ID is not allowed"},
		},
	} {
		plan, err := startUse("va").Plan(installation.StartRecord{
			Hashing: tc.hashing, SigningKeys: nil, Tokens: tc.tokens,
		})
		if !errors.Is(err, tc.want) || plan.SigningKey != nil || plan.Hashing != nil || !plan.Tokens.Empty() {
			t.Errorf("%s: Plan = %+v, %v, want %v and no plan", tc.name, plan, err, tc.want)

			continue
		}

		for _, text := range tc.text {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("%s: the error %q does not hold %q", tc.name, err, text)
			}
		}

		if strings.ContainsAny(err.Error(), "\x1b\n") || strings.Contains(err.Error(), "argon2id") {
			t.Errorf("%s: the error %q holds a value of the row", tc.name, err)
		}
	}
}

// TestUnknownKeysErrorLimit proves that a record with many keys gives a short
// text, with the instance of each shown key.
func TestUnknownKeysErrorLimit(t *testing.T) {
	t.Parallel()

	recorded := make([]installation.SigningKey, 0, installation.MaxShownKeys+3)
	for seed := range installation.MaxShownKeys + 3 {
		recorded = append(recorded, signingKey(t, byte(seed+10)))
	}

	use := installation.SigningKeyUse{PublicKey: publicKey(1), Instance: "i-2", Accepts: nil}
	_, err := use.Check(recorded)

	unknown, ok := errors.AsType[*installation.UnknownKeysError](err)
	if !ok || len(unknown.Shown()) != installation.MaxShownKeys {
		t.Fatalf("Check = %v, want an UnknownKeysError that shows %d keys", err, installation.MaxShownKeys)
	}

	if text := err.Error(); !strings.Contains(text, recorded[0].ID+" (recorded by i-1)") ||
		!strings.HasSuffix(text, " and 3 more") || strings.Contains(text, recorded[installation.MaxShownKeys].ID) {
		t.Errorf("error = %q, want the shown keys with their instance and the count of the others", text)
	}
}
