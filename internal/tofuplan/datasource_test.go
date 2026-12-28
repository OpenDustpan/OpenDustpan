package tofuplan_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/tofuplan"
)

// managedOnly is a plan of one managed resource, in the form of tofu show
// -json.
const managedOnly = `{"format_version":"1.2",
"prior_state":{"format_version":"1.0","values":{"root_module":{
  "resources":[{"address":"aws_instance.a","mode":"managed"}]}}},
"resource_changes":[{"address":"aws_instance.a","mode":"managed","change":{"actions":["update"]}}],
"configuration":{"root_module":{
  "resources":[{"address":"aws_instance.a","mode":"managed"}],
  "module_calls":{"net":{"module":{"resources":[{"address":"aws_vpc.v","mode":"managed"}]}}}}}}`

func TestReadsDataSource(t *testing.T) {
	t.Parallel()

	const data = `{"address":"data.aws_ami.web","mode":"data"}`

	const config = `"configuration":{"root_module":{}}`

	cases := map[string]struct {
		plan string
		want bool
	}{
		"managed resources only": {managedOnly, false},
		"an empty configuration": {`{"format_version":"1.2",` + config + `}`, false},
		"the root module": {
			`{"format_version":"1.2","configuration":{"root_module":{"resources":[` + data + `]}}}`, true,
		},
		"a nested module": {
			`{"format_version":"1.2","configuration":{"root_module":{"module_calls":{"a":{"module":` +
				`{"module_calls":{"b":{"module":{"resources":[` + data + `]}}}}}}}}}`, true,
		},
		"the prior state": {
			`{"format_version":"1.2",` + config +
				`,"prior_state":{"values":{"root_module":{"resources":[` + data + `]}}}}`, true,
		},
		"a child module of the prior state": {
			`{"format_version":"1.2",` + config +
				`,"prior_state":{"values":{"root_module":{"child_modules":[{"resources":[` + data + `]}]}}}}`, true,
		},
		"a read during the apply": {
			`{"format_version":"1.2",` + config + `,"resource_changes":[` + data + `]}`, true,
		},
		"the planned values": {
			`{"format_version":"1.2",` + config + `,"planned_values":{"root_module":{"resources":[` + data + `]}}}`,
			true,
		},
		"a deferred change": {
			`{"format_version":"1.2",` + config + `,"deferred_changes":[{"resource_change":` + data + `}]}`, true,
		},
		"a plan with no error": {`{"format_version":"1.2","errored":false,` + config + `}`, false},
		"the drift":            {`{"format_version":"1.2",` + config + `,"resource_drift":[` + data + `]}`, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := tofuplan.ReadsDataSource(strings.NewReader(tc.plan), tofuplan.MaxPlanBytes)
			if err != nil || got != tc.want {
				t.Fatalf("ReadsDataSource = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

// TestReadsDataSourceHostile sends plans that prove nothing. Each one is an
// error, never "no data source".
func TestReadsDataSourceHostile(t *testing.T) {
	t.Parallel()

	const (
		config = `"configuration":{"root_module":{}}`
		levels = 100
	)

	deepConfig := strings.Repeat(
		`{"module_calls":{"m":{"module":`,
		levels,
	) + `{"variables":{}}` + strings.Repeat(
		`}}}`,
		levels,
	)
	deepState := strings.Repeat(`{"child_modules":[`, levels) + `{}` + strings.Repeat(`]}`, levels)

	cases := map[string]struct {
		plan string
		want error
	}{
		"empty":                 {``, tofuplan.ErrPlanFormat},
		"not JSON":              {`plan`, tofuplan.ErrPlanFormat},
		"null":                  {`null`, tofuplan.ErrPlanFormat},
		"cut off":               {managedOnly[:len(managedOnly)-1], tofuplan.ErrPlanFormat},
		"an unknown format":     {`{"format_version":"9.0",` + config + `}`, tofuplan.ErrPlanFormat},
		"no configuration":      {`{"format_version":"1.2"}`, tofuplan.ErrPlanFormat},
		"a null configuration":  {`{"format_version":"1.2","configuration":null}`, tofuplan.ErrPlanFormat},
		"no root module":        {`{"format_version":"1.2","configuration":{}}`, tofuplan.ErrPlanFormat},
		"a repeated member":     {`{"format_version":"1.2",` + config + `,` + config + `}`, tofuplan.ErrPlanFormat},
		"a prior state as text": {`{"format_version":"1.2",` + config + `,"prior_state":"x"}`, tofuplan.ErrPlanFormat},
		"changes as an object": {
			`{"format_version":"1.2",` + config + `,"resource_changes":{}}`,
			tofuplan.ErrPlanFormat,
		},
		"a drift entry as text": {
			`{"format_version":"1.2",` + config + `,"resource_drift":["x"]}`,
			tofuplan.ErrPlanFormat,
		},
		"a resource with no mode": {
			`{"format_version":"1.2","configuration":{"root_module":{"resources":[{"address":"a.b"}]}}}`,
			tofuplan.ErrPlanFormat,
		},
		"an alias of the mode": {
			`{"format_version":"1.2","configuration":{"root_module":{"resources":[{"mode":"DATA"}]}}}`,
			tofuplan.ErrPlanFormat,
		},
		"an ephemeral resource": {
			`{"format_version":"1.2","configuration":{"root_module":{"resources":[{"mode":"ephemeral"}]}}}`,
			tofuplan.ErrPlanFormat,
		},
		"module calls as a list": {
			`{"format_version":"1.2","configuration":{"root_module":{"module_calls":[]}}}`, tofuplan.ErrPlanFormat,
		},
		"a module call as text": {
			`{"format_version":"1.2","configuration":{"root_module":{"module_calls":{"m":"x"}}}}`,
			tofuplan.ErrPlanFormat,
		},
		"a module call with no module": {
			`{"format_version":"1.2","configuration":{"root_module":{"module_calls":{"m":{}}}}}`,
			tofuplan.ErrPlanFormat,
		},
		"a module call with an empty module": {
			`{"format_version":"1.2","configuration":{"root_module":{"module_calls":{"m":{"module":{}}}}}}`,
			tofuplan.ErrPlanFormat,
		},
		"a plan that ended with an error": {
			`{"format_version":"1.2","errored":true,` + config + `}`, tofuplan.ErrPlanFormat,
		},
		"an error mark as text": {
			`{"format_version":"1.2","errored":"false",` + config + `}`, tofuplan.ErrPlanFormat,
		},
		"planned values as text": {
			`{"format_version":"1.2",` + config + `,"planned_values":"x"}`, tofuplan.ErrPlanFormat,
		},
		"a planned root module as text": {
			`{"format_version":"1.2",` + config + `,"planned_values":{"root_module":"x"}}`, tofuplan.ErrPlanFormat,
		},
		"deferred changes as text": {
			`{"format_version":"1.2",` + config + `,"deferred_changes":"x"}`, tofuplan.ErrPlanFormat,
		},
		"a deferred change as text": {
			`{"format_version":"1.2",` + config + `,"deferred_changes":["x"]}`, tofuplan.ErrPlanFormat,
		},
		"child modules as text": {
			`{"format_version":"1.2",` + config + `,"prior_state":{"values":{"root_module":{"child_modules":"x"}}}}`,
			tofuplan.ErrPlanFormat,
		},
		"a child module as text": {
			`{"format_version":"1.2",` + config + `,"prior_state":{"values":{"root_module":{"child_modules":["x"]}}}}`,
			tofuplan.ErrPlanFormat,
		},
		"deep module calls": {
			`{"format_version":"1.2","configuration":{"root_module":` + deepConfig + `}}`, tofuplan.ErrPlanTooLarge,
		},
		"deep child modules": {
			`{"format_version":"1.2",` + config + `,"prior_state":{"values":{"root_module":` + deepState + `}}}`,
			tofuplan.ErrPlanTooLarge,
		},
		// A damaged part is an error, also next to a data source.
		"a data source and a damaged part": {
			`{"format_version":"1.2","configuration":{"root_module":{"resources":[{"mode":"data"}]}},"resource_drift":1}`,
			tofuplan.ErrPlanFormat,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := tofuplan.ReadsDataSource(strings.NewReader(tc.plan), tofuplan.MaxPlanBytes)
			if got || !errors.Is(err, tc.want) {
				t.Fatalf("ReadsDataSource = %v, %v, want an error that matches %v", got, err, tc.want)
			}
		})
	}
}

func TestReadsDataSourceLimit(t *testing.T) {
	t.Parallel()

	_, err := tofuplan.ReadsDataSource(strings.NewReader(managedOnly), int64(len(managedOnly)-1))
	if !errors.Is(err, tofuplan.ErrPlanTooLarge) {
		t.Fatalf("a plan above the limit = %v, want ErrPlanTooLarge", err)
	}
}
