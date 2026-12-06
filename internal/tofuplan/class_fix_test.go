package tofuplan_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/tofuplan"
)

// listEntries returns the hostile entries of a list of addresses, each as a
// JSON list. The plan of each row holds one such list.
func listEntries() map[string]string {
	return map[string]string{
		"an entry of 513 bytes": `["aws_instance.` + strings.Repeat("a", 500) + `"]`,
		"an entry of 256 KiB":   `["aws_instance.` + strings.Repeat("a", longText) + `"]`,
		"four entries of 256 KiB": `["` + strings.Repeat(
			"a",
			longText,
		) + `","` + strings.Repeat(
			"b",
			longText,
		) + `","` + strings.Repeat(
			"c",
			longText,
		) + `","` + strings.Repeat(
			"d",
			longText,
		) + `"]`,
		"a hidden character":       `["aws_instance.a\u202eb"]`,
		"two dots":                 `["aws_instance..a"]`,
		"an entry that is no text": `[42]`,
		"a space":                  `["aws_instance.a b"]`,
		// The reference grammar accepts these two, and the address grammar
		// refuses them.
		"a colon":              `["a:b"]`,
		"a slash":              `["x/y"]`,
		"a colon after a name": `["aws_instance.a:b"]`,
	}
}

// TestDecodeRefusesAHostileStateDependencyList sends hostile entries to the
// three lists of dependencies of the prior state. Each plan must fail with
// ErrPlanFormat.
func TestDecodeRefusesAHostileStateDependencyList(t *testing.T) {
	t.Parallel()

	places := map[string]string{
		"dependencies of a resource":  `{"address": "aws_instance.a", "dependencies": %s, "instances": []}`,
		"depends_on of a resource":    `{"address": "aws_instance.a", "depends_on": %s, "instances": []}`,
		"dependencies of an instance": `{"address": "aws_instance.a", "instances": [{"index_key": 0, "dependencies": %s}]}`,
	}

	for placeName, template := range places {
		for entryName, entries := range listEntries() {
			t.Run(placeName+" with "+entryName, func(t *testing.T) {
				t.Parallel()

				resource := strings.Replace(template, "%s", entries, 1)
				plan := `{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [` +
					resource + `]}}}}`

				_, err := tofuplan.Decode(strings.NewReader(plan), tofuplan.MaxPlanBytes)
				if !errors.Is(err, tofuplan.ErrPlanFormat) {
					t.Fatalf("Decode() error = %v, want ErrPlanFormat", err)
				}
			})
		}
	}
}

// TestDecodeRefusesAHostileConfigurationList sends hostile entries to each
// list of depends_on of the configuration. The decoder refuses the whole
// document, as it does for the lists of the state.
func TestDecodeRefusesAHostileConfigurationList(t *testing.T) {
	t.Parallel()

	places := map[string]string{
		"a resource":    `"resources": [{"address": "aws_instance.a", "depends_on": %s}]`,
		"a module call": `"module_calls": {"m": {"depends_on": %s, "module": {}}}`,
		"an output":     `"outputs": {"o": {"expression": {}, "depends_on": %s}}`,
	}

	for placeName, template := range places {
		for entryName, entries := range listEntries() {
			t.Run(placeName+" with "+entryName, func(t *testing.T) {
				t.Parallel()

				body := strings.Replace(template, "%s", entries, 1)
				plan := `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.a", "mode": "managed", "change": {"actions": ["delete", "create"]}}],
				"configuration": {"root_module": {` + body + `}}}`

				_, err := tofuplan.Decode(strings.NewReader(plan), tofuplan.MaxPlanBytes)
				if !errors.Is(err, tofuplan.ErrPlanFormat) {
					t.Fatalf("Decode() error = %v, want ErrPlanFormat", err)
				}
			})
		}
	}
}

