package jobs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	// defaultRecordsPage and maxRecordsPage are the sizes of a page of proxy
	// records.
	defaultRecordsPage = 100
	maxRecordsPage     = 1000
	// maxRecordLine is the longest line of a proxy log that a read takes. The
	// longest path is 2048 bytes, and JSON can write a byte as 6.
	maxRecordLine = 16 * 1024
	// maxLinesPastPage is the largest number of lines that a read takes after a full
	// page to find the ends of its requests. A step can start a request that never
	// ends, and each read would then take the whole log.
	maxLinesPastPage = 50_000
)

// recordEnd says whether the server has the end of a request.
type recordEnd string

const (
	endRecorded    recordEnd = "recorded"
	endNotRecorded recordEnd = "not-recorded"
	// endNotRead is the end of a request that the read did not find in
	// maxLinesPastPage lines after the page. The server can have the end.
	endNotRead recordEnd = "not-read"
)

// errRecordsGone reports records whose retention period ended.
var errRecordsGone = errors.New("the records of the phase are gone: their retention period ended")

// errRecordsStopped reports a read that reached its time limit, or that the stop of the
// server ended.
var errRecordsStopped = errors.New(
	"the server stopped the read of the records before the page was complete. Send the request again",
)

// errRecordsMissing reports a proxy log whose stored content is missing. It does not
// wrap job.ErrNotFound: the job exists, so the answer must not say that it does not.
var errRecordsMissing = errors.New("the content of a proxy log is missing")

// proxyRecordsResponse is one page of the requests of a phase.
type proxyRecordsResponse struct {
	// Proxied is false when no job proxy ran for the phase.
	Proxied bool `json:"proxied"`
	// RulesDigest is the digest of the proxy rules of the last claim.
	RulesDigest string `json:"rulesDigest"`
	// Allowed and Refused count the stored requests of the whole phase.
	Allowed int64                 `json:"allowed"`
	Refused int64                 `json:"refused"`
	Records []proxyRecordResponse `json:"records"`
	// Last is the seq of the last record of the page, or the after value when
	// the page is empty. The next page starts with after=<last>.
	Last int64 `json:"last"`
	// More says that the phase has a record after this page now.
	More bool `json:"more"`
	// Completeness says if the server has each record of the phase. It is null for a
	// phase with no job proxy.
	Completeness *recordsCompleteness `json:"completeness"`
}

// proxyRecordResponse is one request of a step.
type proxyRecordResponse struct {
	// Seq counts the requests of the phase from 1, over its claims in order.
	Seq     int64     `json:"seq"`
	Time    time.Time `json:"time"`
	Mode    string    `json:"mode"`
	Method  string    `json:"method"`
	Host    string    `json:"host"`
	Path    string    `json:"path"`
	Rule    string    `json:"rule"`
	Allowed bool      `json:"allowed"`
	Reason  string    `json:"reason"`
	// End is endNotRecorded for an allowed request whose end the server does not
	// have, and endNotRead for one whose end the read did not reach. Status and
	// Bytes are then absent, because 0 would be a false value.
	End    recordEnd `json:"end"`
	Status *int      `json:"status,omitempty"`
	Bytes  *int64    `json:"bytes,omitempty"`
}

// recordsQuery is the parsed query of a read of proxy records.
type recordsQuery struct {
	kind  job.PhaseKind
	after int64
	size  int
}

// getProxyRecords answers
// GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/proxy-records with
// the requests that the steps of a phase sent through the job proxy.
func (h *Handler) getProxyRecords(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	if h.refuseDamaged(ctx, w, t) {
		return
	}

	q, err := parseRecordsQuery(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	phase := phaseOf(&t.job, q.kind)
	if phase == nil {
		h.writeError(ctx, w, errLogNotAvailable)

		return
	}

	// A read opens the chunks of the log from the first one, as a log stream
	// does, so the two share one limit.
	release, ok := h.streams.acquire(p.Subject)
	if !ok {
		h.writeError(ctx, w, errTooManyStreams)

		return
	}

	defer release()

	ctx, cancel := context.WithTimeout(ctx, h.logs.MaxLife)
	defer cancel()

	out, err := h.readProxyRecords(ctx, t, phase, q)
	if err != nil {
		h.writeError(r.Context(), w, err)

		return
	}

	h.writeJSON(r.Context(), w, http.StatusOK, out)
}

// parseRecordsQuery reads the query of a read of proxy records.
func parseRecordsQuery(r *http.Request) (recordsQuery, error) {
	after, err := parseAfter(r)
	if err != nil {
		return recordsQuery{}, err
	}

	q := recordsQuery{kind: job.PhaseKind(queryOf(r).Get("phase")), after: after, size: defaultRecordsPage}
	if q.kind != job.PhasePlan && q.kind != job.PhaseApply && q.kind != job.PhaseDeliver {
		return recordsQuery{}, fmt.Errorf("%w: phase must be plan, apply or deliver", errInvalidQuery)
	}

	if raw := queryOf(r).Get("limit"); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 1 || n > maxRecordsPage {
			return recordsQuery{}, fmt.Errorf(
				"%w: limit must be a number from 1 to %d",
				errInvalidQuery,
				maxRecordsPage,
			)
		}

		q.size = n
	}

	return q, nil
}

