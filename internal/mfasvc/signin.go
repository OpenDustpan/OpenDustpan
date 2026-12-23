package mfasvc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/turngate"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrBusy reports an end of a sign-in that found no free place in time. The
// service checked nothing and wrote no audit entry, so the caller can send the
// same response again.
var ErrBusy = errors.New("mfasvc: no place for the check of the response was free")

// ErrNotRecorded reports a refused end of a sign-in with no audit entry of its
// own. The caller must record it through a limiter, which writes one entry for
// many refusals. Without this rule, a caller who has not signed in writes one
// entry with each request.
var ErrNotRecorded = errors.New("mfasvc: the refusal has no audit entry of its own")

// The numbers of the lanes. The settings API shows them.
const (
	// LaneWait is the longest time that the end of a sign-in waits for its
	// places.
	LaneWait = 5 * time.Second
	// BreakGlassPlaces is the count of places for the checks of the passkeys of
	// break-glass accounts.
	BreakGlassPlaces = 1
	// LookupsPerAddress is the count of lookups of a passkey that one address
	// has at the same time.
	LookupsPerAddress = 8
	// Lookups is the count of lookups of a passkey at the same time for all
	// addresses together, so that a flood leaves connections of the store free.
	Lookups = 16
	// WaitingPerAddress is the count of ends of one address that the server holds
	// at the same time.
	WaitingPerAddress = 1000
	// Waiting is the count of ends that the server holds at the same time for all
	// addresses together. It bounds the memory of a flood from many addresses: one
	// end that waits takes 60 to 80 KB, so all of them take about 300 MB. Request
	// headers at their limit add up to 64 KB for each end.
	Waiting = 4000
	// coresPerPlace is the count of CPU cores for each common place.
	coresPerPlace = 2
)

// Lanes holds the places for the work of the ends of passkey sign-ins. A caller
// who has not signed in can fill the lookups of its address and the common
// lane, and then each end waits its turn. It cannot fill the lane of the
// break-glass accounts, because it does not know a credential ID of one. For the
// same reason it cannot fill the queue of a break-glass passkey.
type Lanes struct {
	waiting      *turngate.Cap
	lookups      *turngate.Gate
	common       *turngate.Gate
	breakGlass   *turngate.Gate
	commonPlaces int
}

// NewLanes returns the lanes of a server with the count cores of CPU cores.
func NewLanes(cores int) *Lanes {
	places := max(1, cores/coresPerPlace)

	return &Lanes{
		waiting:      turngate.NewCap(WaitingPerAddress, Waiting),
		lookups:      turngate.New(Lookups, LookupsPerAddress),
		common:       turngate.New(places, turngate.NoLimit),
		breakGlass:   turngate.New(BreakGlassPlaces, turngate.NoLimit),
		commonPlaces: places,
	}
}

// CommonPlaces returns the count of the places of the common lane.
func (l *Lanes) CommonPlaces() int {
	return l.commonPlaces
}

// Lanes returns the lanes of the service.
func (s *Service) Lanes() *Lanes {
	return s.lanes
}

// of returns the lane of the passkey k.
func (l *Lanes) of(k *signInKey) *turngate.Gate {
	if k.breakGlass {
		return l.breakGlass
	}

	return l.common
}

// SignInEnd is the end of a passkey sign-in.
type SignInEnd struct {
	// Spend uses one unit of the failure budget of the address of the caller.
	// It returns false when the budget is spent. The service calls it one time
	// for each response that fails a check, and never for an outage. A nil Spend
	// is a spent budget.
	Spend func(ctx context.Context) bool
	// Response is the response of the authenticator.
	Response []byte
	// Start is the challenge of BeginSignIn that the caller opened from the
	// sealed cookie of the browser.
	Start signinchallenge.Claims
}

// FinishSignIn ends the sign-in ceremony of end. The checks of FinishAssertion
// apply, against the challenge of the start. After a good response the service
// writes a replay record, so of any number of ends of one start exactly one
// passes, on every server of the installation. A refused response writes no
// such record. When the record cannot be written, the error is
// mfa.ErrUnavailable and the sign-in fails.
//
// The lookup of the passkey and the signature check wait for their turns. The
// error is ErrBusy at once when too many ends wait already. It is ErrBusy too
// when no place is free before LaneWait ends or the client goes away. A passkey
// that does not exist gets a check against a decoy key, so that the answer does
// not tell whether a credential ID exists.
//
// A refusal writes its own audit entry only while end.Spend returns true. The
// error of each other refusal, and of an outage, wraps ErrNotRecorded.
//
// It also returns the user verification that the relying party saw, so that
// the sign-in service can check it again. The person of the passkey is the
// person of the user handle of the response. Before it makes a session, the
// caller checks that the principal exists and is not disabled.
func (s *Service) FinishSignIn(ctx context.Context, a Actor, end *SignInEnd) (SignedIn, error) {
	var none SignedIn

	// A client that goes away stops its wait, so that no queue holds it.
	wait, stopWait := context.WithTimeout(ctx, LaneWait)
	defer stopWait()

	// It cannot turn a failed check into an outage: a failed check counts for
	// the address, and an outage does not.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), LaneWait+finishTimeout)
	defer cancel()

	key, got, err := finishCeremony(ctx, s, &finishInput{
		response: end.Response, bind: Binding{PersonID: "", PendingID: ""}, actor: a, kind: mfa.CeremonySignIn,
		signIn: &signInInput{start: &end.Start, spend: end.Spend, wait: wait},
	})
	if err != nil {
		return none, err
	}

	return SignedIn{Passkey: key, UserVerified: got.UserVerified}, nil
}

