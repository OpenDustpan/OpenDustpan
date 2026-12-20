package providertest_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
	"opendustpan.org/opendustpan/pkg/profile/provider/providertest"
)

// The errors of the fake remote system. Each message holds the marker, so
// the suite sees an adapter that copies the text of the remote system.
var (
	errFakeDenied    = errors.New("denied " + marker)
	errFakeMissing   = errors.New("missing " + marker)
	errFakeDown      = errors.New("down " + marker)
	errFakeTooLarge  = errors.New("too large " + marker)
	errFakeMalformed = errors.New("malformed " + marker)
	errFakeSlotFull  = errors.New("slot full " + marker)
)

// keyRemote is a fake of a remote system that holds keys of one account in
// slots, as an identity service holds two access keys of a user.
type keyRemote struct {
	live       map[string]int
	byRotation map[string]string
	fail       error
	slots      int
	made       int
	mu         sync.Mutex
	slow       bool
}

func newKeyRemote(slots int, slow bool) *keyRemote {
	return &keyRemote{
		live: map[string]int{}, byRotation: map[string]string{}, fail: nil, slots: slots, made: 0,
		mu: sync.Mutex{}, slow: slow,
	}
}

func (k *keyRemote) Accepts(credential provider.Value) bool {
	key := textOf(credential["secret"])

	k.mu.Lock()
	defer k.mu.Unlock()

	_, ok := k.live[key]

	return ok
}

func (k *keyRemote) Made() int {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.made
}

