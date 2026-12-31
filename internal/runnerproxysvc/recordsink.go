package runnerproxysvc

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ErrNoRecords is the error for a job proxy that has no way to send its
// records: a request that no record shows is not a request that a person can
// explain.
var ErrNoRecords = errors.New("the job proxy has no records sender")

// sendTimeout is the longest wait for the answer to one batch.
const sendTimeout = 10 * time.Second

// RecordSender sends the batch with the number seq to the server. The same
// number always comes with the same records. An error that wraps
// proxy.ErrRecordsRefused or proxy.ErrRecordsEnded is final; after any other error
// the job proxy sends the batch again.
type RecordSender interface {
	SendRecords(ctx context.Context, seq int, records []proxyrecord.Record) error
	// EndRecords sends the end mark: the number of the batches that the server took,
	// and the number of the records that are missing. No batch comes after it. The
	// errors are the ones of SendRecords.
	EndRecords(ctx context.Context, batches int, missing int64) error
}

// SessionSender sends the records with the key of a proxy session.
type SessionSender struct {
	client *session.Client
	id     string
	// key is the private key of the proxy session. It stays in memory.
	key ed25519.PrivateKey
}

// NewSessionSender returns the sender of the proxy session id with its key.
func NewSessionSender(client *session.Client, id string, key ed25519.PrivateKey) *SessionSender {
	return &SessionSender{client: client, id: id, key: key}
}

// SendRecords implements RecordSender. Only a refusal of the runner protocol that
// a later try cannot change is final. A load balancer can answer 403 or 404 for a
// short time, and a proof can fail until a clock is right again.
func (s *SessionSender) SendRecords(ctx context.Context, seq int, records []proxyrecord.Record) error {
	req := protocol.ProxyRecordsRequest{Records: make([]protocol.ProxyRecord, len(records)), Last: nil}

	for i := range records {
		r := &records[i]
		req.Records[i] = protocol.ProxyRecord{
			ID: r.ID, Part: string(r.Part), Time: r.Time, Operation: string(r.Operation), Mode: string(r.Mode),
			Method: r.Method, Host: r.Host, Path: r.Path, Rule: r.Rule, Reason: string(r.Reason),
			Status: r.Status, Bytes: r.Bytes,
		}
	}

	return s.send(ctx, seq, req)
}

// EndRecords implements RecordSender.
func (s *SessionSender) EndRecords(ctx context.Context, batches int, missing int64) error {
	return s.send(ctx, batches, protocol.ProxyRecordsRequest{
		Records: []protocol.ProxyRecord{}, Last: &protocol.ProxyRecordsLast{Missing: &missing},
	})
}

// send sends req with the number seq.
func (s *SessionSender) send(ctx context.Context, seq int, req protocol.ProxyRecordsRequest) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode the records: %w", err)
	}

	path := strings.NewReplacer("{seq}", strconv.Itoa(seq)).Replace(protocol.PathProxyRecords)

	resp, err := s.client.Signed(ctx, s.key, s.id, &session.Request{
		Method: methodPost, Path: path, Body: raw, Header: jsonContentType(), NewConn: false,
	}, nil)
	if err != nil {
		return fmt.Errorf("send batch %d of the records: %w", seq, err)
	}

	if _, err = decodeAnswer(resp, statusNoContent); err == nil {
		return nil
	}

	code := refusalCode(err)

	switch {
	case code == protocol.ErrorRequestAfterEnd:
		return fmt.Errorf("%w: batch %d: %w", proxy.ErrRecordsLate, seq, err)
	case code == protocol.ErrorClaimLost:
		return fmt.Errorf("%w: batch %d: %w", proxy.ErrRecordsEnded, seq, err)
	case slices.Contains(finalCodes(), code):
		return fmt.Errorf("%w: batch %d: %w", proxy.ErrRecordsRefused, seq, err)
	default:
		return fmt.Errorf("send batch %d of the records: %w", seq, err)
	}
}

// finalCodes are the codes that a later try cannot change. A code that is not of the
// runner protocol is not one of them: another server between the two can send it.
func finalCodes() []string {
	return []string{
		protocol.ErrorInvalid, protocol.ErrorConflict, protocol.ErrorNotFound, protocol.ErrorWrongSessionKind,
		protocol.ErrorRetired, protocol.ErrorGrantLost, protocol.ErrorKeyExpired, protocol.ErrorTokenUsed,
		protocol.ErrorTokenExpired, protocol.ErrorVersionUnsupported, protocol.ErrorUnprocessable,
		protocol.ErrorForbidden, protocol.ErrorGone,
	}
}

// refusalCode returns the code of the runner protocol in err, or "".
func refusalCode(err error) string {
	if oe, ok := errors.AsType[*OpenError](err); ok {
		return oe.Code
	}

	return ""
}

// logSink is the record sink that writes the blocked lines to the job log. The
// core of the job proxy calls it from one goroutine.
type logSink struct {
	blocked *BlockedLog

	// logged is the number of records of the batch that the job log has.
	logged int
}

// Write implements proxy.Records. A batch comes again after an error, so logged
// keeps a line from a second write.
func (s *logSink) Write(recs []proxy.Record) error {
	for ; s.logged < len(recs); s.logged++ {
		if err := s.blocked.Write(recs[s.logged]); err != nil {
			return err
		}
	}

	s.logged = 0

	return nil
}

// Stopped implements proxy.Records. No error of this sink is final.
func (*logSink) Stopped(error) error { return nil }

// End implements proxy.Records. The job log shows no completeness.
func (*logSink) End(int64) error { return nil }

// serverSink is the record sink that sends each record to the server. The core of
// the job proxy calls it from one goroutine.
type serverSink struct {
	blocked *BlockedLog
	sender  RecordSender

	// seq is the number of the next batch.
	seq int
}

// Write implements proxy.Records.
func (s *serverSink) Write(recs []proxy.Record) error {
	out := make([]proxyrecord.Record, len(recs))
	for i := range recs {
		out[i] = serverRecord(&recs[i])
	}

	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()

	if err := s.sender.SendRecords(ctx, s.seq, out); err != nil {
		return fmt.Errorf("send the records: %w", err)
	}

	s.seq++

	return nil
}

// Stopped implements proxy.Records. The next requests to other hosts get 503, and the line tells
// the reader of the job log why. Write must not write the line: a new request could
// still start after it.
func (s *serverSink) Stopped(err error) error {
	if !errors.Is(err, proxy.ErrRecordsRefused) {
		return nil
	}

	return s.blocked.recordsRefused(refusalCode(err))
}

// End implements proxy.Records. A batch whose answer was lost can be on the server and
// not in seq: the server then refuses the mark, and the job shows records that are not
// complete.
func (s *serverSink) End(missing int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()

	if err := s.sender.EndRecords(ctx, s.seq, missing); err != nil {
		return fmt.Errorf("send the end of the records: %w", err)
	}

	return nil
}

// serverRecord returns the form of r for the server. A method, a host or a path
// that a record must not hold is empty there, so a hostile request of a step
// cannot make the server refuse a batch.
func serverRecord(r *proxy.Record) proxyrecord.Record {
	return proxyrecord.Record{
		ID:        r.ID,
		Part:      r.Part,
		Time:      r.Time,
		Operation: proxyrecord.Operation(r.Operation),
		Mode:      proxyrecord.Mode(r.Mode),
		Method:    r.Method,
		Host:      r.Host,
		Path:      r.Path,
		Rule:      r.RuleID,
		Reason:    proxyrecord.RecordReason(r.Reason),
		Status:    r.Status,
		Bytes:     r.Bytes,
	}.Clean()
}
