// Package proxyrecord holds the records of the job proxy: one start and one end, or one
// refusal, for each request of a step. The recorder port of jobs takes a batch of them.
// The rules of the proxy are in pkg/jobproxy.
package proxyrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// ErrRecord is the error for a batch of records that NewRecordBatch refuses.
// The wrapped text names the record and the field, never the value.
var ErrRecord = errors.New("the proxy records are not valid")

// Limits of a batch of records.
const (
	// MaxBatchRecords is the largest number of records in one batch.
	MaxBatchRecords = 1000
	// MaxBatchBytes is the largest size of the lines of one batch. One chunk of
	// a stored log can hold it.
	MaxBatchBytes = 1 << 20
	// maxMethodBytes is the longest method in a record.
	maxMethodBytes = 32
	// maxRecordHostBytes is the longest host in a record: a host name, or an
	// address in brackets, with a port.
	maxRecordHostBytes = jobproxy.MaxHostBytes + 8
	// recordHostBytes are the bytes that a host in a record can hold.
	recordHostBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_:[]"
	// ruleIDBytes are the bytes that the ID of a proxy rule can hold.
	ruleIDBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
	// maxStatus is the highest HTTP status.
	maxStatus = 999
	// maxYear is the last year that the JSON form of a time can hold.
	maxYear = 9999
)

// Operation is the operation of the job that made a request, with the values of
// jobproxy.Operation.
type Operation string

// Mode is the mode of the proxy rule that matched a request, with the values of
// jobproxy.Mode. It is empty for a request that no proxy rule matched.
type Mode string

// RecordPart tells which part of a request a record holds.
type RecordPart string

// The parts. An allowed request has a start and then an end. A refused
// request has only the part refused.
const (
	PartStart   RecordPart = "start"
	PartEnd     RecordPart = "end"
	PartRefused RecordPart = "refused"
)

// RecordReason is the fixed reason in a record.
type RecordReason string

// The reasons that the job proxy adds to the reasons of Match.
const (
	RecordReasonNone               RecordReason = ""
	RecordReasonBadTarget          RecordReason = "bad-target"
	RecordReasonBadRequest         RecordReason = "bad-request"
	RecordReasonHostMismatch       RecordReason = "host-mismatch"
	RecordReasonModeNotAllowed     RecordReason = "mode-not-allowed"
	RecordReasonGuardRefused       RecordReason = "guard-refused"
	RecordReasonResolveFailed      RecordReason = "resolve-failed"
	RecordReasonDialFailed         RecordReason = "dial-failed"
	RecordReasonTLSVersion         RecordReason = "tls-version-refused --tls12-destinations"
	RecordReasonUpstreamFailed     RecordReason = "upstream-failed"
	RecordReasonAuthUnavailable    RecordReason = "credential-unavailable"
	RecordReasonAuthInResponse     RecordReason = "credential-in-response"
	RecordReasonEncodedResponse    RecordReason = "encoded-response"
	RecordReasonBodyTooLarge       RecordReason = "body-too-large"
	RecordReasonTooBusy            RecordReason = "too-busy"
	RecordReasonTimeout            RecordReason = "timeout"
	RecordReasonRecordsUnavailable RecordReason = "records-unavailable"
	RecordReasonNoRuleHost                      = RecordReason(jobproxy.ReasonNoRuleHost)
	RecordReasonNoRuleMatched                   = RecordReason(jobproxy.ReasonNoRuleMatched)
	RecordReasonPathNotCanonical                = RecordReason(jobproxy.ReasonPathNotCanonical)
	RecordReasonAuthOverHTTP                    = RecordReason(jobproxy.ReasonPlainHTTPInjection)
)

// Valid reports whether r is a known reason. The empty reason is known.
func (r RecordReason) Valid() bool {
	switch r {
	case RecordReasonNone, RecordReasonBadTarget, RecordReasonBadRequest, RecordReasonHostMismatch,
		RecordReasonModeNotAllowed, RecordReasonGuardRefused, RecordReasonResolveFailed, RecordReasonDialFailed,
		RecordReasonTLSVersion, RecordReasonUpstreamFailed, RecordReasonAuthUnavailable, RecordReasonAuthInResponse,
		RecordReasonEncodedResponse, RecordReasonBodyTooLarge, RecordReasonTooBusy, RecordReasonTimeout,
		RecordReasonNoRuleHost, RecordReasonNoRuleMatched, RecordReasonPathNotCanonical, RecordReasonAuthOverHTTP,
		RecordReasonRecordsUnavailable:
		return true
	default:
		return false
	}
}

