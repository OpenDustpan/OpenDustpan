package pagetoken

// The guards of Decode, so the external tests send each hostile form to one
// check alone. A token is accepted only when every guard accepts it.

// HasCanonicalAlphabet reports whether token holds only the unpadded
// base64url alphabet.
func HasCanonicalAlphabet(token string) bool { return isCanonicalBase64URL(token) }

// DecodeStrict returns the strict base64url decode of token.
func DecodeStrict(token string) ([]byte, error) { return strictDecode(token) }

// AcceptsCanonicalText reports whether raw encodes to token.
func AcceptsCanonicalText(raw []byte, token string) bool { return isCanonicalText(raw, token) }

// WireDecodeStage runs the wire-decode stage of Decode alone on raw.
func WireDecodeStage(raw []byte, wire any) error { return decodeWire(raw, wire) }

// MemberNameStage runs the member-name check of Decode alone on raw.
func MemberNameStage(raw []byte, wire any) error { return checkExactMemberNames(raw, wire) }
