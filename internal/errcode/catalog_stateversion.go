package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// StateVersionWholeUnitLocked reports a refused upload.
	StateVersionWholeUnitLocked = "state-version.whole-unit-locked"
	// StateVersionInstanceConflict reports a refused upload.
	StateVersionInstanceConflict = "state-version.instance-conflict"
	// StateVersionBaseSuperseded reports a refused upload.
	StateVersionBaseSuperseded = "state-version.base-superseded"
	// StateVersionBusy means that the server has no room for the body of a state version now. The caller tries again
	// after the Retry-After time.
	StateVersionBusy = "state-version.busy"
	// StateVersionBudgetTooSmall means that the body of the state version can never fit the body budget of the server.
	StateVersionBudgetTooSmall = "state-version.budget-too-small"
	// StateVersionNotFound means that the state version does not exist or is not finalized.
	StateVersionNotFound = "state-version.not-found"
	// StateVersionResourceNotFound means that the state version has no resource or value at the address or the path of
	// the request.
	StateVersionResourceNotFound = "state-version.resource-not-found"
	// StateVersionTooLarge means that the body or the outputs of the state version are over the size limit.
	StateVersionTooLarge = "state-version.too-large"
	// StateVersionChecksumMismatch means that the uploaded state does not match its declared MD5.
	StateVersionChecksumMismatch = "state-version.checksum-mismatch"
	// StateVersionInvalid means that the state version or its state is not valid.
	StateVersionInvalid = "state-version.invalid"
	// StateVersionLineageMismatch means that the lineage of the state differs from the lineage of the current state.
	StateVersionLineageMismatch = "state-version.lineage-mismatch"
	// StateVersionRevealPathTooLong means that the value path of the reveal is longer than maxBytes bytes.
	StateVersionRevealPathTooLong = "state-version.reveal-path-too-long"
	// StateVersionStaleSerial means that the serial of the state is not newer than the serial of the current state or,
	// under an apply claim, than the last serial of the claim or the serial of its base.
	StateVersionStaleSerial = "state-version.stale-serial"
	// StateVersionTooComplex means that the server refuses the state for a masked read: too deep, too large,
	// or a sensitive mark that it cannot find with one rule.
	StateVersionTooComplex = "state-version.too-complex"
	// StateVersionUploadDenied means that the upload capability of the state version is not valid, has expired, or the
	// state version takes no upload.
	StateVersionUploadDenied = "state-version.upload-denied"
	// StateVersionUploadLocked means that a manual lock stopped the upload of the state version. It names no
	// holder: the upload URL is the only credential of the caller.
	StateVersionUploadLocked = "state-version.upload-locked"
)

// stateVersionSpecs are the codes of the state versions of the TFE-compatible API.
func stateVersionSpecs() []Spec {
	return []Spec{
		{Code: StateVersionWholeUnitLocked, Meaning: "the workspace needs the whole-unit lock", Args: nil},
		{Code: StateVersionInstanceConflict, Meaning: "an instance changed after the base", Args: nil},
		{Code: StateVersionBaseSuperseded, Meaning: "the base state version is superseded", Args: nil},
		{
			Code:    StateVersionBusy,
			Meaning: "the server has no room for the body of a state version now; try again after the Retry-After time",
			Args:    nil,
		},
		{
			Code:    StateVersionBudgetTooSmall,
			Meaning: "the body of the state version can never fit the body budget of the server",
			Args:    nil,
		},
		{
			Code:    StateVersionNotFound,
			Meaning: "the state version does not exist or is not finalized",
			Args:    nil,
		},
		{
			Code:    StateVersionResourceNotFound,
			Meaning: "the state version has no resource or value at the address or the path of the request",
			Args:    nil,
		},
		{
			Code:    StateVersionTooLarge,
			Meaning: "the body or the outputs of the state version are over the size limit",
			Args:    nil,
		},
		{
			Code:    StateVersionChecksumMismatch,
			Meaning: "the uploaded state does not match its declared MD5",
			Args:    nil,
		},
		{
			Code:    StateVersionInvalid,
			Meaning: "the state version or its state is not valid",
			Args:    nil,
		},
		{
			Code:    StateVersionLineageMismatch,
			Meaning: "the lineage of the state differs from the lineage of the current state",
			Args:    nil,
		},
		{
			Code:    StateVersionRevealPathTooLong,
			Meaning: "the value path of the reveal is longer than maxBytes bytes",
			Args:    []Arg{{Name: argMaxBytes, Kind: KindQuantity}},
		},
		{
			Code:    StateVersionTooComplex,
			Meaning: "the server refuses the state of the state version for a masked read: too deep, too large, or a sensitive mark that it cannot find with one rule",
			Args:    nil,
		},
		{
			Code: StateVersionStaleSerial,
			Meaning: "the serial of the state is not newer than the serial of the current state or, " +
				"under an apply claim, than the last serial of the claim or the serial of its base",
			Args: nil,
		},
		{
			Code:    StateVersionUploadDenied,
			Meaning: "the upload capability of the state version is not valid, has expired, or the state version takes no upload",
			Args:    nil,
		},
		{
			Code:    StateVersionUploadLocked,
			Meaning: "a manual lock stopped the upload of the state version",
			Args:    nil,
		},
	}
}
