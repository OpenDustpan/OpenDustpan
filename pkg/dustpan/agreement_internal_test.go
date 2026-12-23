package dustpan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
)

// fixedAgreement is an installation.AgreementStore that answers fixed values.
type fixedAgreement struct {
	installation.AgreementStore

	startErr error
	// compareErr is the answer of the comparison that writes nothing.
	compareErr error
	hashErr    error
	hashing    installation.TokenHashing
	plan       installation.StartPlan
	starts     *int
	// passAfter is the count of refused starts after which a start passes. With
	// 0, startErr refuses each one.
	passAfter int
}

func (f fixedAgreement) CompareStart(
	context.Context, installation.StartUse,
) (installation.StartPlan, error) {
	return f.plan, f.compareErr
}

func (f fixedAgreement) RecordStart(
	context.Context, installation.StartUse, *installation.StartEntries,
) (installation.StartPlan, error) {
	if f.starts != nil {
		*f.starts++

		if f.passAfter > 0 && *f.starts > f.passAfter {
			return f.plan, nil
		}
	}

	return f.plan, f.startErr
}

func (f fixedAgreement) GetTokenHashing(context.Context) (installation.TokenHashing, error) {
	return f.hashing, f.hashErr
}

func agreementServer(t *testing.T, store installation.AgreementStore, auditStore audit.ServerStore) *Server {
	t.Helper()

	signer, err := audit.NewSigner(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	tokens, err := identity.NewStaticTokens("agreement-token-one-0123456789-0123456789")
	if err != nil {
		t.Fatalf("new tokens: %v", err)
	}

	srv := new(Server)
	srv.logger = slog.New(slog.DiscardHandler)
	srv.now = func() time.Time { return time.Unix(1, 0).UTC() }
	srv.instances.id = "i-1"
	srv.agreement = agreementStart{
		store:     store,
		audit:     auditStore,
		signer:    signer,
		tokens:    tokens,
		compared:  nil,
		budgetKiB: localuser.DefaultHashMemoryBudgetKiB,
	}

	return srv
}

// TestCheckAgreementFailsClosed proves that a record that cannot be read, a
// changed salt row and a refusal with a failed audit append each stop the
// start.
func TestCheckAgreementFailsClosed(t *testing.T) {
	t.Parallel()

	salt := func(length int, memoryKiB uint32) installation.TokenHashing {
		return installation.TokenHashing{
			Salt:        make([]byte, length),
			MemoryKiB:   memoryKiB,
			Iterations:  2,
			Parallelism: 1,
		}
	}
	good := salt(16, localuser.DefaultMemoryKiB)

	noPlan := installation.StartPlan{
		SigningKey: nil, Hashing: nil, Tokens: installation.TokenPlan{Add: nil, Drop: nil, Older: nil},
	}
	fixed := func(startErr, hashErr error, hashing installation.TokenHashing) fixedAgreement {
		return fixedAgreement{
			AgreementStore: nil, startErr: startErr, compareErr: startErr, hashErr: hashErr, hashing: hashing,
			plan: noPlan, starts: nil, passAfter: 0,
		}
	}

	for name, tc := range map[string]struct {
		want  error
		store fixedAgreement
	}{
		"record down": {want: installation.ErrUnavailable, store: fixed(installation.ErrUnavailable, nil, good)},
		"salt down":   {want: installation.ErrUnavailable, store: fixed(nil, installation.ErrUnavailable, good)},
		"salt row with an unbounded cost": {
			want: installation.ErrInvalidAgreement, store: fixed(nil, nil, salt(16, 1<<31)),
		},
		"salt row with a short salt": {
			want: installation.ErrInvalidAgreement, store: fixed(nil, nil, salt(1, localuser.DefaultMemoryKiB)),
		},
		"salt that changes each time": {
			want: installation.ErrTokenHashingStale, store: fixed(installation.ErrTokenHashingStale, nil, good),
		},
		"refused key with a failed append": {
			want: installation.ErrSigningKeyUnknown, store: fixed(&installation.UnknownKeysError{Keys: nil}, nil, good),
		},
		"refused token with a failed append": {
			want:  installation.ErrTokenMoved,
			store: fixed(&installation.MovedTokenError{ID: "bat-a", Position: 1, Recorded: 2}, nil, good),
		},
		"lost salt with a failed append": {
			want:  installation.ErrTokenHashingLost,
			store: fixed(&installation.LostHashingError{ID: "bat-a", Missing: false}, nil, good),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			audited := agreementServer(t, tc.store, failingServerAudit{})
			if err := audited.checkAgreement(t.Context()); !errors.Is(err, tc.want) {
				t.Errorf("checkAgreement = %v, want %v", err, tc.want)
			}

			if err := agreementServer(t, tc.store, nil).checkAgreement(t.Context()); !errors.Is(err, tc.want) {
				t.Errorf("checkAgreement with no audit store = %v, want %v", err, tc.want)
			}

			// The first comparison refuses the same starts.
			if err := audited.compareAgreement(t.Context()); !errors.Is(err, tc.want) {
				t.Errorf("compareAgreement = %v, want %v", err, tc.want)
			}
		})
	}
}

