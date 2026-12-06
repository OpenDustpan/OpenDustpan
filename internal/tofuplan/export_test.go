//nolint:testpackage // The usual file for the hooks that the black-box tests need.
package tofuplan

// ResolveForTest sends a reference straight to the resolver, so that a test
// can check the resolver without the checks of Decode. It reports whether the
// reference is unresolved.
func ResolveForTest(reference string) (string, bool) {
	address, state := resolveReference(reference)

	return address, state == referenceUnresolved
}
