package mfatest

import (
	"context"
	"errors"
	"fmt"
)

// T is the part of testing.T that the cases of Run use. A *testing.T meets
// it. CheckCase passes a recorder, so that a test of the suite can tell that
// a case fails against a store that breaks a rule, with no failed test.
type T interface {
	Helper()
	Context() context.Context
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// stop is the panic value that ends a case at its first failure.
type stop struct{}

// recorder records the first failure of a case.
type recorder struct {
	ctx context.Context
	msg string
}

func (r *recorder) Helper() {}

func (r *recorder) Context() context.Context { return r.ctx }

func (r *recorder) Fatal(args ...any) { r.Fatalf("%s", fmt.Sprint(args...)) }

func (r *recorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)

	panic(stop{})
}

// CheckCase runs the case named name of Run against s and returns its first
// failure, or nil when it passes. A name that is not a case is an error.
func CheckCase(ctx context.Context, s Store, name string) (err error) {
	for _, c := range storeCases() {
		if c.name != name {
			continue
		}

		r := &recorder{ctx: ctx, msg: ""}

		defer func() {
			if v := recover(); v != nil {
				if _, ok := v.(stop); !ok {
					panic(v)
				}

				err = errors.New(r.msg)
			}
		}()

		c.test(r, s)

		return nil
	}

	return fmt.Errorf("%q is not a case", name)
}
