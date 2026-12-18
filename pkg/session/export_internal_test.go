package session

// PurposeTestOnly is a second purpose of the same parent, for the tests
// only, so that the tests of another purpose run with one real purpose.
//
//nolint:gochecknoglobals // A declared purpose of the tests.
var PurposeTestOnly = Purpose{label: "opendustpan test-only v1"}

// PurposeBadLabel is a purpose whose label is outside the form, so that a
// test reaches the check of the form alone.
//
//nolint:gochecknoglobals // A declared purpose of the tests.
var PurposeBadLabel = Purpose{label: "OpenDustpan Bad Label"}
