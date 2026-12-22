// Package jobrefusaltest checks that a service refuses each change that a job
// token asks for, before the service does anything else.
package jobrefusaltest

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Changes calls each exported method of service that takes an audit entry, first
// with a job in the entry, and then with a job token as each caller. The method
// must return an error that wraps identity.ErrJobTokenPhase. service is the zero
// value of its type: it has no store and no authorizer, so a method that does
// anything before the check fails the test. A new method that takes an entry
// needs the check, or a place in exempt with its reason.
func Changes(t *testing.T, service any, exempt map[string]string) {
	t.Helper()

	v := reflect.ValueOf(service)
	found := 0

	for i := range v.NumMethod() {
		name := v.Type().Method(i).Name

		m := v.Method(i)
		if !slices.Contains(params(m.Type()), reflect.TypeFor[audit.Entry]()) {
			continue
		}

		if exempt[name] != "" {
			continue
		}

		found++

		for form, args := range calls(t, m.Type()) {
			if err := call(m, args); !errors.Is(err, identity.ErrJobTokenPhase) {
				t.Errorf("%s with the job in the %s = %v, want ErrJobTokenPhase", name, form, err)
			}
		}
	}

	if found == 0 {
		t.Error("the service has no method that takes an audit entry")
	}
}

// params returns the types of the parameters of a method.
func params(m reflect.Type) []reflect.Type {
	out := make([]reflect.Type, 0, m.NumIn())
	for in := range m.Ins() {
		out = append(out, in)
	}

	return out
}

// calls returns the arguments of one call for each place that names the job.
func calls(t *testing.T, m reflect.Type) map[string][]reflect.Value {
	t.Helper()

	entry, caller := zero(t, m), zero(t, m)
	hasCaller := false

	var e audit.Entry

	e.JobID = "job-1"

	var p identity.Principal

	p.Subject, p.Credential = "ada", identity.CredentialJobToken

	for i, in := range params(m) {
		switch in {
		case reflect.TypeFor[audit.Entry]():
			entry[i] = reflect.ValueOf(e)
		case reflect.TypeFor[identity.Principal]():
			caller[i] = reflect.ValueOf(p)
			hasCaller = true
		default:
		}
	}

	out := map[string][]reflect.Value{"entry": entry}
	if hasCaller {
		out["caller"] = caller
	}

	return out
}

// zero returns the zero value of each parameter of m, and the context of the
// test for the first one.
func zero(t *testing.T, m reflect.Type) []reflect.Value {
	t.Helper()

	args := make([]reflect.Value, 0, m.NumIn())
	for _, in := range params(m) {
		args = append(args, reflect.Zero(in))
	}

	args[0] = reflect.ValueOf(t.Context())

	return args
}

// errPanic reports a method that used its missing store.
var errPanic = errors.New("the method did not refuse the job first")

// call calls m and returns its last result, which is an error.
func call(m reflect.Value, args []reflect.Value) (err error) {
	defer func() {
		if recover() != nil {
			err = errPanic
		}
	}()

	out := m.Call(args)
	if refusal, ok := reflect.TypeAssert[error](out[len(out)-1]); ok {
		return refusal
	}

	return nil
}