// signInInput is the part of finishInput that only a sign-in has: its
// challenge, the budget of its address, and the context of its waits.
type signInInput struct {
	start *signinchallenge.Claims
	spend func(ctx context.Context) bool
	//nolint:containedctx // The wait and the work of one call end at different times.
	wait context.Context
}

// signInKey is the passkey that a response of a sign-in names. refused is the
// refusal that the lookup found, or nil. The service makes it after the
// signature check, so that both take the same work.
type signInKey struct {
	refused    *ceremonyRefusal
	key        mfa.Passkey
	known      bool
	breakGlass bool
}

// ceremonyRefusal is a refusal that the service did not record yet.
type ceremonyRefusal struct {
	err    error
	object string
	cause  string
}

// checkSignIn runs the checks of the end of a sign-in up to the signature. It
// sets seen to the passkey of the response when it exists.
func checkSignIn(
	ctx context.Context, s *Service, in *finishInput, seen *mfa.Passkey,
) (mfa.Passkey, mfa.Assertion, error) {
	var (
		none mfa.Passkey
		zero mfa.Assertion
	)

	h, c, err := s.matchSignIn(in.signIn.start, in.response)
	if err != nil {
		return none, zero, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err: err, object: unknownObject, cause: "no open ceremony",
		})
	}

	if !bound(in.kind, c, in.actor, in.bind) {
		return none, zero, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err: mfa.ErrWrongPerson, object: unknownObject, cause: "ceremony of another kind, person or session",
		})
	}

	source := authgate.SourceKey(in.actor.Entry.SourceIP)

	//nolint:contextcheck // The wait ends with the client, and the read after it does not.
	turn, err := s.enterQueue(in.signIn.wait, h.CredentialID, source)
	if err != nil {
		return none, zero, err
	}
	defer turn.done()

	found, err := s.lookUp(ctx, in, h)

	turn.lookedUp()

	if err != nil {
		return none, zero, err
	}

	if found.known {
		*seen = found.key
	}

	//nolint:contextcheck // The wait ends with the client, and the checks after it do not.
	leave, err := s.lanes.of(&found).Enter(in.signIn.wait, source)
	if err != nil {
		// Nothing was checked, so nothing failed for the account.
		*seen = none

		return none, zero, fmt.Errorf("%w: %w", ErrBusy, err)
	}
	defer leave()

	checked := found.key
	if found.refused != nil {
		checked = s.decoyFor(h)
	}

	owner := mfa.Person{ID: checked.PersonID, Name: checked.PersonID, DisplayName: ""}
	got, err := s.rp.VerifyAssertion(in.kind, owner, checked, h.Challenge, in.response)

	leave()

	switch {
	case found.refused != nil:
		// The decoy only takes the time of a check. Its result means nothing.
		return none, zero, s.refuseCeremony(ctx, in, found.refused)
	case err != nil:
		return none, zero, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err: err, object: Object(found.key.ID), cause: "response failed a check",
		})
	}

	return found.key, got, nil
}

// queueTurn is the turn of one end of a sign-in for its lookup. lookedUp ends
// the lookup, and done ends the turn. Each can run more than one time.
type queueTurn struct {
	lookedUp func()
	done     func()
}

// enterQueue waits for the turn of an end that names the credential ID id. An end
// with a known break-glass passkey has the queue of that passkey, so no flood of
// other ends is in front of it. Each other end has the common queue. A known
// passkey with a full queue takes the common queue too, so its hint never makes
// a sign-in worse. The error is ErrBusy.
func (s *Service) enterQueue(wait context.Context, id []byte, source string) (queueTurn, error) {
	var none queueTurn

	if own := s.glass.queueOf(id); own != nil {
		if end, ok := own.waiting.Take(source); ok {
			leave, err := own.place.Enter(wait, source)
			if err != nil {
				end()

				return none, fmt.Errorf("%w: %w", ErrBusy, err)
			}

			return queueTurn{
				lookedUp: func() {},
				done: func() {
					leave()
					end()
				},
			}, nil
		}
	}

	end, ok := s.lanes.waiting.Take(source)
	if !ok {
		return none, fmt.Errorf("%w: too many ends wait", ErrBusy)
	}

	leave, err := s.lanes.lookups.Enter(wait, source)
	if err != nil {
		end()

		return none, fmt.Errorf("%w: %w", ErrBusy, err)
	}

	return queueTurn{
		lookedUp: leave,
		done: func() {
			leave()
			end()
		},
	}, nil
}

