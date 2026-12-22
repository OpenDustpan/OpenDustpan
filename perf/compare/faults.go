package compare

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// ErrIncomplete means that a suite stopped before its end, or that the fault
// tests failed outside a test, for example on a build error or a time limit.
// It is an infrastructure failure and not a regression.
var ErrIncomplete = errors.New("the test run is not complete")

// testNameRE is the allowlist for the name of a top-level test. It is the only
// text of a report that goes into a measurement name.
var testNameRE = regexp.MustCompile(`^Test[A-Za-z0-9_]{0,99}$`)

// Actions of the test2json stream.
const (
	actionRun  = "run"
	actionPass = "pass"
	actionFail = "fail"
	actionSkip = "skip"
)

// testEvent is one event of go test -json. The JSON decoder ignores the case
// of a key, so the tags also match the capitalized keys of the stream.
type testEvent struct {
	Action  string   `json:"action"`
	Test    string   `json:"test"`
	Elapsed *float64 `json:"elapsed"`
}

// faultRun is the state of one stream.
type faultRun struct {
	// tests holds the last event of each top-level test.
	tests map[string]testEvent
	// ended and failed are the result of the package.
	ended, failed bool
}

// ExtractFaults turns the test2json output of the fault tests into two
// measurements for each top-level test: whether it failed, and the elapsed
// seconds if it passed. A skipped test gives none.
func ExtractFaults(r io.Reader) ([]Measurement, error) {
	run, err := readFaultRun(r)
	if err != nil {
		return nil, err
	}

	var ms []Measurement

	testFailed := false

	for _, name := range slices.Sorted(maps.Keys(run.tests)) {
		last := run.tests[name]

		switch last.Action {
		case actionPass:
			ms = append(ms, faultFigure("faults.test."+name, unitSeconds, last.Elapsed),
				faultFigure("faults.failed."+name, unitTests, new(0.0)))
		case actionFail:
			testFailed = true
			ms = append(ms, faultFigure("faults.failed."+name, unitTests, new(1.0)))
		case actionSkip:
		default:
			return nil, fmt.Errorf("fault tests: %s has no result: %w", name, ErrIncomplete)
		}
	}

	switch {
	case run.failed && !testFailed:
		return nil, fmt.Errorf("fault tests: the package failed and no test failed: %w", ErrIncomplete)
	case len(ms) == 0:
		return nil, fmt.Errorf("fault tests: %w", ErrNoMeasurement)
	case !run.ended:
		return nil, fmt.Errorf("fault tests: the package has no result: %w", ErrIncomplete)
	default:
		return ms, nil
	}
}

func faultFigure(name, unit string, v *float64) Measurement {
	return Measurement{Name: name, Unit: unit, Scope: scopeFaults, P50: nil, P95: nil, Max: v}
}

func readFaultRun(r io.Reader) (faultRun, error) {
	run := faultRun{tests: map[string]testEvent{}, ended: false, failed: false}

	data, err := readInput(r)
	if err != nil {
		return run, fmt.Errorf("fault tests: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(data))

	for {
		var ev testEvent

		err := dec.Decode(&ev)
		if errors.Is(err, io.EOF) {
			return run, nil
		}

		if err != nil {
			return run, fmt.Errorf("decode fault test output: %w", err)
		}

		if err := run.add(ev); err != nil {
			return run, err
		}
	}
}

// add takes one event into the state. A subtest belongs to its top-level test.
func (f *faultRun) add(ev testEvent) error {
	known := slices.Contains([]string{actionRun, actionPass, actionFail, actionSkip}, ev.Action)
	if !known || strings.Contains(ev.Test, "/") {
		return nil
	}

	if ev.Test == "" {
		f.ended = true
		f.failed = f.failed || ev.Action == actionFail

		return nil
	}

	if err := checkEvent(ev); err != nil {
		return err
	}

	// A second run of a test could hide the failure of the first one.
	if earlier, ok := f.tests[ev.Test]; ok && earlier.Action != actionRun {
		return fmt.Errorf("fault tests: %s: %w", ev.Test, ErrDuplicate)
	}

	f.tests[ev.Test] = ev

	return nil
}

// checkEvent checks the parts of an event that go into a measurement.
func checkEvent(ev testEvent) error {
	switch {
	case !testNameRE.MatchString(ev.Test):
		return fmt.Errorf("fault tests: test %q: %w", ev.Test, ErrInvalidName)
	case ev.Action != actionPass:
		return nil
	case ev.Elapsed == nil:
		return fmt.Errorf("fault tests: %s: elapsed: %w", ev.Test, ErrMissingField)
	case !validFigure(*ev.Elapsed, 0):
		return fmt.Errorf("fault tests: %s: elapsed: %w", ev.Test, ErrInvalidFigure)
	default:
		return nil
	}
}
