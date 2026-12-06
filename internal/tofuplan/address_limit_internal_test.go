// These tests are internal: each one sends hostile text straight to one entry
// point of the builder, as if the checks of the other entry points did not
// exist.

package tofuplan

import (
	"errors"
	"strings"
	"testing"
)

// hostileAddresses returns text that no address check may accept.
func hostileAddresses() map[string]any {
	return map[string]any{
		"not text":      42,
		"empty":         "",
		"513 bytes":     strings.Repeat("a", maxAddressLength+1),
		"256 KiB":       strings.Repeat("a", 256<<10),
		"hidden":        "aws_instance.a\u202eb",
		"two dots":      "aws_instance..a",
		"not valid utf": "aws_instance.\xff",
	}
}

// addressEntries lists the places where the decoder reads one address, each
// as a function that sends one value there.
func addressEntries() map[string]func(b *planBuilder, bad any) error {
	return map[string]func(b *planBuilder, bad any) error{
		"registerPriorModule": func(b *planBuilder, bad any) error {
			return b.registerPriorModule("", map[string]any{
				"resources": []any{map[string]any{"address": bad, "instances": []any{}}},
			})
		},
		"stateModuleChildren": func(b *planBuilder, bad any) error {
			_, err := b.stateModuleChildren("", map[string]any{
				"child_modules": []any{map[string]any{"address": bad}},
			})

			return err
		},
		"addStateResourceEdges": func(b *planBuilder, bad any) error {
			return b.addStateResourceEdges("", map[string]any{
				"address": bad, "dependencies": []any{}, "depends_on": []any{},
			})
		},
		"registerChange": func(b *planBuilder, bad any) error {
			return b.registerChange(map[string]any{"address": bad, "mode": "managed"})
		},
		"registerDrift": func(b *planBuilder, bad any) error {
			return b.registerDrift([]any{map[string]any{"address": bad}})
		},
		"registerConfigurationResources": func(b *planBuilder, bad any) error {
			return b.registerConfigurationResources("", map[string]any{
				"resources": []any{map[string]any{"address": bad}},
			})
		},
		"applyConfigurationResource": func(b *planBuilder, bad any) error {
			return b.applyConfigurationResource("", map[string]any{"address": bad})
		},
	}
}

// TestEachEntryPointRefusesAHostileAddress sends each hostile text to each
// place where the decoder reads an address or a module name.
func TestEachEntryPointRefusesAHostileAddress(t *testing.T) {
	t.Parallel()

	entries := addressEntries()

	for entry, send := range entries {
		for name, bad := range hostileAddresses() {
			t.Run(entry+"/"+name, func(t *testing.T) {
				t.Parallel()

				if err := send(newPlanBuilder(), bad); !errors.Is(err, ErrPlanFormat) {
					t.Fatalf("error = %v, want ErrPlanFormat", err)
				}
			})
		}
	}
}

// TestEachEntryPointRefusesAHostileModuleName sends each hostile text as the
// name of a module call to the two places that read one.
func TestEachEntryPointRefusesAHostileModuleName(t *testing.T) {
	t.Parallel()

	entries := map[string]func(b *planBuilder, calls map[string]any) error{
		"registerConfigurationCalls": func(b *planBuilder, calls map[string]any) error {
			return b.registerConfigurationCalls("", calls)
		},
		"applyModuleCalls": func(b *planBuilder, calls map[string]any) error {
			return b.applyModuleCalls("", calls)
		},
	}

	for entry, send := range entries {
		for name, bad := range hostileAddresses() {
			text, isText := bad.(string)
			if !isText {
				continue
			}

			t.Run(entry+"/"+name, func(t *testing.T) {
				t.Parallel()

				calls := map[string]any{text: map[string]any{"module": map[string]any{}}}
				if err := send(newPlanBuilder(), calls); !errors.Is(err, ErrPlanFormat) {
					t.Fatalf("error = %v, want ErrPlanFormat", err)
				}
			})
		}
	}
}