// lookUp reads the passkey that the response names and the account of its
// person. The error is the refusal of an outage.
func (s *Service) lookUp(ctx context.Context, in *finishInput, h mfa.ResponseHead) (signInKey, error) {
	var (
		empty signInKey
		found signInKey
		none  mfa.Challenge
	)

	var err error

	found.key, err = s.store.PasskeyByCredentialID(ctx, h.CredentialID)

	switch {
	case err == nil:
		found.known = true
	case errors.Is(err, mfa.ErrNotFound):
		found.key.PersonID = decoyID
		found.refused = &ceremonyRefusal{err: err, object: unknownObject, cause: "unknown passkey"}
	default:
		return empty, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err: err, object: unknownObject, cause: "passkey cannot be read",
		})
	}

	// This read runs for an unknown passkey too, so that both take the same
	// work. No principal has the decoy ID.
	p, err := s.principals.GetPrincipal(ctx, found.key.PersonID)
	if err != nil && !errors.Is(err, principal.ErrNotFound) {
		return empty, s.refuseCeremony(ctx, in, &ceremonyRefusal{
			err:    fmt.Errorf("%w: read the person of the passkey: %w", mfa.ErrUnavailable, err),
			object: unknownObject, cause: "person of the passkey cannot be read",
		})
	}

	if !found.known {
		return found, nil
	}

	found.breakGlass = err == nil && p.BreakGlass

	if ownErr := owns(in.kind, none, h, found.key); ownErr != nil {
		found.refused = &ceremonyRefusal{
			err: ownErr, object: Object(found.key.ID), cause: "passkey of another person",
		}
	} else if !found.key.SuspendedAt.IsZero() {
		// Defense in depth: the store refuses the use of a suspended passkey in
		// the transaction of the use. This check stays so that the relying party
		// never accepts a response of a suspended passkey.
		found.refused = &ceremonyRefusal{
			err: mfa.ErrSuspended, object: Object(found.key.ID), cause: "passkey is suspended",
		}
	}

	return found, nil
}

// refuseCeremony records the refusal r of the end of a ceremony and returns its
// error. The refusal of a sign-in has an entry of its own only while the budget
// of the address has a unit for it, and an outage never does.
func (s *Service) refuseCeremony(ctx context.Context, in *finishInput, r *ceremonyRefusal) error {
	if in.signIn != nil {
		if errors.Is(r.err, mfa.ErrUnavailable) || !in.signIn.spendOne(ctx) {
			return fmt.Errorf("%w: %s: %w", ErrNotRecorded, r.cause, r.err)
		}
	}

	return s.refuse(ctx, in.actor.Entry, on(ActionCeremonyRefused, r.object), r.cause, r.err)
}

// spendOne uses one unit of the budget of the address. It returns false when
// the budget is spent.
func (in *signInInput) spendOne(ctx context.Context) bool {
	return in.spend != nil && in.spend(ctx)
}

// decoyID is the person of a passkey that does not exist. No principal ID has
// this form.
const decoyID = "passkey:unknown-person"

// decoyFor returns a passkey that fits the head h of a response in everything
// but its key, so that the relying party gets to the check of the signature.
func (s *Service) decoyFor(h mfa.ResponseHead) mfa.Passkey {
	return mfa.Passkey{
		CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: decoyID,
		PersonID: string(h.UserHandle), Name: "", CredentialID: h.CredentialID, PublicKey: s.decoy, Transports: nil,
		AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
}

// newDecoyKey returns the public key of a new ECDSA P-256 key, the most usual
// kind of a passkey, in the COSE form of the stored passkeys. The private key
// is dropped, so no response passes a check against it.
func newDecoyKey() ([]byte, error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the decoy key: %w", err)
	}

	// The point is 0x04, X and Y.
	point, err := private.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("encode the decoy key: %w", err)
	}

	const coordinate = 32

	x, y := point[1:1+coordinate], point[1+coordinate:]

	// A CBOR map with five members: kty 2 (EC2), alg -7 (ES256), crv 1 (P-256),
	// and x and y as strings of 32 bytes.
	return slices.Concat(
		[]byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, coordinate}, x,
		[]byte{0x22, 0x58, coordinate}, y,
	), nil
}

// defaultLanes returns the lanes for the CPU cores that the process can use.
func defaultLanes() *Lanes {
	return NewLanes(runtime.GOMAXPROCS(0))
}