// TestDecodeRefusesAHostileName sends hostile text to the keys and the names
// that the decoder joins into an address: a provider key, an output name and
// the resource of a relevant attribute.
func TestDecodeRefusesAHostileName(t *testing.T) {
	t.Parallel()

	names := map[string]string{
		"513 bytes":     strings.Repeat("a", 513),
		"256 KiB":       strings.Repeat("a", longText),
		"hidden":        `a\u202eb`,
		"two dots":      "a..b",
		"a space":       "a b",
		"invalid UTF-8": `a�`,
	}

	for name, text := range names {
		plans := map[string]string{
			"a provider key": `{"format_version": "1.0", "configuration": {"provider_config": {"` + text +
				`": {"expressions": {}}}}}`,
			"an output name": `{"format_version": "1.0", "configuration": {"root_module": {"outputs": {"` + text +
				`": {"expression": {}}}}}}`,
			"a relevant attribute": `{"format_version": "1.0", "relevant_attributes": [{"resource": "aws_instance.` +
				text + `"}]}`,
		}

		for placeName, plan := range plans {
			t.Run(placeName+" with "+name, func(t *testing.T) {
				t.Parallel()

				_, err := tofuplan.Decode(strings.NewReader(plan), tofuplan.MaxPlanBytes)
				if !errors.Is(err, tofuplan.ErrPlanFormat) {
					t.Fatalf("Decode() error = %v, want ErrPlanFormat", err)
				}
			})
		}
	}
}

// TestDecodeProviderWithAnUnresolvedReferenceIsNotProvable sends a provider
// whose expression reads a value that the decoder cannot resolve. The plan
// must not be provable, as for a resource.
func TestDecodeProviderWithAnUnresolvedReferenceIsNotProvable(t *testing.T) {
	t.Parallel()

	for _, reference := range []string{"local.y", "module.m.out", "module.m.var.y", "data.aws_x.y.id"} {
		t.Run(reference, func(t *testing.T) {
			t.Parallel()

			plan := `{"format_version": "1.0", "resource_changes": [
			{"address": "aws_instance.a", "mode": "managed", "change": {"actions": ["delete", "create"]}}],
			"configuration": {"provider_config": {"aws": {"expressions": {"region": {"references": ["` +
				reference + `"]}}}}, "root_module": {"resources": []}}}`

			if graph := decodePlan(t, plan); graph.Provable() {
				t.Fatalf("Provable() = true, want false: the provider reads %s", reference)
			}
		})
	}
}

// TestDecodeProviderWithNoReferenceIsProvable is the counterpart of the test
// above: a provider that reads a root variable stays provable, because a root
// variable reads no resource.
func TestDecodeProviderWithNoReferenceIsProvable(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0", "resource_changes": [
	{"address": "aws_instance.a", "mode": "managed", "change": {"actions": ["delete", "create"]}}],
	"configuration": {"provider_config": {"aws": {"expressions": {"region": {"constant_value": "x"},
	"alias": {"references": ["var.y"]}}}},
	"root_module": {"resources": []}}}`

	if graph := decodePlan(t, plan); !graph.Provable() {
		t.Fatal("Provable() = false, want true: the provider has no reference")
	}
}

// moduleProviderPlan builds a plan with a provider of the module "child" that
// reads var.region, and a call of that module with the input that the test
// gives. key and moduleAddress are the key of the provider and its
// module_address.
func moduleProviderPlan(key, moduleAddress, input string) string {
	return `{"format_version": "1.0", "resource_changes": [
	{"address": "aws_instance.a", "mode": "managed", "change": {"actions": ["delete", "create"]}}],
	"configuration": {"provider_config": {"` + key + `": {` + moduleAddress +
		`"expressions": {"region": {"references": ["var.region"]}}}},
	"root_module": {"module_calls": {"child": {"expressions": {"region": ` + input + `}, "module": {}}}}}}`
}

// TestDecodeModuleProviderReadsThroughTheCall sends a provider of a module
// that reads var.region. The call gives the value. Only a literal input keeps
// the plan provable: each other input can read a resource, so the call is
// unresolved.
func TestDecodeModuleProviderReadsThroughTheCall(t *testing.T) {
	t.Parallel()

	inputs := map[string]bool{
		`{"references": ["local.x"]}`:           false,
		`{"references": ["module.other.out"]}`:  false,
		`{"references": ["aws_instance.a.id"]}`: false,
		`{"references": ["data.aws_x.y.id"]}`:   false,
		`{"references": ["var.region"]}`:        true,
		`{"constant_value": "us-east-1"}`:       true,
	}

	places := map[string]string{
		"a key with a module":           `module.child:aws`,
		"a key with a module and alias": `module.child:aws.west`,
	}

	for placeName, key := range places {
		for input, provable := range inputs {
			t.Run(placeName+" with "+input, func(t *testing.T) {
				t.Parallel()

				plan := moduleProviderPlan(key, `"module_address": "module.child", `, input)

				graph := decodePlan(t, plan)
				if got := graph.Provable(); got != provable {
					t.Fatalf("Provable() = %v, want %v", got, provable)
				}
			})
		}
	}
}

// TestDecodeModuleProviderWithoutModuleAddress sends a provider of a module
// whose plan gives only the key. The module comes from the key.
func TestDecodeModuleProviderWithoutModuleAddress(t *testing.T) {
	t.Parallel()

	for input, provable := range map[string]bool{
		`{"references": ["local.x"]}`:     false,
		`{"constant_value": "us-east-1"}`: true,
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			plan := moduleProviderPlan(`module.child:aws`, ``, input)

			graph := decodePlan(t, plan)
			if got := graph.Provable(); got != provable {
				t.Fatalf("Provable() = %v, want %v", got, provable)
			}
		})
	}
}

// TestDecodeModuleProviderThatReadsAResourceDecodes sends a provider of a
// module that reads a resource of that module, with a key that holds a colon.
// The plan must decode, and the plan is not provable.
func TestDecodeModuleProviderThatReadsAResourceDecodes(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0", "resource_changes": [
	{"address": "module.child.aws_instance.a", "mode": "managed", "change": {"actions": ["delete", "create"]}}],
	"configuration": {"provider_config": {"module.child:aws": {"module_address": "module.child",
	"expressions": {"region": {"references": ["aws_instance.a.id"]}}}},
	"root_module": {"module_calls": {"child": {"module": {"resources": [{"address": "aws_instance.a"}]}}}}}}`

	graph := decodePlan(t, plan)
	if graph.Provable() {
		t.Fatal("Provable() = true, want false: the provider reads a resource")
	}
}

