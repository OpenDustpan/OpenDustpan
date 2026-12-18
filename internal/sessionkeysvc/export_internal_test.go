package sessionkeysvc

// PurposeTestOnly returns a second purpose of the same parent, for the tests
// only, so that the tests of another purpose run with one real purpose.
func PurposeTestOnly() Purpose {
	return Purpose{label: "opendustpan test-only v1"}
}

// PurposeBadLabel returns a purpose whose label is outside the form, so that
// a test reaches the check of the form alone.
func PurposeBadLabel() Purpose {
	return Purpose{label: "OpenDustpan Bad Label"}
}
