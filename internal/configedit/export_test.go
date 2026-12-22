package configedit //nolint:testpackage // The last check is unexported, so the exporter must stay in that package.

// Verify runs the check that Apply makes on its own result, for a result that
// a test gives.
func Verify(f Format, before, after []byte, keys map[string][]byte) error {
	ed, edits, err := parseEdits(f, keys)
	if err != nil {
		return err
	}

	return ed.verify(before, after, edits)
}
