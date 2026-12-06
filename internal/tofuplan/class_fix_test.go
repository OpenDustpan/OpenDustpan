package tofuplan_test

import (
	"errors"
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
