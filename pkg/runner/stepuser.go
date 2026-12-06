package runner

import (
	"strconv"
	"strings"
)

// StepUser is the user and the group that the steps of a phase run as, when
// they run as a user other than the user of the launcher. The launcher sends
// it in the session request. A session with no step user has a nil *StepUser.
type StepUser struct {
	// UID is the user ID of the steps. It is not 0, and it is not the user ID
	// of the launcher.
	UID uint32 `json:"uid"`
	// GID is the group ID of the steps. It is not 0, and it is not the group ID
	// of the launcher.
	GID uint32 `json:"gid"`
}

// MaxStepID is the largest user ID or group ID of a step user. The kernel
// reads 4294967295 as "no change" in the calls that set an ID, so no ID of a
// step user is that value.
const MaxStepID = 1<<32 - 2

// StepUserReason is the fixed reason that the server gives for a step user that
// it refuses. It holds no part of the raw value.
type StepUserReason string

// The reasons of a refused step user. The audit entry holds one of them only.
const (
	// StepUserOK is the empty reason of a value that passed.
	StepUserOK StepUserReason = ""
	// ReasonStepUserNull reports the value null.
	ReasonStepUserNull StepUserReason = "step-user-null"
	// ReasonStepUserEmpty reports an empty object.
	ReasonStepUserEmpty StepUserReason = "step-user-empty"
	// ReasonStepUserType reports a value that is not an object.
	ReasonStepUserType StepUserReason = "step-user-type"
	// ReasonStepUserKeyUnknown reports a key other than uid and gid.
	ReasonStepUserKeyUnknown StepUserReason = "step-user-key-unknown"
	// ReasonStepUserKeyDuplicate reports a key that comes twice.
	ReasonStepUserKeyDuplicate StepUserReason = "step-user-key-duplicate"
	// ReasonStepUserKeyMissing reports an object without uid or without gid.
	ReasonStepUserKeyMissing StepUserReason = "step-user-key-missing"
	// ReasonStepUserNested reports an object or an array as a value.
	ReasonStepUserNested StepUserReason = "step-user-nested"
	// ReasonStepUserSign reports a number with a sign.
	ReasonStepUserSign StepUserReason = "step-user-sign"
	// ReasonStepUserFraction reports a number with a fraction.
	ReasonStepUserFraction StepUserReason = "step-user-fraction"
	// ReasonStepUserExponent reports a number with an exponent.
	ReasonStepUserExponent StepUserReason = "step-user-exponent"
	// ReasonStepUserLeadingZero reports a number with a leading zero.
	ReasonStepUserLeadingZero StepUserReason = "step-user-leading-zero"
	// ReasonStepUserNotNumber reports a value that is not a number.
	ReasonStepUserNotNumber StepUserReason = "step-user-not-number"
	// ReasonStepUserRange reports a number above MaxStepID.
	ReasonStepUserRange StepUserReason = "step-user-range"
	// ReasonStepUserInvalid reports user 0 or group 0.
	ReasonStepUserInvalid StepUserReason = "step-user-invalid"
	// ReasonStepUserProxy reports a step user in the exchange of a proxy.
	ReasonStepUserProxy StepUserReason = "step-user-proxy"
)

// maxStepUserBytes is the longest raw value that the tokenizer reads.
const maxStepUserBytes = 256

// zeroUser returns the value that a refusal gives with its reason.
func zeroUser() StepUser { return StepUser{UID: 0, GID: 0} }

// ParseStepUser checks the raw value of "stepUser" with a strict tokenizer and
// returns the step user. The grammar is an object with the two keys uid and
// gid, each a decimal number with no sign, no fraction, no exponent and no
// leading zero, at most MaxStepID. User 0 and group 0 are refused. It does not
// check the user against the launcher: the launcher does that.
func ParseStepUser(raw []byte) (StepUser, StepUserReason) {
	u, reason := parseIDs(raw)
	if reason != StepUserOK {
		return zeroUser(), reason
	}

	if u.UID == 0 || u.GID == 0 {
		return zeroUser(), ReasonStepUserInvalid
	}

	return u, StepUserOK
}

// ParseRunAs checks the raw value of "runAs" of a step end with the grammar of
// ParseStepUser. It accepts user 0 and group 0, because a launcher with no step
// user reports its own user.
func ParseRunAs(raw []byte) (StepUser, StepUserReason) {
	return parseIDs(raw)
}

// idSet holds the two numbers of an object while the tokenizer reads it.
type idSet struct {
	uid, gid       uint32
	hasUID, hasGID bool
}

