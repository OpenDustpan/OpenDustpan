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
	actionStart = "start"
	actionRun   = "run"
	actionPass  = "pass"
	actionFail  = "fail"
	actionSkip  = "skip"
)

// testEvent is one event of go test -json. The JSON decoder ignores the case
// of a key, so the tags also match the capitalized keys of the stream.
type testEvent struct {
	Action  string   `json:"action"`
	Package string   `json:"package"`
	Test    string   `json:"test"`
	Elapsed *float64 `json:"elapsed"`
}

// faultRun is the state of one stream.
type faultRun struct {
	// tests holds the last event of each top-level test.
	tests map[string]testEvent
	// packages holds the result of each package. It is empty until the package
	// ends.
	packages map[string]string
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

	// testFailed holds the packages with a failed test.
	testFailed := map[string]bool{}

	for _, name := range slices.Sorted(maps.Keys(run.tests)) {
		last := run.tests[name]

		switch last.Action {
		case actionPass:
			ms = append(ms, faultFigure("faults.test."+name, unitSeconds, last.Elapsed),
				faultFigure("faults.failed."+name, unitTests, new(0.0)))
		case actionFail:
			testFailed[last.Package] = true
			ms = append(ms, faultFigure("faults.failed."+name, unitTests, new(1.0)))
		case actionSkip:
		default:
			return nil, fmt.Errorf("fault tests: %s has no result: %w", name, ErrIncomplete)
		}
	}

	if err := run.checkPackages(testFailed); err != nil {
		return nil, err
	}

	if len(ms) == 0 {
		return nil, fmt.Errorf("fault tests: %w", ErrNoMeasurement)
	}

	return ms, nil
}

// checkPackages refuses a package with no result, and a failed package with no
// failed test.
func (f *faultRun) checkPackages(testFailed map[string]bool) error {
	for _, name := range slices.Sorted(maps.Keys(f.packages)) {
		result := f.packages[name]

		switch {
		case result == "":
			return fmt.Errorf("fault tests: the package %q has no result: %w", name, ErrIncomplete)
		case result == actionFail && !testFailed[name]:
			return fmt.Errorf(
				"fault tests: the package %q failed and none of its tests failed: %w",
				name,
				ErrIncomplete,
			)
		default:
		}
	}

	return nil
}

func faultFigure(name, unit string, v *float64) Measurement {
	return Measurement{Name: name, Unit: unit, Scope: scopeFaults, P50: nil, P95: nil, Max: v}
}

func readFaultRun(r io.Reader) (faultRun, error) {
	run := faultRun{tests: map[string]testEvent{}, packages: map[string]string{}}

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
	known := slices.Contains([]string{actionStart, actionRun, actionPass, actionFail, actionSkip}, ev.Action)
	if !known || strings.Contains(ev.Test, "/") {
		return nil
	}

	if ev.Test == "" {
		return f.addPackage(ev)
	}

	// A test makes its package known, so a package cannot end without a result.
	if _, ok := f.packages[ev.Package]; !ok {
		f.packages[ev.Package] = ""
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

// addPackage takes the start or the result of a package.
func (f *faultRun) addPackage(ev testEvent) error {
	// A second result could hide the failure of the first one.
	if f.packages[ev.Package] != "" {
		return fmt.Errorf("fault tests: package %q: %w", ev.Package, ErrDuplicate)
	}

	f.packages[ev.Package] = ""
	if ev.Action != actionStart {
		f.packages[ev.Package] = ev.Action
	}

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
