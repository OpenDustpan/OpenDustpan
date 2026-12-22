package dustpan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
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

	keyErr   error
	tokenErr error
	hashErr  error
	hashing  installation.TokenHashing
}

func (f fixedAgreement) RecordSigningKey(context.Context, installation.SigningKeyUse, audit.Entry) (bool, error) {
	return false, f.keyErr
}

func (f fixedAgreement) KeepTokenHashing(
	context.Context, installation.TokenHashing,
) (installation.TokenHashing, error) {
	return f.hashing, f.hashErr
}

func (f fixedAgreement) RecordBootstrapTokens(
	context.Context, installation.TokenUse, audit.Entry,
) (installation.TokenPlan, error) {
	return installation.TokenPlan{Add: nil, Drop: nil}, f.tokenErr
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

	for name, tc := range map[string]struct {
		want  error
		store fixedAgreement
	}{
		"key record down": {
			want:  installation.ErrUnavailable,
			store: fixedAgreement{AgreementStore: nil, keyErr: installation.ErrUnavailable, tokenErr: nil, hashErr: nil, hashing: good},
		},
		"token record down": {
			want:  installation.ErrUnavailable,
			store: fixedAgreement{AgreementStore: nil, keyErr: nil, tokenErr: installation.ErrUnavailable, hashErr: nil, hashing: good},
		},
		"salt down": {
			want:  installation.ErrUnavailable,
			store: fixedAgreement{AgreementStore: nil, keyErr: nil, tokenErr: nil, hashErr: installation.ErrUnavailable, hashing: good},
		},
		"salt row with an unbounded cost": {
			want:  localuser.ErrInvalid,
			store: fixedAgreement{AgreementStore: nil, keyErr: nil, tokenErr: nil, hashErr: nil, hashing: salt(16, 1<<31)},
		},
		"salt row with a short salt": {
			want:  localuser.ErrInvalid,
			store: fixedAgreement{AgreementStore: nil, keyErr: nil, tokenErr: nil, hashErr: nil, hashing: salt(1, localuser.DefaultMemoryKiB)},
		},
		"refused key with a failed append": {
			want: installation.ErrSigningKeyUnknown,
			store: fixedAgreement{
				AgreementStore: nil, keyErr: &installation.UnknownKeysError{Keys: nil}, tokenErr: nil, hashErr: nil, hashing: good,
			},
		},
		"refused token with a failed append": {
			want: installation.ErrTokenMoved,
			store: fixedAgreement{
				AgreementStore: nil, keyErr: nil,
				tokenErr: &installation.MovedTokenError{ID: "bat-a", Position: 1, Recorded: 2}, hashErr: nil, hashing: good,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := agreementServer(
				t,
				tc.store,
				failingServerAudit{},
			).checkAgreement(t.Context()); !errors.Is(
				err,
				tc.want,
			) {
				t.Errorf("checkAgreement = %v, want %v", err, tc.want)
			}

			if err := agreementServer(t, tc.store, nil).checkAgreement(t.Context()); !errors.Is(err, tc.want) {
				t.Errorf("checkAgreement with no audit store = %v, want %v", err, tc.want)
			}
		})
	}
}
