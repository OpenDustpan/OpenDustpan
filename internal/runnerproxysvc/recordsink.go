package runnerproxysvc

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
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

// The statuses of an answer that a later try can change.
const (
	statusTooManyRequests = 429
	statusServerError     = 500
)

// RecordSender sends the batch with the number seq to the server. The same
// number always comes with the same records. An error that wraps
// proxy.ErrRecordsRefused is final; after any other error the job proxy sends the
// batch again.
type RecordSender interface {
	SendRecords(ctx context.Context, seq int, records []jobproxy.Record) error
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

// SendRecords implements RecordSender. The server refuses a batch for good with
// each status from 400 to 499 but 429. No answer, 429 and a status from 500 are
// failures that can end.
func (s *SessionSender) SendRecords(ctx context.Context, seq int, records []jobproxy.Record) error {
	req := protocol.ProxyRecordsRequest{Records: make([]protocol.ProxyRecord, len(records))}

	for i := range records {
		r := &records[i]
		req.Records[i] = protocol.ProxyRecord{
			ID: r.ID, Part: string(r.Part), Time: r.Time, Operation: string(r.Operation), Mode: string(r.Mode),
			Method: r.Method, Host: r.Host, Path: r.Path, Rule: r.Rule, Reason: string(r.Reason),
			Status: r.Status, Bytes: r.Bytes,
		}
	}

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

	_, err = decodeAnswer(resp, statusNoContent)

	switch {
	case err == nil:
		return nil
	case resp.Status >= statusServerError || resp.Status == statusTooManyRequests:
		return fmt.Errorf("send batch %d of the records: %w", seq, err)
	default:
		return fmt.Errorf("%w: batch %d: %w", proxy.ErrRecordsRefused, seq, err)
	}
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
	out := make([]jobproxy.Record, len(recs))
	for i := range recs {
		out[i] = serverRecord(&recs[i])
	}

	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()

	if err := s.sender.SendRecords(ctx, s.seq, out); err != nil {
		if errors.Is(err, proxy.ErrRecordsRefused) {
			// The next requests of the job get 503. This line tells the reader of
			// the job log why.
			return errors.Join(err, s.blocked.Write(coordinatorRecord(proxy.ReasonRecordsUnavailable)))
		}

		return fmt.Errorf("send the records: %w", err)
	}

	s.seq++

	return nil
}

// serverRecord returns the form of r for the server. A method, a host or a path
// that a record must not hold is empty there, so a hostile request of a step
// cannot make the server refuse a batch.
func serverRecord(r *proxy.Record) jobproxy.Record {
	return jobproxy.Record{
		ID: r.ID, Part: r.Part, Time: r.Time, Operation: r.Operation, Mode: r.Mode, Method: r.Method,
		Host: r.Host, Path: r.Path, Rule: r.RuleID, Reason: jobproxy.RecordReason(r.Reason),
		Status: r.Status, Bytes: r.Bytes,
	}.Clean()
}
