package forge_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// sharedForge is a Forge that the service may give to several callers.
type sharedForge struct {
	forge.Forge

	key      string
	stale    atomic.Bool
	checks   atomic.Int64
	checkErr error
}

func (f *sharedForge) Stale() bool { return f.stale.Load() }

func (f *sharedForge) Capabilities() forge.Capabilities { return nil }

func (f *sharedForge) Check(context.Context) (forge.Account, error) {
	f.checks.Add(1)

	return noAccount(), f.checkErr
}

// sharedRig is a rig whose adapter makes sharedForges. Each one has an address
// of its own, so a test compares two answers of Open with ==.
type sharedRig struct {
	*rig

	checkErr error
}

func newSharedRig(t *testing.T) *sharedRig {
	t.Helper()

	r := &sharedRig{rig: newRig(t), checkErr: nil}
	r.opener.forge = func(call openCall) forge.Forge {
		return &sharedForge{
			Forge:    nil,
			key:      string(call.Cred.Secret),
			stale:    atomic.Bool{},
			checks:   atomic.Int64{},
			checkErr: r.checkErr,
		}
	}

	return r
}

func (r *sharedRig) open(t *testing.T, ns namespace.Name, id string) *sharedForge {
	t.Helper()

	f, err := r.svc.Open(t.Context(), callerEntry(), ns, id)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	s, ok := f.(*sharedForge)
	if !ok {
		t.Fatalf("Open gave %T", f)
	}

	return s
}

// change edits the stored connection as another server does: this service
// does not see the write.
func (m *memStore) change(id string, edit func(c *forge.ConnectionRecord)) {
	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.conns[id]
	edit(&c)
	m.conns[id] = c
}

func (m *memStore) changeAssignment(id string, edit func(a *forge.Assignment)) {
	m.mu.Lock()
	defer m.mu.Unlock()

	a := m.assignments[id]
	edit(&a)
	m.assignments[id] = a
}

func TestOpenReturnsTheSameForgeAgain(t *testing.T) {
	t.Parallel()

	r := newSharedRig(t)
	conn := ready(t, r.rig)
	first := r.open(t, "acme", conn.Record.ID)
	opens := r.sealer.opens

	if second := r.open(t, "acme", conn.Record.ID); second != first {
		t.Fatal("the second Open made a new Forge")
	}

	if r.sealer.opens != opens+1 {
		t.Fatal("the second Open did not unseal the key")
	}
}

// TestOpenMakesANewForgeAfterAChange changes one thing that a Forge was made
// from, in the store and not through the service.
func TestOpenMakesANewForgeAfterAChange(t *testing.T) {
	t.Parallel()

	registration := func(edit func(reg *forge.Registration)) func(*testing.T, *sharedRig, string) {
		return func(t *testing.T, r *sharedRig, _ string) {
			t.Helper()

			reg := r.registration(t)
			edit(&reg)
			r.store.setRegistration(reg)
		}
	}
	connection := func(edit func(c *forge.ConnectionRecord)) func(*testing.T, *sharedRig, string) {
		return func(_ *testing.T, r *sharedRig, id string) { r.store.change(id, edit) }
	}
	assignment := func(edit func(a *forge.Assignment)) func(*testing.T, *sharedRig, string) {
		return func(_ *testing.T, r *sharedRig, _ string) { r.store.changeAssignment("101", edit) }
	}

	for name, change := range map[string]func(*testing.T, *sharedRig, string){
		"nothing but a stale Forge":  nil,
		"the version":                connection(func(c *forge.ConnectionRecord) { c.Version++ }),
		"the push state":             connection(func(c *forge.ConnectionRecord) { c.Push = !c.Push }),
		"the time of the connection": connection(func(c *forge.ConnectionRecord) { c.UpdatedAt = c.UpdatedAt.Add(time.Second) }),
		"the version of the assignment": assignment(func(a *forge.Assignment) {
			a.Version++
		}),
		"an assignment that was made again": assignment(func(a *forge.Assignment) {
			a.CreatedAt, a.UpdatedAt = a.CreatedAt.Add(time.Second), a.UpdatedAt.Add(time.Second)
		}),
		"the installation": func(t *testing.T, r *sharedRig, id string) {
			t.Helper()
			r.assign(t, "102", "acme")
			r.store.change(id, func(c *forge.ConnectionRecord) { c.InstallationID = "102" })
		},
		"the version of the registration": registration(func(reg *forge.Registration) { reg.Version++ }),
		"the key set":                     registration(func(reg *forge.Registration) { reg.KeySetID = "other" }),
		"the time of the key": registration(func(reg *forge.Registration) {
			reg.KeyCreatedAt = reg.KeyCreatedAt.Add(time.Second)
		}),
		"the sealed key": registration(func(reg *forge.Registration) {
			reg.SealedKey = append(slices.Clone(reg.SealedKey), 'x')
		}),
		"the address and its digest": registration(func(reg *forge.Registration) {
			old := reg.AddressDigest
			reg.BaseURL = "https://ghe.example.com/api/v3"
			reg.AddressDigest = reg.Digest()
			reg.SealedKey = []byte("sealed:" + reg.AddressDigest + ":" + string(reg.SealedKey[len("sealed:"+old+":"):]))
		}),
		"the app ID and its digest": registration(func(reg *forge.Registration) {
			old := reg.AddressDigest
			reg.AppID = "999"
			reg.AddressDigest = reg.Digest()
			reg.SealedKey = []byte("sealed:" + reg.AddressDigest + ":" + string(reg.SealedKey[len("sealed:"+old+":"):]))
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newSharedRig(t)
			id := ready(t, r.rig).Record.ID
			first := r.open(t, "acme", id)

			if change == nil {
				first.stale.Store(true)
			} else {
				change(t, r, id)
			}

			second := r.open(t, "acme", id)
			if second == first {
				t.Fatal("Open returned the Forge from before the change")
			}

			if r.open(t, "acme", id) != second {
				t.Fatal("Open did not keep the new Forge")
			}
		})
	}
}