func parseIDs(raw []byte) (StepUser, StepUserReason) {
	if len(raw) > maxStepUserBytes {
		return zeroUser(), ReasonStepUserType
	}

	t := tokenizer{in: raw, pos: 0}
	t.skipSpace()

	switch {
	case t.rest() == "null":
		return zeroUser(), ReasonStepUserNull
	case !t.eat('{'):
		return zeroUser(), ReasonStepUserType
	}

	t.skipSpace()

	if t.eat('}') {
		t.skipSpace()

		if t.done() {
			return zeroUser(), ReasonStepUserEmpty
		}

		return zeroUser(), ReasonStepUserType
	}

	var ids idSet

	if reason := t.pairs(&ids); reason != StepUserOK {
		return zeroUser(), reason
	}

	if !ids.hasUID || !ids.hasGID {
		return zeroUser(), ReasonStepUserKeyMissing
	}

	return StepUser{UID: ids.uid, GID: ids.gid}, StepUserOK
}

// tokenizer reads the restricted grammar of a step user.
type tokenizer struct {
	in  []byte
	pos int
}

func (t *tokenizer) done() bool { return t.pos >= len(t.in) }

func (t *tokenizer) rest() string { return string(t.in[t.pos:]) }

func (t *tokenizer) peek() byte {
	if t.done() {
		return 0
	}

	return t.in[t.pos]
}

func (t *tokenizer) eat(c byte) bool {
	if t.peek() == c && !t.done() {
		t.pos++

		return true
	}

	return false
}

func (t *tokenizer) skipSpace() {
	for !t.done() && (t.peek() == ' ' || t.peek() == '\t' || t.peek() == '\n' || t.peek() == '\r') {
		t.pos++
	}
}

// pairs reads "key": value pairs up to the closing brace and the end of the
// input. It returns the reason of the first problem.
func (t *tokenizer) pairs(ids *idSet) StepUserReason {
	for {
		if reason := t.pair(ids); reason != StepUserOK {
			return reason
		}

		t.skipSpace()

		if t.eat(',') {
			continue
		}

		if t.eat('}') {
			t.skipSpace()

			if t.done() {
				return StepUserOK
			}
		}

		return ReasonStepUserType
	}
}

// pair reads one "key": value pair.
func (t *tokenizer) pair(ids *idSet) StepUserReason {
	t.skipSpace()

	key, ok := t.key()
	if !ok {
		return ReasonStepUserType
	}

	if reason := ids.claim(key); reason != StepUserOK {
		return reason
	}

	t.skipSpace()

	if !t.eat(':') {
		return ReasonStepUserType
	}

	t.skipSpace()

	n, reason := t.number()
	if reason != StepUserOK {
		return reason
	}

	ids.set(key, n)

	return StepUserOK
}

// claim marks the key as seen. It refuses an unknown key and a key twice.
func (s *idSet) claim(key string) StepUserReason {
	switch key {
	case "uid":
		if s.hasUID {
			return ReasonStepUserKeyDuplicate
		}

		s.hasUID = true
	case "gid":
		if s.hasGID {
			return ReasonStepUserKeyDuplicate
		}

		s.hasGID = true
	default:
		return ReasonStepUserKeyUnknown
	}

	return StepUserOK
}

func (s *idSet) set(key string, n uint32) {
	if key == "uid" {
		s.uid = n
	} else {
		s.gid = n
	}
}

// key reads a string with no escape. A key with an escape or a control
// character is not one of the two known keys, and the caller refuses it.
func (t *tokenizer) key() (string, bool) {
	if !t.eat('"') {
		return "", false
	}

	start := t.pos

	for !t.done() && t.peek() != '"' {
		if t.peek() == '\\' || t.peek() < ' ' {
			return "", false
		}

		t.pos++
	}

	key := string(t.in[start:t.pos])

	return key, t.eat('"')
}

// number reads a decimal number with no sign, fraction, exponent or leading
// zero, at most MaxStepID.
func (t *tokenizer) number() (uint32, StepUserReason) {
	switch c := t.peek(); {
	case c == '{' || c == '[':
		return 0, ReasonStepUserNested
	case c == '-' || c == '+':
		return 0, ReasonStepUserSign
	case c < '0' || c > '9':
		return 0, ReasonStepUserNotNumber
	}

	start := t.pos

	for !t.done() && strings.IndexByte("0123456789.eE+-", t.peek()) >= 0 {
		t.pos++
	}

	return decimal(string(t.in[start:t.pos]))
}

// decimal reads the text of a number that starts with a digit.
func decimal(text string) (uint32, StepUserReason) {
	switch {
	case strings.Contains(text, "."):
		return 0, ReasonStepUserFraction
	case strings.ContainsAny(text, "eE"):
		return 0, ReasonStepUserExponent
	case strings.ContainsAny(text, "+-"):
		return 0, ReasonStepUserType
	case len(text) > 1 && text[0] == '0':
		return 0, ReasonStepUserLeadingZero
	}

	n, err := strconv.ParseUint(text, 10, 32)
	if err != nil || n > MaxStepID {
		return 0, ReasonStepUserRange
	}

	return uint32(n), StepUserOK
}