// make sets the key of a rotation in slot. A key that the server made is
// set as given. A second call with one rotation ID gives the first key.
func (k *keyRemote) make(ctx context.Context, id string, slot int, key string) (string, error) {
	if err := k.wait(ctx); err != nil {
		return "", err
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	if k.fail != nil {
		return "", k.fail
	}

	if old, ok := k.byRotation[id]; ok {
		return old, nil
	}

	for _, s := range k.live {
		if k.slots > 0 && s == slot {
			return "", errFakeSlotFull
		}
	}

	if key == "" {
		key = rand.Text()
	}

	k.live[key] = slot
	k.byRotation[id] = key
	k.made++

	return key, nil
}

func (k *keyRemote) remove(ctx context.Context, key string) error {
	if err := k.wait(ctx); err != nil {
		return err
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	if k.fail != nil {
		return k.fail
	}

	if _, ok := k.live[key]; !ok {
		return errFakeMissing
	}

	delete(k.live, key)

	return nil
}

func (k *keyRemote) wait(ctx context.Context) error {
	if !k.slow {
		return nil
	}

	<-ctx.Done()

	return fmt.Errorf("%s: %w", marker, ctx.Err())
}

func (k *keyRemote) breakWith(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.fail = err
}

// keyRotator is the test rotator of the fake. With serverMade, the server
// makes the key, as for the password of a database user.
type keyRotator struct {
	remote     *keyRemote
	name       string
	slots      int
	serverMade bool
}

var accountPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func (k *keyRotator) Adapter() string { return k.name }

func (k *keyRotator) Spec() provider.RotatorSpec {
	var made []string
	if k.serverMade {
		made = []string{"secret"}
	}

	return provider.RotatorSpec{
		Inputs: []provider.Field{
			{Name: "account", Type: provider.TypeString, Description: "The account.", Required: true, Secret: false},
			{
				Name: "managingKey", Type: provider.TypeString, Description: "The key that manages the account.",
				Required: true, Secret: true,
			},
		},
		Targets: []string{"account"},
		Outputs: []provider.Field{
			{Name: "id", Type: provider.TypeString, Description: "The ID of the key.", Required: true, Secret: false},
			{Name: "secret", Type: provider.TypeString, Description: "The key.", Required: true, Secret: true},
		},
		ServerMade: made, Slots: k.slots,
	}
}

func (k *keyRotator) Check(in provider.Value) error {
	spec := k.Spec()
	inputs := provider.Spec{Inputs: spec.Inputs, Outputs: nil, MintsTokens: false}
	if err := provider.CheckInputs(&inputs, in); err != nil {
		return fmt.Errorf("check: %w", err)
	}

	if !accountPattern.MatchString(textOf(in["account"])) {
		return fmt.Errorf("%w: the input account is not an account name", profile.ErrInvalid)
	}

	return nil
}

func (k *keyRotator) Rotate(ctx context.Context, r provider.RotateRequest) (provider.Rotation, error) {
	spec := k.Spec()
	if err := provider.CheckRotateRequest(&spec, &r); err != nil {
		return provider.Rotation{}, fmt.Errorf("rotate: %w", err)
	}

	if err := k.Check(r.Inputs); err != nil {
		return provider.Rotation{}, err
	}

	key := ""
	if k.serverMade {
		key = textOf(r.Credential["secret"])
	}

	key, err := k.remote.make(ctx, r.RotationID, r.Slot, key)
	if err != nil {
		return provider.Rotation{}, remoteError(err)
	}

	account := textOf(r.Inputs["account"])

	return provider.Rotation{
		Credential: provider.Value{
			"id":     {Value: r.RotationID, Secret: false},
			"secret": {Value: key, Secret: true},
		},
		State:    provider.Value{"lastRotation": {Value: r.RotationID, Secret: false}},
		Identity: account,
	}, nil
}

func (k *keyRotator) Retire(ctx context.Context, r provider.RetireRequest) error {
	spec := k.Spec()
	if err := provider.CheckRetireRequest(&spec, &r); err != nil {
		return fmt.Errorf("retire: %w", err)
	}

	err := k.remote.remove(ctx, textOf(r.Credential["secret"]))
	if errors.Is(err, errFakeMissing) {
		return nil
	}

	if err != nil {
		return remoteError(err)
	}

	return nil
}

// textOf returns the text of leaf, or "" for a value that is not a text.
func textOf(leaf provider.Leaf) string {
	if text, ok := leaf.Value.(string); ok {
		return text
	}

	return ""
}

// remoteError maps an error of the fake to a class, with a fixed text.
func remoteError(err error) error {
	switch {
	case errors.Is(err, errFakeDenied):
		return fmt.Errorf("%w: the remote system refused the managing key", provider.ErrRemoteDenied)
	case errors.Is(err, errFakeMissing):
		return fmt.Errorf("%w: the remote system has no such account", provider.ErrRemoteNotFound)
	case errors.Is(err, errFakeTooLarge):
		return fmt.Errorf("%w: the answer is above the limit", provider.ErrTooLarge)
	case errors.Is(err, errFakeMalformed), errors.Is(err, errFakeSlotFull):
		return fmt.Errorf("%w: the remote system refused the request as malformed", profile.ErrInvalid)
	default:
		return fmt.Errorf("%w: the remote system did not answer", provider.ErrUnavailable)
	}
}

func rotatorEnv(name string, slots int, serverMade, slow bool) providertest.RotatorEnv {
	remote := newKeyRemote(slots, slow)

	return providertest.RotatorEnv{
		Rotator: &keyRotator{remote: remote, name: name, slots: slots, serverMade: serverMade},
		Remote:  remote,
		Inputs: provider.Value{
			"account":     {Value: "deployer", Secret: false},
			"managingKey": {Value: marker + "-managing", Secret: true},
		},
		Login: nil, Break: nil, Secrets: []string{marker},
	}
}

func TestRunRotatorConformance(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		slots      int
		serverMade bool
	}{
		{"keys", 2, false},
		{"dbuser", 2, true},
		{"rings", provider.MaxSlots, false},
		{"password", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			errorCase := func(name string, fake, want error) providertest.RotatorErrorCase {
				return providertest.RotatorErrorCase{
					Name: name,
					Want: want,
					Env: func(*testing.T) providertest.RotatorEnv {
						env := rotatorEnv(tc.name, tc.slots, tc.serverMade, false)
						remote, ok := env.Remote.(*keyRemote)
						if !ok {
							t.Fatal("the remote is not the key fake")
						}

						env.Break = func() { remote.breakWith(fake) }

						return env
					},
				}
			}

			providertest.RunRotator(t, &providertest.RotatorHarness{
				Valid: func(*testing.T) providertest.RotatorEnv {
					return rotatorEnv(tc.name, tc.slots, tc.serverMade, false)
				},
				Slow: func(*testing.T) providertest.RotatorEnv {
					return rotatorEnv(tc.name, tc.slots, tc.serverMade, true)
				},
				Refused: []provider.Value{
					{"account": {Value: "Bad Account", Secret: false}, "managingKey": {Value: marker, Secret: true}},
				},
				Errors: []providertest.RotatorErrorCase{
					errorCase("denied", errFakeDenied, provider.ErrRemoteDenied),
					errorCase("missing", errFakeMissing, provider.ErrRemoteNotFound),
					errorCase("down", errFakeDown, provider.ErrUnavailable),
					errorCase("too large", errFakeTooLarge, provider.ErrTooLarge),
					errorCase("malformed", errFakeMalformed, profile.ErrInvalid),
				},
			})
		})
	}
}
