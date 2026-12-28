package argon2id_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/localuser/argon2id"
)

func TestHashWithSalt(t *testing.T) {
	t.Parallel()

	params := localuser.DefaultHashParams()

	budget, err := argon2id.NewBudget(localuser.MinHashMemoryBudgetKiB)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}

	hasher, err := argon2id.New(budget)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	hash := func(password string, salt []byte, p localuser.HashParams) (localuser.PasswordHash, error) {
		return hasher.HashWithSalt(t.Context(), password, salt, p)
	}
	salt, other := bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{2}, 16)

	first, err := hash("secret", salt, params)
	if err != nil {
		t.Fatalf("HashWithSalt: %v", err)
	}

	if again, againErr := hash("secret", salt, params); againErr != nil || again != first {
		t.Errorf("the same input gives %q and %q, %v", first, again, againErr)
	}

	if moved, otherErr := hash("secret", other, params); otherErr != nil || moved == first {
		t.Errorf("another salt gives the same hash, %v", otherErr)
	}

	huge := params
	huge.MemoryKiB = 1 << 31

	for name, tc := range map[string]struct {
		want     error
		password string
		salt     []byte
		params   localuser.HashParams
	}{
		"short salt":       {want: localuser.ErrInvalid, password: "secret", salt: salt[:15], params: params},
		"no salt":          {want: localuser.ErrInvalid, password: "secret", salt: nil, params: params},
		"unbounded memory": {want: localuser.ErrInvalid, password: "secret", salt: salt, params: huge},
		"oversized secret": {want: localuser.ErrPasswordTooLong, password: strings.Repeat("x", 1025), salt: salt, params: params},
	} {
		if got, hashErr := hash(tc.password, tc.salt, tc.params); got != "" || !errors.Is(hashErr, tc.want) {
			t.Errorf("%s: %q, %v, want %v", name, got, hashErr, tc.want)
		}
	}
}
