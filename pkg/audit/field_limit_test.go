package audit_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestEntryValidateLimitsEachTextField sets each text field of an entry, one
// at a time, to one byte over MaxFieldLen, which is the largest limit of a
// field. It walks the fields of the type, so a new text field without a limit
// fails it. The store sets PrevHash and Hash, so a writer cannot.
func TestEntryValidateLimitsEachTextField(t *testing.T) {
	t.Parallel()

	over := strings.Repeat("a", audit.MaxFieldLen+1)
	fields := 0

	for field := range reflect.TypeFor[audit.Entry]().Fields() {
		if field.Type.Kind() != reflect.String || field.Name == "PrevHash" || field.Name == "Hash" {
			continue
		}

		fields++

		t.Run(field.Name, func(t *testing.T) {
			t.Parallel()

			e := testEntry()
			reflect.ValueOf(&e).Elem().FieldByIndex(field.Index).SetString(over)

			if err := e.Validate(); !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("validate %s one byte over the limit: err = %v, want ErrInvalidEntry", field.Name, err)
			}
		})
	}

	if fields == 0 {
		t.Fatal("the entry has no text field, so the test checked nothing")
	}
}

// TestEntryValidateAcceptsTheFieldLimit checks the exact limit.
func TestEntryValidateAcceptsTheFieldLimit(t *testing.T) {
	t.Parallel()

	e := testEntry()
	e.Object = strings.Repeat("a", audit.MaxFieldLen)

	if err := e.Validate(); err != nil {
		t.Fatalf("validate an object at the limit: %v", err)
	}
}