// TestARotatedKeyMakesANewForge rotates the key through the service.
func TestARotatedKeyMakesANewForge(t *testing.T) {
	t.Parallel()

	r := newSharedRig(t)
	id := ready(t, r.rig).Record.ID
	first := r.open(t, "acme", id)

	in := registrationInput()
	in.PrivateKey = []byte("rotated-key")

	if _, err := r.svc.PutRegistration(t.Context(), callerEntry(), forge.KindGitHub, in, 0); err != nil {
		t.Fatalf("rotate the key: %v", err)
	}

	second := r.open(t, "acme", id)
	if second == first || second.key != "rotated-key" {
		t.Fatal("Open after the rotation returned a Forge with the old key")
	}
}

// TestAnAssignmentRemovedBetweenTwoOpens removes the assignment after an Open.
// The next Open refuses. When the operator gives the installation again, Open
// makes a new Forge, although the clock did not move.
func TestAnAssignmentRemovedBetweenTwoOpens(t *testing.T) {
	t.Parallel()

	r := newSharedRig(t)
	id := ready(t, r.rig).Record.ID
	first := r.open(t, "acme", id)

	if err := r.svc.UnassignInstallation(t.Context(), callerEntry(), "101", 0); err != nil {
		t.Fatalf("unassign: %v", err)
	}

	if _, err := r.svc.Open(t.Context(), callerEntry(), "acme", id); !errors.Is(err, forge.ErrInstallationNotAssigned) {
		t.Fatalf("Open with no assignment = %v, want ErrInstallationNotAssigned", err)
	}

	r.assign(t, "101", "acme")

	if r.open(t, "acme", id) == first {
		t.Fatal("Open returned the Forge from before the assignment was removed")
	}
}