// readProxyRecords reads the page q from the proxy logs of the phase p.
func (h *Handler) readProxyRecords(
	ctx context.Context, t *target, p *job.Phase, q recordsQuery,
) (*proxyRecordsResponse, error) {
	page := &recordsPage{q: q, seq: 0, past: 0, open: nil, out: &proxyRecordsResponse{
		Proxied:      len(p.ProxyLogs) > 0,
		RulesDigest:  "",
		Allowed:      0,
		Refused:      0,
		Records:      []proxyRecordResponse{},
		Last:         q.after,
		More:         false,
		Completeness: proxyRecordsCompleteness(&t.job, p, h.clock()),
	}}

	for i := range p.ProxyLogs {
		l := &p.ProxyLogs[i]
		page.out.RulesDigest = "sha256:" + l.RulesDigest
		page.out.Allowed += l.Counts.Allowed
		page.out.Refused += l.Counts.Refused

		if l.Log == nil || page.full() {
			continue
		}

		err := h.readProxyLog(ctx, t, l.Log.ID, page)

		switch {
		case err != nil && ctx.Err() != nil:
			// The error of the store keeps its text only, so that no rule for another
			// error can match it.
			return nil, fmt.Errorf("%w: %s", errRecordsStopped, err.Error())
		case errors.Is(err, job.ErrNotFound):
			return nil, fmt.Errorf("%w: %s", errRecordsMissing, l.Log.ID)
		case errors.Is(err, secret.ErrShredded):
			return nil, fmt.Errorf("%w: %w", errRecordsGone, err)
		case err != nil:
			return nil, err
		default:
		}
	}

	return page.out, nil
}

// recordsLimit returns errRecordsStopped when the read must end: its time passed, the
// client left, or the server stops.
func (h *Handler) recordsLimit(ctx context.Context) error {
	if stopping := h.logs.Stopping; ctx.Err() != nil || (stopping != nil && stopping()) {
		return errRecordsStopped
	}

	return nil
}

// readProxyLog adds the requests of one proxy log to the page. It stops when the
// page is full and has the end of each of its requests, or at a limit.
func (h *Handler) readProxyLog(ctx context.Context, t *target, version string, page *recordsPage) (err error) {
	rc, err := h.artifacts.OpenLog(ctx, t.ns.Name, version)
	if err != nil {
		return fmt.Errorf("open proxy log: %w", err)
	}

	defer func() { err = errors.Join(err, rc.Close()) }()

	// The IDs count the requests of one job proxy.
	page.open = map[int64]int{}
	br := bufio.NewReaderSize(failClosed{r: rc}, maxRecordLine)

	for !page.done() {
		if stopErr := h.recordsLimit(ctx); stopErr != nil {
			return stopErr
		}

		line, readErr := br.ReadSlice('\n')
		if errors.Is(readErr, io.EOF) && len(line) == 0 {
			return nil
		}

		if readErr != nil {
			return fmt.Errorf("read proxy log: %w", readErr)
		}

		recs, parseErr := proxyrecord.ParseRecordLines(line)
		if parseErr != nil {
			return fmt.Errorf("read proxy log: %w", parseErr)
		}

		for i := range recs {
			page.add(&recs[i])
		}

		page.giveUp()
	}

	return nil
}

// recordsPage joins the parts of the requests of one page.
type recordsPage struct {
	q recordsQuery
	// seq is the number of the last request that the read saw.
	seq int64
	// past counts the lines that the read took after the page was full.
	past int
	// open holds the index in out.Records of each request with no end yet. The
	// key is the ID of the request in the current proxy log.
	open map[int64]int
	out  *proxyRecordsResponse
}

// full reports whether the read saw a request after the page.
func (p *recordsPage) full() bool { return p.out.More }

// done reports whether no later line can change the page.
func (p *recordsPage) done() bool { return p.full() && len(p.open) == 0 }

// add adds one part of a request.
func (p *recordsPage) add(r *proxyrecord.Record) {
	if p.full() {
		p.past++
	}

	if r.Part == proxyrecord.PartEnd {
		// The start of the request can be on another page.
		if i, ok := p.open[r.ID]; ok {
			rec := &p.out.Records[i]
			rec.Reason = string(r.Reason)
			rec.setEnd(r)
			delete(p.open, r.ID)
		}

		return
	}

	p.seq++

	switch {
	case p.seq <= p.q.after:
		return
	case len(p.out.Records) == p.q.size:
		p.out.More = true

		return
	default:
	}

	allowed := r.Part == proxyrecord.PartStart
	if allowed {
		p.open[r.ID] = len(p.out.Records)
	}

	rec := proxyRecordResponse{
		Seq: p.seq, Time: r.Time, Mode: string(r.Mode), Method: r.Method, Host: r.Host, Path: r.Path, Rule: r.Rule,
		Allowed: allowed, Reason: string(r.Reason), End: endNotRecorded, Status: nil, Bytes: nil,
	}

	if !allowed {
		rec.setEnd(r)
	}

	p.out.Last = p.seq
	p.out.Records = append(p.out.Records, rec)
}

// giveUp ends the search for the ends of the open requests at maxLinesPastPage lines after
// the page. The answer then says that the end was not read, and not that it is missing.
func (p *recordsPage) giveUp() {
	if p.past < maxLinesPastPage {
		return
	}

	for _, i := range p.open {
		p.out.Records[i].End = endNotRead
	}

	clear(p.open)
}

// setEnd takes the status and the bytes of the part that ends the request.
func (r *proxyRecordResponse) setEnd(end *proxyrecord.Record) {
	r.End, r.Status, r.Bytes = endRecorded, new(end.Status), new(end.Bytes)
}