// Record is one part of the record of one request. It has no field for a
// header, a body, a query, a credential or the text of an error.
type Record struct {
	// ID counts the requests of one job proxy from 1. The start and the end of
	// a request have the same ID.
	ID        int64        `json:"id"`
	Part      RecordPart   `json:"part"`
	Time      time.Time    `json:"time"`
	Operation Operation    `json:"operation"`
	Mode      Mode         `json:"mode"`
	Method    string       `json:"method"`
	Host      string       `json:"host"`
	Path      string       `json:"path"`
	Rule      string       `json:"rule"`
	Reason    RecordReason `json:"reason"`
	Status    int          `json:"status"`
	Bytes     int64        `json:"bytes"`
}

// Clean returns r with an empty method, host and path when the step gave a
// value that a record must not hold. The job proxy calls it, so that a step
// cannot stop the records with a hostile request.
func (r Record) Clean() Record {
	if !recordMethod(r.Method) {
		r.Method = ""
	}

	if !recordHost(r.Host) {
		r.Host = ""
	}

	if !recordPath(r.Path) {
		r.Path = ""
	}

	return r
}

// fieldReason is the name of the field for the reason in an error.
const fieldReason = "reason"

// badField returns the name of the first field of r with a value that a record
// must not hold, or "".
func (r Record) badField() string {
	checks := []struct {
		field string
		ok    bool
	}{
		{"id", r.ID > 0},
		{"part", r.Part == PartStart || r.Part == PartEnd || r.Part == PartRefused},
		{"time", !r.Time.IsZero() && r.Time.Year() >= 1 && r.Time.Year() <= maxYear},
		{"operation", jobproxy.Operation(r.Operation).Valid()},
		// A request that no proxy rule matched has no mode.
		{"mode", r.Mode == "" || jobproxy.Mode(r.Mode).Valid()},
		{"method", recordMethod(r.Method)},
		{"host", recordHost(r.Host)},
		{"path", recordPath(r.Path)},
		{"rule", recordRule(r.Rule)},
		{fieldReason, r.Reason.Valid()},
		{"status", r.Status >= 0 && r.Status <= maxStatus},
		{"bytes", r.Bytes >= 0},
	}

	for _, c := range checks {
		if !c.ok {
			return c.field
		}
	}

	return r.badResult()
}

// badResult returns the name of the first field that does not agree with the
// part of r, or "". At its start, a request has no result. A refused request has
// a reason.
func (r Record) badResult() string {
	switch {
	case r.Part == PartRefused && r.Reason == RecordReasonNone:
		return fieldReason
	case r.Part != PartStart:
		return ""
	case r.Reason != RecordReasonNone:
		return fieldReason
	case r.Status != 0:
		return "status"
	case r.Bytes != 0:
		return "bytes"
	default:
		return ""
	}
}

// recordMethod reports whether m is empty or a short method in uppercase
// letters. "TLS" is the method of a connection that ended before a request.
func recordMethod(m string) bool {
	if len(m) > maxMethodBytes {
		return false
	}

	for i := range len(m) {
		if (m[i] < 'A' || m[i] > 'Z') && m[i] != '-' && m[i] != '_' {
			return false
		}
	}

	return true
}

// recordHost reports whether h is empty or holds only the bytes of a host
// name, an address and a port. It does not say that a proxy rule can name h.
func recordHost(h string) bool {
	if len(h) > maxRecordHostBytes {
		return false
	}

	for i := range len(h) {
		if !strings.ContainsRune(recordHostBytes, rune(h[i])) {
			return false
		}
	}

	return true
}

// recordRule reports whether id is empty or has the form of the ID of a proxy rule.
func recordRule(id string) bool {
	if len(id) > jobproxy.MaxIDBytes {
		return false
	}

	for i := range len(id) {
		if !strings.ContainsRune(ruleIDBytes, rune(id[i])) {
			return false
		}
	}

	return true
}

// recordPath reports whether p is empty or canonical. A canonical path holds
// no query.
func recordPath(p string) bool {
	if p == "" {
		return true
	}

	canonical, ok := jobproxy.CanonicalPath(p)

	return ok && canonical == p
}

// RecordBatch is a list of records that passed the checks of NewRecordBatch.
// Its zero value is empty, and no store accepts it.
type RecordBatch struct {
	records []Record
	lines   []byte
}

