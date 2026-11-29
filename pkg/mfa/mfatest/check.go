package mfatest

import (
	"context"
	"errors"
	"fmt"
)

// caseT is the part of testing.T that the cases of Run use. A *testing.T meets
// it. CheckCase passes a recorder, so that a test of the suite can tell that
// a case fails against a store that breaks a rule, with no failed test.
type caseT interface {
	Helper()
	Context() context.Context
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

var (
	// ErrCaseFailed is the error of CheckCase for a case that fails.
	ErrCaseFailed = errors.New("conformance case failed")
	// ErrUnknownCase is the error of CheckCase for a name that is not a case.
	ErrUnknownCase = errors.New("not a conformance case")
)

// stop is the panic value that ends a case at its first failure.
type stop struct{}

// recorder records the first failure of a case.
type recorder struct {
	msg string
}

func (r *recorder) Helper() {}

func (r *recorder) Context() context.Context { return context.Background() }

func (r *recorder) Fatal(args ...any) { r.Fatalf("%s", fmt.Sprint(args...)) }

func (r *recorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)

	panic(stop{})
}

// CheckCase runs the case named name of Run against s and returns its first
// failure, wrapped in ErrCaseFailed, or nil when it passes. It returns
// ErrUnknownCase for a name that is not a case.
func CheckCase(s Store, name string) error {
	for _, c := range storeCases() {
		if c.name == name {
			return runRecorded(c, s)
		}
	}

	return fmt.Errorf("%w: %q", ErrUnknownCase, name)
}

// runRecorded runs the case c and turns its first failure into an error.
func runRecorded(c storeCase, s Store) (err error) {
	r := &recorder{msg: ""}

	defer func() {
		v := recover()
		if v == nil {
			return
		}

		if _, ok := v.(stop); !ok {
			panic(v)
		}

		err = fmt.Errorf("%w: %s", ErrCaseFailed, r.msg)
	}()

	c.test(r, s)

	return nil
}