// TestEachEntryPointRefusesAJoinThatIsTooLong sends a prefix and an address
// that are each valid and together longer than maxAddressLength.
func TestEachEntryPointRefusesAJoinThatIsTooLong(t *testing.T) {
	t.Parallel()

	prefix := "module." + strings.Repeat("m", 300)
	address := "aws_instance." + strings.Repeat("a", 300)

	entries := map[string]func(b *planBuilder) error{
		"registerPriorModule": func(b *planBuilder) error {
			return b.registerPriorModule(prefix, map[string]any{
				"resources": []any{map[string]any{"address": address, "instances": []any{}}},
			})
		},
		"stateModuleChildren": func(b *planBuilder) error {
			_, err := b.stateModuleChildren(prefix, map[string]any{
				"child_modules": []any{map[string]any{"address": address}},
			})

			return err
		},
		"addStateResourceEdges": func(b *planBuilder) error {
			return b.addStateResourceEdges(prefix, map[string]any{
				"address": address, "dependencies": []any{}, "depends_on": []any{},
			})
		},
		"registerConfigurationResources": func(b *planBuilder) error {
			return b.registerConfigurationResources(prefix, map[string]any{
				"resources": []any{map[string]any{"address": address}},
			})
		},
		"applyConfigurationResource": func(b *planBuilder) error {
			return b.applyConfigurationResource(prefix, map[string]any{"address": address})
		},
		"registerConfigurationCalls": func(b *planBuilder) error {
			return b.registerConfigurationCalls(prefix, map[string]any{
				strings.Repeat("n", 300): map[string]any{"module": map[string]any{}},
			})
		},
		"applyModuleCalls": func(b *planBuilder) error {
			return b.applyModuleCalls(prefix, map[string]any{
				strings.Repeat("n", 300): map[string]any{"module": map[string]any{}},
			})
		},
	}

	for entry, send := range entries {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()

			if err := send(newPlanBuilder()); !errors.Is(err, ErrPlanFormat) {
				t.Fatalf("error = %v, want ErrPlanFormat", err)
			}
		})
	}
}

// TestInstanceKeyJoinIsChecked sends a key that is too long alone, and a key
// that is too long only together with the address.
func TestInstanceKeyJoinIsChecked(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("k", maxAddressLength+1)

	if _, err := instanceKeySuffix(long); !errors.Is(err, errInstanceKey) {
		t.Fatalf("instanceKeySuffix(long) error = %v, want errInstanceKey", err)
	}

	b := newPlanBuilder()

	if joined, ok := b.joinInstanceKey(strings.Repeat("a", 400), strings.Repeat("k", 200)); ok {
		t.Fatalf("joinInstanceKey() = %d bytes, want a refusal", len(joined))
	}

	if joined, ok := b.joinInstanceKey("aws_instance.a", `["k"]`); !ok || joined != `aws_instance.a["k"]` {
		t.Fatalf("joinInstanceKey() = %q, %v, want the joined address", joined, ok)
	}

	resource := map[string]any{"instances": []any{map[string]any{"index_key": strings.Repeat("k", 200)}}}

	err := b.registerPriorInstances("aws_instance."+strings.Repeat("a", 300), resource)
	if !errors.Is(err, ErrPlanFormat) {
		t.Fatalf("registerPriorInstances() error = %v, want ErrPlanFormat", err)
	}
}

// TestReferenceJoinIsChecked sends a reference that is valid alone and too
// long with its module prefix. joinAddress refuses the join, and the
// reference stays unresolved with no edge. The check in applyReference is a
// second layer: closureTargets would also find no target for a join that is
// too long, so only the row of joinAddress fails when the join check goes.
func TestReferenceJoinIsChecked(t *testing.T) {
	t.Parallel()

	b := largeBuilder("aws_instance.b")
	prefix := "module." + strings.Repeat("m", 300)
	reference := "aws_instance." + strings.Repeat("a", 300)

	if joined, ok := b.joinAddress(prefix, reference); ok || joined != "" {
		t.Fatalf("joinAddress() = %.20q, %v, want an empty text and false: the join is too long", joined, ok)
	}

	if !b.applyReference(prefix, []string{"aws_instance.b[0]"}, reference) {
		t.Fatal("applyReference() = false, want true: the joined address is too long")
	}

	if len(b.edges) != 0 {
		t.Fatalf("edges = %d, want 0", len(b.edges))
	}
}

