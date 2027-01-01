package tfe

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"strings"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

// decodeForceUnlock keeps the usual TFE tolerance for extra attributes
// unless the caller names jobs. Then only the exact shape is accepted.
func decodeForceUnlock(body []byte, req *forceUnlockBody) error {
	jobs, err := namesUnlockJobs(body)
	if err != nil {
		return err
	}
	if !jobs {
		if decodeErr := json.Unmarshal(body, req); decodeErr != nil {
			return errInvalidBody
		}

		return nil
	}

	if err := jsonv2.Unmarshal(body, req, jsonv2.RejectUnknownMembers(true)); err != nil {
		return errInvalidBody
	}
	attrs := req.Data.Attributes
	for _, id := range attrs.Jobs {
		if !job.ValidID(job.ID(id)) {
			return errInvalidBody
		}
	}
	return (changehold.ReleaseRequest{Jobs: attrs.Jobs, Reason: attrs.Reason}).Validate()
}

// Look for the member at any depth, including spellings that the ordinary
// case-insensitive decoder could accept. A misplaced or case-folded list
// must never turn into a request without job preconditions. The decoder
// also rejects duplicate names, invalid UTF-8 and lone surrogates.
func namesUnlockJobs(body []byte) (bool, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	var jobs, null, selector bool
	for {
		tok, err := dec.ReadToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, errInvalidBody
		}
		if tok.Kind() == jsontext.KindNull {
			null = true
		}
		name := unlockMember(dec, tok)
		jobs = jobs || strings.EqualFold(name, "jobs")
		selector = selector || name == "lock-id" || name == "lock-holder"
	}
	// The release transaction cannot verify caller lock selectors. Reject
	// the fields even when their values are empty.
	if jobs && (null || selector) {
		return false, errInvalidBody
	}

	return jobs, nil
}

// Ignore strings in values. A reason can contain a field name.
func unlockMember(dec *jsontext.Decoder, tok jsontext.Token) string {
	if tok.Kind() != jsontext.KindString {
		return ""
	}
	kind, n := dec.StackIndex(dec.StackDepth())
	if kind == jsontext.KindBeginObject && n%2 == 1 {
		return tok.String()
	}
	return ""
}
