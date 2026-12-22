package jobproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrRecord is the error for a batch of records that NewRecordBatch refuses.
// The wrapped text names the record and the field, never the value.
var ErrRecord = errors.New("the proxy records are not valid")

// Limits of a batch of records.
const (
	// MaxBatchRecords is the largest number of records in one batch.
	MaxBatchRecords = 1000
	// maxMethodBytes is the longest method in a record.
	maxMethodBytes = 32
	// maxRecordHostBytes is the longest host in a record: a host name, or an
	// address in brackets, with a port.
	maxRecordHostBytes = MaxHostBytes + 8
	// recordHostBytes are the bytes that a host in a record can hold.
	recordHostBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_:[]"
	// maxStatus is the highest HTTP status.
	maxStatus = 999
	// maxYear is the last year that the JSON form of a time can hold.
	maxYear = 9999
)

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
	RecordReasonNoRuleHost                      = RecordReason(ReasonNoRuleHost)
	RecordReasonNoRuleMatched                   = RecordReason(ReasonNoRuleMatched)
	RecordReasonPathNotCanonical                = RecordReason(ReasonPathNotCanonical)
	RecordReasonAuthOverHTTP                    = RecordReason(ReasonPlainHTTPInjection)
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
		{"operation", r.Operation.Valid()},
		// A request that no proxy rule matched has no mode.
		{"mode", r.Mode == "" || r.Mode.Valid()},
		{"method", recordMethod(r.Method)},
		{"host", recordHost(r.Host)},
		{"path", recordPath(r.Path)},
		{"rule", r.Rule == "" || (len(r.Rule) <= MaxIDBytes && namePattern.MatchString(r.Rule))},
		{"reason", r.Reason.Valid()},
		{"status", r.Status >= 0 && r.Status <= maxStatus},
		{"bytes", r.Bytes >= 0},
	}

	for _, c := range checks {
		if !c.ok {
			return c.field
		}
	}

	return ""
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

// recordPath reports whether p is empty or canonical. A canonical path holds
// no query.
func recordPath(p string) bool {
	if p == "" {
		return true
	}

	canonical, ok := CanonicalPath(p)

	return ok && canonical == p
}

// RecordBatch is a list of records that passed the checks of NewRecordBatch.
// Its zero value is empty, and no store accepts it.
type RecordBatch struct {
	records []Record
}

// NewRecordBatch checks 1 to MaxBatchRecords records. It returns ErrRecord with
// the index and the field of the first record that is not valid.
func NewRecordBatch(records []Record) (RecordBatch, error) {
	if len(records) == 0 || len(records) > MaxBatchRecords {
		return RecordBatch{}, fmt.Errorf("%w: a batch has 1 to %d records", ErrRecord, MaxBatchRecords)
	}

	out := make([]Record, len(records))

	for i := range records {
		if field := records[i].badField(); field != "" {
			return RecordBatch{}, fmt.Errorf("%w: record %d: %s", ErrRecord, i, field)
		}

		out[i] = records[i]
		out[i].Time = records[i].Time.UTC()
	}

	return RecordBatch{records: out}, nil
}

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
func (b RecordBatch) Lines() ([]byte, error) {
	var out bytes.Buffer

	enc := json.NewEncoder(&out)

	for i := range b.records {
		if err := enc.Encode(&b.records[i]); err != nil {
			return nil, fmt.Errorf("encode record %d: %w", i, err)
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

		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()

		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("%w: line %d is not a record", ErrRecord, len(out))
		}

		if field := r.badField(); field != "" {
			return nil, fmt.Errorf("%w: record %d: %s", ErrRecord, len(out), field)
		}

		out = append(out, r)
	}

	return out, nil
}