// TestDecodeModuleProviderKeyWithoutModuleReadsAtModuleAddress sends a
// provider with the key "aws" and the module_address "module.child". The
// module comes from module_address, so the provider reads the resource of the
// module and not a resource of the root module.
func TestDecodeModuleProviderKeyWithoutModuleReadsAtModuleAddress(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0", "resource_changes": [
	{"address": "module.child.aws_instance.a", "mode": "managed", "change": {"actions": ["delete", "create"]}},
	{"address": "aws_instance.a", "mode": "managed", "change": {"actions": ["no-op"]}}],
	"configuration": {"provider_config": {"aws": {"module_address": "module.child",
	"expressions": {"region": {"references": ["aws_instance.a.id"]}}}},
	"root_module": {"module_calls": {"child": {"module": {"resources": [
	{"address": "aws_instance.a"}]}}}}}}`

	graph := decodePlan(t, plan)

	if !slices.Contains(graph.Reads(), "module.child.aws_instance.a") {
		t.Fatalf("Reads() = %v, want the resource of the module", graph.Reads())
	}

	if slices.Contains(graph.Reads(), "aws_instance.a") {
		t.Fatalf("Reads() = %v, want no read of the root resource", graph.Reads())
	}
}

// TestDecodeRefusesAHostileProviderModule sends a module that is not valid,
// or that does not match the key, to the provider configuration.
func TestDecodeRefusesAHostileProviderModule(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"a key with a module that is no module": `{"provider_config": {"aws_instance.a:aws": {"expressions": {}}}}`,
		"a key with an empty module":            `{"provider_config": {":aws": {"expressions": {}}}}`,
		"a key with a hidden module":            `{"provider_config": {"module.a\u202eb:aws": {"expressions": {}}}}`,
		"a key with two colons":                 `{"provider_config": {"module.a:aws:b": {"expressions": {}}}}`,
		"a key with a long module": `{"provider_config": {"module.` + strings.Repeat(
			"a",
			600,
		) + `:aws": {"expressions": {}}}}`,
		"a module_address that is no module": `{"provider_config": {"aws": {"module_address": "aws_instance.a", "expressions": {}}}}`,
		"a module_address that is no text":   `{"provider_config": {"aws": {"module_address": 42, "expressions": {}}}}`,
		"a module_address with two dots":     `{"provider_config": {"aws": {"module_address": "module..a", "expressions": {}}}}`,
		"a module_address of 256 KiB": `{"provider_config": {"aws": {"module_address": "module.` + strings.Repeat(
			"a",
			longText,
		) + `", "expressions": {}}}}`,
		"a module_address that differs": `{"provider_config": {"module.a:aws": {"module_address": "module.b", "expressions": {}}}}`,
	}

	for name, configuration := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plan := `{"format_version": "1.0", "configuration": ` + configuration + `}`

			_, err := tofuplan.Decode(strings.NewReader(plan), tofuplan.MaxPlanBytes)
			if !errors.Is(err, tofuplan.ErrPlanFormat) {
				t.Fatalf("Decode() error = %v, want ErrPlanFormat", err)
			}
		})
	}
}