// TestAddressBytesAreCharged proves that a long but valid address costs more
// of the work budget than a short one, and that enough long addresses spend
// the budget.
func TestAddressBytesAreCharged(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	if _, ok := b.addressText("aws_instance.a"); !ok || b.work != 1 {
		t.Fatalf("a short address: ok = %v, work = %d, want true and 1", ok, b.work)
	}

	b = newPlanBuilder()
	full := "aws_instance." + strings.Repeat("a", maxAddressLength-len("aws_instance."))

	if _, ok := b.addressText(full); !ok || b.work != 1+maxAddressLength/addressBytesPerUnit {
		t.Fatalf("a full address: ok = %v, work = %d, want true and %d",
			ok, b.work, 1+maxAddressLength/addressBytesPerUnit)
	}

	b = newPlanBuilder()

	for range maxWork {
		b.addressText(full)

		if b.workLimit {
			break
		}
	}

	if !b.workLimit {
		t.Fatalf("workLimit = false after %d full addresses, want true", maxWork)
	}
}

// TestModuleNameBytesAreCharged proves that the bytes of a module name cost
// work.
func TestModuleNameBytesAreCharged(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()
	name := strings.Repeat("n", maxAddressLength-len(moduleCallPrefix))

	if _, ok := b.moduleCallAddress("", name); !ok {
		t.Fatal("moduleCallAddress() = false, want true")
	}

	if want := 1 + len(name)/addressBytesPerUnit; b.work != want {
		t.Fatalf("work = %d, want %d", b.work, want)
	}
}

// TestInstanceKeyBytesAreCharged proves that the bytes of an instance address
// cost work.
func TestInstanceKeyBytesAreCharged(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()
	key := `["` + strings.Repeat("k", 400) + `"]`

	if _, ok := b.joinInstanceKey("aws_instance.a", key); !ok {
		t.Fatal("joinInstanceKey() = false, want true")
	}

	if want := 1 + (len("aws_instance.a")+len(key))/addressBytesPerUnit; b.work != want {
		t.Fatalf("work = %d, want %d", b.work, want)
	}
}

// TestInstancesAreIndexed proves that the decoder looks up the instances of an
// address in a map: each address has its own entry, so no lookup scans the
// instances.
func TestInstancesAreIndexed(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	const count = 8000

	for i := range count {
		b.addInstance("aws_instance.a" + strings.Repeat("x", i%5) + "[" + strings.Repeat("1", 1+i/5%50) + "]")
	}

	if len(b.instances) != 5 {
		t.Fatalf("instances = %d keys, want 5: one key for each resource", len(b.instances))
	}

	if got := len(b.instancesOf("aws_instance.a")); got == 0 {
		t.Fatal("instancesOf() = 0 instances, want some")
	}
}

// TestEachEntryPointChargesTheBytesOfAnAddress proves that each place that
// reads an address charges its bytes: a long valid address costs more work
// than a short one.
func TestEachEntryPointChargesTheBytesOfAnAddress(t *testing.T) {
	t.Parallel()

	long := "aws_instance." + strings.Repeat("a", maxAddressLength-len("aws_instance."))

	for entry, send := range addressEntries() {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()

			short := newPlanBuilder()
			big := newPlanBuilder()

			// A refusal after the read is fine: only the work counts here.
			if err := send(short, "aws_instance.a"); err != nil && !errors.Is(err, ErrPlanFormat) {
				t.Fatalf("short address: error = %v", err)
			}

			if err := send(big, long); err != nil && !errors.Is(err, ErrPlanFormat) {
				t.Fatalf("long address: error = %v", err)
			}

			if big.work-short.work < maxAddressLength/addressBytesPerUnit {
				t.Fatalf("work = %d for a long address and %d for a short one, want a gap of at least %d",
					big.work, short.work, maxAddressLength/addressBytesPerUnit)
			}
		})
	}
}