// loggedAgreement runs checkAgreement on store with no audit store and returns
// its log and its error.
func loggedAgreement(t *testing.T, store fixedAgreement) (string, error) {
	t.Helper()

	var logs bytes.Buffer

	srv := agreementServer(t, store, nil)
	srv.logger = slog.New(slog.NewTextHandler(&logs, nil))

	err := srv.checkAgreement(t.Context())

	return logs.String(), err
}

func agreementTestHashing() installation.TokenHashing {
	defaults := localuser.DefaultHashParams()

	return installation.TokenHashing{
		Salt: make([]byte, defaults.SaltBytes), MemoryKiB: defaults.MemoryKiB, Iterations: defaults.Iterations,
		Parallelism: defaults.Parallelism,
	}
}

// TestRefusedStartWithoutAuditStoreWarns proves that a refusal with no audit
// store leaves a warning, because no denied entry exists.
func TestRefusedStartWithoutAuditStoreWarns(t *testing.T) {
	t.Parallel()

	logs, err := loggedAgreement(t, fixedAgreement{
		AgreementStore: nil, compareErr: nil, hashErr: nil, hashing: agreementTestHashing(), starts: nil, passAfter: 0,
		startErr: &installation.MovedTokenError{ID: "bat-a", Position: 1, Recorded: 2},
		plan: installation.StartPlan{
			SigningKey: nil, Hashing: nil, Tokens: installation.TokenPlan{Add: nil, Drop: nil, Older: nil},
		},
	})
	if !errors.Is(err, installation.ErrTokenMoved) {
		t.Errorf("checkAgreement = %v, want ErrTokenMoved", err)
	}

	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "no audit store") ||
		!strings.Contains(logs, "bat-a") {
		t.Errorf("log = %q, want a warning with the reason", logs)
	}
}

// TestCheckAgreementWarnsOfOlderToken proves that the log names the position and
// the row of a listed token that is not the newest one, and no verifier.
func TestCheckAgreementWarnsOfOlderToken(t *testing.T) {
	t.Parallel()

	older := installation.RecordedToken{RecordedAt: time.Unix(1, 0), ID: "bat-old", RecordedBy: "i-1", Position: 2}

	logs, err := loggedAgreement(t, fixedAgreement{
		AgreementStore: nil, compareErr: nil, startErr: nil, hashErr: nil, hashing: agreementTestHashing(),
		starts: nil, passAfter: 0,
		plan: installation.StartPlan{
			SigningKey: nil, Hashing: nil,
			Tokens: installation.TokenPlan{Add: nil, Drop: nil, Older: []installation.RecordedToken{older}},
		},
	})
	if err != nil {
		t.Fatalf("checkAgreement: %v", err)
	}

	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "position=2") ||
		!strings.Contains(logs, "record_id=bat-old") || strings.Contains(logs, "argon2id") {
		t.Errorf("log = %q, want a warning with the position and the row", logs)
	}
}

