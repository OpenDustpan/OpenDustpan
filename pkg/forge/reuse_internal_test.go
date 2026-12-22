package forge

import (
	"testing"
	"time"
)

// staleless is a Forge that never becomes stale.
type staleless struct{ Forge }

func (staleless) Stale() bool { return false }

// TestEachLayerKeepsTheNamespacesApart takes a kept Forge of acme for beta. The
// key alone stops it, and the origin alone stops it.
func TestEachLayerKeepsTheNamespacesApart(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)

	var acme, beta forgeOrigin

	acme.connection.ID, acme.connection.Namespace = "same-id", "acme"
	beta.connection.ID, beta.connection.Namespace = "same-id", "beta"

	for name, tt := range map[string]struct {
		key  keptKey
		from forgeOrigin
		want bool
	}{
		"acme":                   {keyOf(&acme.connection), acme, true},
		"the key of beta":        {keyOf(&beta.connection), acme, false},
		"the origin of beta":     {keyOf(&acme.connection), beta, false},
		"the connection of beta": {keyOf(&beta.connection), beta, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newKeptForges()
			s.keep(keyOf(&acme.connection), &acme, staleless{Forge: nil}, now)

			if got := s.take(tt.key, &tt.from, now) != nil; got != tt.want {
				t.Fatalf("take gave a Forge = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestKeepRefusesANilPointer keeps an interface that holds a nil pointer. The
// next take would call a method of it.
func TestKeepRefusesANilPointer(t *testing.T) {
	t.Parallel()

	var none *staleless

	var from forgeOrigin

	if newKeptForges().keep(keptKey{namespace: "acme", connection: "id"}, &from, none, time.Time{}) != nil {
		t.Fatal("keep kept a nil pointer")
	}
}