// TestOpenRefusesAKeptConnection stops a connection that has a kept Forge. Each
// check of Open refuses it.
func TestOpenRefusesAKeptConnection(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		stop func(r *sharedRig, id string)
		want error
	}{
		"deleted by another server": {
			func(r *sharedRig, id string) {
				r.store.mu.Lock()
				defer r.store.mu.Unlock()
				delete(r.store.conns, id)
			}, forge.ErrConnectionNotFound,
		},
		"moved to another namespace": {
			func(r *sharedRig, _ string) {
				r.store.changeAssignment("101", func(a *forge.Assignment) { a.Namespace = "beta" })
			}, forge.ErrInstallationNotAssigned,
		},
		"the registration is gone": {
			func(r *sharedRig, _ string) { r.store.reg = nil }, forge.ErrNoRegistration,
		},
		"the address changed": {
			func(r *sharedRig, _ string) { r.store.reg.BaseURL = "https://ghe.example.com/api/v3" },
			forge.ErrAddressChanged,
		},
		"the key service fails": {
			func(r *sharedRig, _ string) { r.sealer.openErr = errBoom }, forge.ErrKeyNotOpened,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newSharedRig(t)
			id := ready(t, r.rig).Record.ID
			r.open(t, "acme", id)
			tt.stop(r, id)

			if _, err := r.svc.Open(t.Context(), callerEntry(), "acme", id); !errors.Is(err, tt.want) {
				t.Fatalf("Open = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestTwoNamespacesNeverShareAForge gives one connection ID to a connection of
// each of two namespaces, as a hostile writer of the database can.
func TestTwoNamespacesNeverShareAForge(t *testing.T) {
	t.Parallel()

	r := newSharedRig(t)
	acme := ready(t, r.rig).Record
	r.assign(t, "202", "beta")
	beta := r.connect(t, "beta", "202").Record

	if r.open(t, "acme", acme.ID) == r.open(t, "beta", beta.ID) {
		t.Fatal("two connections share a Forge")
	}

	first := r.open(t, "acme", acme.ID)

	// The record and its assignment move to beta, and keep each other value.
	r.store.change(acme.ID, func(c *forge.ConnectionRecord) { c.Namespace = "beta" })
	r.store.changeAssignment("101", func(a *forge.Assignment) { a.Namespace = "beta" })

	if r.open(t, "beta", acme.ID) == first {
		t.Fatal("beta got the Forge of acme")
	}
}

// TestAKeptForgeHasALargestAge opens a connection just before and at the
// largest age, and after the clock went back.
func TestAKeptForgeHasALargestAge(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		move time.Duration
		same bool
	}{
		"49 minutes":       {49 * time.Minute, true},
		"50 minutes":       {50 * time.Minute, false},
		"a clock set back": {-time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newSharedRig(t)
			id := ready(t, r.rig).Record.ID
			first := r.open(t, "acme", id)
			r.advance(tt.move)

			if got := r.open(t, "acme", id) == first; got != tt.same {
				t.Fatalf("the same Forge = %v, want %v", got, tt.same)
			}
		})
	}
}

// TestTheNumberOfKeptForgesIsBounded opens one connection more than the
// service keeps. The oldest goes, and the others stay.
func TestTheNumberOfKeptForgesIsBounded(t *testing.T) {
	t.Parallel()

	const most = 1000

	r := newSharedRig(t)
	r.register(t)

	ids := make([]string, 0, most+1)
	forges := make([]*sharedForge, 0, most+1)

	for i := range most + 1 {
		installation := strconv.Itoa(1000 + i)
		r.assign(t, installation, "acme")
		id := r.connect(t, "acme", installation).Record.ID
		r.advance(time.Millisecond)

		ids, forges = append(ids, id), append(forges, r.open(t, "acme", id))
	}

	if r.open(t, "acme", ids[1]) != forges[1] || r.open(t, "acme", ids[most]) != forges[most] {
		t.Fatal("a Forge that is not the oldest was dropped")
	}

	if r.open(t, "acme", ids[0]) == forges[0] {
		t.Fatal("the service keeps more Forges than its bound")
	}
}

// TestAnOpenDuringAnotherOpenSharesOneForge runs a second Open while the adapter
// makes the Forge of the first. Both return the Forge that was kept first.
func TestAnOpenDuringAnotherOpenSharesOneForge(t *testing.T) {
	t.Parallel()

	r := newSharedRig(t)
	id := ready(t, r.rig).Record.ID
	makeForge := r.opener.forge

	var inner *sharedForge

	r.opener.forge = func(call openCall) forge.Forge {
		r.opener.forge = makeForge
		inner = r.open(t, "acme", id)

		return makeForge(call)
	}

	if outer := r.open(t, "acme", id); inner == nil || outer != inner {
		t.Fatal("two Opens at the same time got two Forges")
	}
}

// TestParallelOpensShareOneForge opens one connection from many goroutines.
func TestParallelOpensShareOneForge(t *testing.T) {
	t.Parallel()

	r := newSharedRig(t)
	id := ready(t, r.rig).Record.ID

	const callers = 32

	got := make([]forge.Forge, callers)
	start := make(chan struct{})

	var wg sync.WaitGroup

	for i := range callers {
		wg.Go(func() {
			<-start

			f, err := r.svc.Open(t.Context(), callerEntry(), "acme", id)
			if err != nil {
				t.Errorf("open: %v", err)
			}

			got[i] = f
		})
	}

	close(start)
	wg.Wait()

	for i := range got {
		if got[i] != got[0] {
			t.Fatal("two parallel Opens got two Forges")
		}
	}
}

// TestCheckUsesAForgeOfItsOwn checks that Check tests the credential with a new
// Forge, keeps none, and that a refused credential drops the kept one.
func TestCheckUsesAForgeOfItsOwn(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err  error
		same bool
	}{
		"accepted":    {nil, true},
		"no answer":   {forge.Unavailable(0, "no answer"), true},
		"not allowed": {forge.ErrAuth, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newSharedRig(t)
			id := ready(t, r.rig).Record.ID
			first := r.open(t, "acme", id)
			made := len(r.opener.calls())
			r.checkErr = tt.err

			if _, err := r.svc.Check(t.Context(), callerEntry(), "acme", id); !errors.Is(err, tt.err) {
				t.Fatalf("Check = %v, want %v", err, tt.err)
			}

			if len(r.opener.calls()) != made+1 || first.checks.Load() != 0 {
				t.Fatal("Check used the Forge that Open kept")
			}

			after := r.open(t, "acme", id)
			if (after == first) != tt.same || after.checks.Load() != 0 {
				t.Fatalf("the same Forge after Check = %v, want %v and never the one of Check", after == first, tt.same)
			}
		})
	}
}

// TestAForgeWithNoStaleMethodServesOneOpen checks that the service shares only
// a Forge whose adapter allows it.
func TestAForgeWithNoStaleMethodServesOneOpen(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	id := ready(t, r).Record.ID
	before := len(r.opener.calls())

	for range 2 {
		if _, err := r.svc.Open(t.Context(), callerEntry(), "acme", id); err != nil {
			t.Fatal(err)
		}
	}

	if got := len(r.opener.calls()); got != before+2 {
		t.Fatalf("the adapter opened %d times, want 2", got-before)
	}
}