// TestCheckAgreementReadsTheSaltAgain proves that a start compares again when
// another start stored its salt first, and that it stops after a fixed count.
func TestCheckAgreementReadsTheSaltAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want      error
		name      string
		passAfter int
		starts    int
	}{
		{name: "one other start", passAfter: 1, want: nil, starts: 2},
		{name: "a salt that changes each time", passAfter: 0, want: installation.ErrTokenHashingStale, starts: 3},
	} {
		starts := 0

		_, err := loggedAgreement(t, fixedAgreement{
			AgreementStore: nil, compareErr: nil, startErr: installation.ErrTokenHashingStale, hashErr: nil,
			hashing: agreementTestHashing(), starts: &starts, passAfter: tc.passAfter,
			plan: installation.StartPlan{
				SigningKey: nil, Hashing: nil, Tokens: installation.TokenPlan{Add: nil, Drop: nil, Older: nil},
			},
		})
		if !errors.Is(err, tc.want) || starts != tc.starts {
			t.Errorf("%s: checkAgreement = %v after %d comparisons, want %v after %d",
				tc.name, err, starts, tc.want, tc.starts)
		}
	}
}

// recordedUse is a fixedAgreement that keeps what each call compares.
type recordedUse struct {
	fixedAgreement

	compared, recorded []installation.StartUse
}

func (r *recordedUse) CompareStart(
	ctx context.Context, use installation.StartUse,
) (installation.StartPlan, error) {
	r.compared = append(r.compared, use)

	return r.fixedAgreement.CompareStart(ctx, use)
}

func (r *recordedUse) RecordStart(
	ctx context.Context, use installation.StartUse, entries *installation.StartEntries,
) (installation.StartPlan, error) {
	r.recorded = append(r.recorded, use)

	return r.fixedAgreement.RecordStart(ctx, use, entries)
}

// TestStartComparesTheSameTokensTwice proves that the second comparison of a
// start uses the salt and the verifiers of the first one, also with a new random
// salt, and that it still refuses what the first one passed.
func TestStartComparesTheSameTokensTwice(t *testing.T) {
	t.Parallel()

	store := new(recordedUse)
	store.hashErr = installation.ErrNoTokenHashing
	store.startErr = &installation.MovedTokenError{ID: "bat-a", Position: 1, Recorded: 2}

	srv := agreementServer(t, store, nil)

	if err := srv.compareAgreement(t.Context()); err != nil {
		t.Fatalf("first comparison: %v", err)
	}

	if len(store.recorded) != 0 {
		t.Error("the first comparison calls RecordStart")
	}

	if err := srv.checkAgreement(t.Context()); !errors.Is(err, installation.ErrTokenMoved) {
		t.Errorf("second comparison = %v, want ErrTokenMoved", err)
	}

	if len(store.compared) != 1 || len(store.recorded) != 1 ||
		!slices.Equal(store.compared[0].Tokens.Verifiers, store.recorded[0].Tokens.Verifiers) {
		t.Errorf("compared %+v and recorded %+v, want the same verifiers one time", store.compared, store.recorded)
	}
}

// TestAgreementRecordNamesTheOwnKey proves that the installation API knows the
// key that the server signs with, and no key with signed checkpoints off.
func TestAgreementRecordNamesTheOwnKey(t *testing.T) {
	t.Parallel()

	signer, err := audit.NewSigner(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	cfg := new(settings)
	if got := agreementRecord(cfg); got != nil {
		t.Errorf("record with no store = %+v, want nil", got)
	}

	cfg.agreementStore = new(fixedAgreement)
	if got := agreementRecord(cfg); got == nil || got.SigningKeyID != "" {
		t.Errorf("record with checkpoints off = %+v, want no key", got)
	}

	cfg.auditSigner = signer
	if got := agreementRecord(cfg); got == nil || got.SigningKeyID != signer.KeyID() {
		t.Errorf("record = %+v, want the key %s", got, signer.KeyID())
	}
}
