package session

// PurposeTestOnly is a second purpose of the same parent, for the tests
// only, so that the tests of another purpose run with one real purpose.
//
//nolint:gochecknoglobals // A declared purpose of the tests.
var PurposeTestOnly = Purpose{label: "opendustpan test-only v1"}