// NewRecordBatch checks 1 to MaxBatchRecords records of one operation. It
// returns ErrRecord with the index and the field of the first record that is not
// valid. A batch with lines of more than MaxBatchBytes is ErrRecord too, so the
// store of a valid batch never fails for its size.
func NewRecordBatch(records []Record) (RecordBatch, error) {
	if len(records) == 0 || len(records) > MaxBatchRecords {
		return RecordBatch{}, fmt.Errorf("%w: a batch has 1 to %d records", ErrRecord, MaxBatchRecords)
	}

	out := make([]Record, len(records))
	seen := make(seenParts, len(records))

	for i := range records {
		out[i] = records[i]
		// The change to UTC comes before the checks, because it can change the
		// year.
		out[i].Time = records[i].Time.UTC()

		field := out[i].badField()

		switch {
		case field != "":
		case out[i].Operation != out[0].Operation:
			field = "operation"
		case !seen.add(&out[i]):
			field = "id"
		default:
		}

		if field != "" {
			return RecordBatch{}, fmt.Errorf("%w: record %d: %s", ErrRecord, i, field)
		}
	}

	lines, err := encodeRecords(out)
	if err != nil {
		return RecordBatch{}, err
	}

	if len(lines) > MaxBatchBytes {
		return RecordBatch{}, fmt.Errorf("%w: a batch has at most %d bytes", ErrRecord, MaxBatchBytes)
	}

	return RecordBatch{records: out, lines: lines}, nil
}

// seenParts holds the parts of each request ID in a batch.
type seenParts map[int64][]RecordPart

// add adds the part of r. It returns false when the batch cannot hold it: the
// only two parts of one request are one start and one end.
func (s seenParts) add(r *Record) bool {
	parts := s[r.ID]
	s[r.ID] = append(parts, r.Part)

	switch len(parts) {
	case 0:
		return true
	case 1:
		return parts[0] == PartStart && r.Part == PartEnd
	default:
		return false
	}
}

// Operation returns the operation of all records in b.
func (b RecordBatch) Operation() Operation {
	if len(b.records) == 0 {
		return ""
	}

	return b.records[0].Operation
}

// Records returns a copy of the records in b.
func (b RecordBatch) Records() []Record { return slices.Clone(b.records) }

// RecordCounts is the number of allowed and of refused requests.
type RecordCounts struct {
	Allowed int64
	Refused int64
}

// Counts returns the counts of the requests in b. The end of a request does not
// count, because its start does.
func (b RecordBatch) Counts() RecordCounts {
	var out RecordCounts

	for i := range b.records {
		if b.records[i].Part == PartStart {
			out.Allowed++
		}

		if b.records[i].Part == PartRefused {
			out.Refused++
		}
	}

	return out
}

// Lines returns b as one JSON object on each line. The form depends only on the
// values, so the same batch always has the same bytes.
func (b RecordBatch) Lines() []byte { return bytes.Clone(b.lines) }

// encodeRecords returns the lines of records. It does not escape the characters
// of HTML: that form is 6 times as long, and a step selects the paths.
func encodeRecords(records []Record) ([]byte, error) {
	var out bytes.Buffer

	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)

	for i := range records {
		if err := enc.Encode(&records[i]); err != nil {
			return nil, fmt.Errorf("%w: encode record %d: %w", ErrRecord, i, err)
		}
	}

	return out.Bytes(), nil
}

// ParseRecordLines reads the form of Lines. It checks each record again.
//
// Defense in depth: the server wrote these bytes and sealed them. The check
// stays so that a restored or changed log never gives a reader a value that a
// record must not hold.
func ParseRecordLines(data []byte) ([]Record, error) {
	var out []Record

	for line := range bytes.Lines(data) {
		var r Record

		if err := json.Unmarshal(line, &r); err != nil {
			return nil, fmt.Errorf("%w: line %d is not a record", ErrRecord, len(out))
		}

		r.Time = r.Time.UTC()

		// JSON has many forms of one value, and the decoder drops an unknown or
		// a repeated key. Only the bytes that Lines writes are a record.
		if same, err := encodeRecords([]Record{r}); err != nil || !bytes.Equal(same, line) {
			return nil, fmt.Errorf("%w: line %d is not a record", ErrRecord, len(out))
		}

		if field := r.badField(); field != "" {
			return nil, fmt.Errorf("%w: record %d: %s", ErrRecord, len(out), field)
		}

		out = append(out, r)
	}

	return out, nil
}
