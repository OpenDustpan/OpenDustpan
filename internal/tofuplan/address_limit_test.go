package tofuplan_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/tofuplan"
)

// longText is the size of the hostile text of one address: 256 KiB.
const longText = 256 << 10

// instanceList returns count instances with a number key, as JSON.
func instanceList(count int) string {
	items := make([]string, 0, count)
	for i := range count {
		items = append(items, fmt.Sprintf(`{"index_key": %d}`, i))
	}

	return strings.Join(items, ",")
}

// TestDecodeRefusesAHostileAddress sends an address or a name that is too
// long, hidden or not text, at each entry point of the decoder. Each plan must
// fail with ErrPlanFormat, and none may be accepted.
func TestDecodeRefusesAHostileAddress(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", longText)
	tooLong := strings.Repeat("a", 513)
	half := strings.Repeat("a", 300)

	cases := []struct {
		name string
		plan string
	}{
		{
			"a prior state address of 256 KiB with 5000 instances",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [
			{"address": "` + long + `", "instances": [` + instanceList(5000) + `]}]}}}}`,
		},
		{
			"a prior state address of 513 bytes",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [
			{"address": "` + tooLong + `", "instances": []}]}}}}`,
		},
		{
			"a prior state address with a hidden character",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [
			{"address": "aws_instance.a\u202eb", "instances": []}]}}}}`,
		},
		{
			"a prior state address with two dots",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [
			{"address": "aws_instance..a", "instances": []}]}}}}`,
		},
		{
			"a child module address of 256 KiB",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [],
			"child_modules": [{"address": "module.` + long + `", "resources": []}]}}}}`,
		},
		{
			"a child module and a resource that are too long together",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [],
			"child_modules": [{"address": "module.` + half + `", "resources": [
			{"address": "aws_instance.` + half + `", "instances": []}]}]}}}}`,
		},
		{
			"an instance key of 256 KiB",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [
			{"address": "aws_instance.a", "instances": [{"index_key": "` + long + `"}]}]}}}}`,
		},
		{
			"an address and an instance key that are too long together",
			`{"format_version": "1.0", "prior_state": {"values": {"root_module": {"resources": [
			{"address": "aws_instance.` + half + `", "instances": [{"index_key": "` + half + `"}]}]}}}}`,
		},
		{"a resource change address of 256 KiB", `{"format_version": "1.0", "resource_changes": [
			{"address": "` + long + `", "mode": "managed", "change": {"actions": ["update"]}}]}`},
		{"a drifted resource address of 256 KiB", `{"format_version": "1.0", "resource_drift": [
			{"address": "` + long + `", "mode": "managed", "change": {"actions": ["update"]}}]}`},
		{
			"a configuration resource address of 256 KiB",
			`{"format_version": "1.0", "configuration": {"root_module": {"resources": [
			{"address": "` + long + `"}]}}}`,
		},
		{"a module call name of 256 KiB", `{"format_version": "1.0", "configuration": {"root_module": {"module_calls": {
			"` + long + `": {"module": {}}}}}}`},
		{
			"a module call name and a resource that are too long together",
			`{"format_version": "1.0", "configuration": {"root_module": {"module_calls": {
			"` + half + `": {"module": {"resources": [{"address": "aws_instance.` + half + `"}]}}}}}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := tofuplan.Decode(strings.NewReader(tc.plan), tofuplan.MaxPlanBytes)
			if !errors.Is(err, tofuplan.ErrPlanFormat) {
				t.Fatalf("Decode() error = %v, want ErrPlanFormat", err)
			}
		})
	}
}
