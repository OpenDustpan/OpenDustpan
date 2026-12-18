package dustpan

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/secret"
)

// sweepReportStore is the runner.SweepReportStore over the blob store, the
// secret service, the durable store and the sweep store. It writes the
// encrypted report under a per-attempt key that the server builds, then calls
// ScanStore.CompleteScan, which ends the claim and the sweep in one
// transaction. It deletes its own staged blob when any step fails.
type sweepReportStore struct {
	blobs      blob.Store
	secrets    *secret.Service
	scans      unmanaged.ScanStore
	operations sweepOperationReader
	pools      runner.PoolStore
	denials    *sweepDenials
	log        *slog.Logger
}

// sweepOperationReader reads the operation of a claim, whose Key is the sweep
// ID. durable.Store implements it.
type sweepOperationReader interface {
	Get(ctx context.Context, id durable.ID) (durable.Operation, error)
}

var _ runner.SweepReportStore = (*sweepReportStore)(nil)

// sweepReportPorts are the stores that a sweepReportStore reads and writes.
type sweepReportPorts struct {
	blobs      blob.Store
	secrets    *secret.Service
	scans      unmanaged.ScanStore
	operations sweepOperationReader
	pools      runner.PoolStore
}

// newSweepReportStore returns the report store of the sweeps.
func newSweepReportStore(ports sweepReportPorts, denials *sweepDenials) *sweepReportStore {
	return &sweepReportStore{
		blobs: ports.blobs, secrets: ports.secrets, scans: ports.scans, operations: ports.operations,
		pools: ports.pools, denials: denials, log: denials.log,
	}
}

// StoreSweepReport reads the report from r, checks its bounds and its scopes,
// writes it encrypted under a per-attempt key, and ends the claim and the sweep
// with CompleteScan. It deletes the staged blob when any step fails.
func (s *sweepReportStore) StoreSweepReport(
	ctx context.Context, c durable.Claim, fence namespace.Fence, r io.Reader,
) error {
	// The claim carries the operation ID. The sweep ID is the key of the
	// operation.
	op, err := s.operations.Get(ctx, c.Operation)
	if err != nil {
		// The sweep ID is not known yet. The denial writer finds the namespace
		// of the sweep from the claim, or writes to the installation scope.
		s.denials.record(ctx, fence, "", c, "the operation of the report is not readable")

		return fmt.Errorf("read the sweep of the report: %w", err)
	}

	// The claim must be the live claim of the operation before the server
	// writes a byte. CompleteScan checks the claim again in its transaction, as
	// a layer that does not rely on this read: the claim can end between this
	// read and the completion.
	if claimErr := checkLiveClaim(op, c, s.denials.now()); claimErr != nil {
		// The denial entry needs no live claim: it goes through the audit
		// store with the fence only.
		s.denials.record(ctx, fence, op.Key, c, "the claim of the report is not the live claim")

		return claimErr
	}

	sweep, err := s.scans.Scan(ctx, fence.Namespace, op.Key)
	if err != nil {
		s.denials.record(ctx, fence, op.Key, c, "the sweep of the report is not readable")

		return fmt.Errorf("read the sweep of the report: %w", err)
	}

	// Defense in depth: the claimer checks the purpose and the fence in its
	// claim transaction; this check stays so that a report under a live claim
	// whose pool left the sweep purpose or the namespace still fails, with the
	// rule of CheckSweepClaim. It does not rely on the claim check.
	if poolErr := s.checkSweepPool(ctx, op, fence); poolErr != nil {
		s.failSweep(ctx, fence, sweep.ID, c, refusalReason(poolErr))

		return poolErr
	}

	target, err := s.claimedTarget(ctx, fence, sweep, c)
	if err != nil {
		return err
	}

	key, err := stagedKey(fence.Namespace, sweep.ID, c)
	if err != nil {
		// A bad staged key fails the sweep under the live claim and writes its
		// fail entry, as the write refusal path does. The fail names the key of
		// the operation, the ID that the sweep store was asked for, and not the
		// ID of the row that made the key not valid.
		s.failSweep(ctx, fence, op.Key, c, refusalReason(err))

		return err
	}

	// The data key of the report is the scope of the stored sweep and its
	// operation, never a value of the request.
	scope, err := sweepReportScope(sweep, op)
	if err != nil {
		s.failSweep(ctx, fence, op.Key, c, refusalReason(err))

		return err
	}

	scopes, err := s.write(ctx, reportInput{
		key: key, scope: scope, reader: r, target: target,
	})
	if errors.Is(err, unmanaged.ErrInvalidReport) && !errors.Is(err, runner.ErrInvalid) {
		// The runner protocol answers runner.ErrInvalid with 400.
		err = fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	if err != nil {
		// A refused report fails the sweep under the live claim, so the claim
		// does not stay open until its lease ends and the sweep does not stay
		// running, and the staged blob goes away. The caller gets the error of
		// the refusal.
		s.failSweep(ctx, fence, sweep.ID, c, refusalReason(err))
		s.drop(ctx, key)

		return err
	}

	// If the context was canceled during the write, fail the sweep and drop
	// the staged blob. The failSweep uses context.WithoutCancel so it can
	// complete even when the original context is canceled.
	if ctx.Err() != nil {
		s.failSweep(ctx, fence, sweep.ID, c, refusalReason(ctx.Err()))
		s.drop(ctx, key)

		return fmt.Errorf("store the sweep report: %w", ctx.Err())
	}

	return s.complete(ctx, reportDone{sweep: sweep.ID, claim: c, fence: fence, key: key, scopes: scopes})
}

// reportDone is the end of an accepted report: the sweep, the claim under
// which it ran, the fence, the stored key and the scopes of the header.
type reportDone struct {
	sweep  string
	claim  durable.Claim
	fence  namespace.Fence
	key    string
	scopes []unmanaged.ReportScope
}

// OpenSweepReport opens the stored report of the sweep of the operation in the
// namespace. The data key scope comes from the stored rows of the sweep and
// its operation, so a report sealed for one operation does not open as another.
// The caller closes the reader.
func (s *sweepReportStore) OpenSweepReport(
	ctx context.Context, ns namespace.Name, operation durable.ID,
) (io.ReadCloser, error) {
	fence := s.openFence(ctx, ns, operation)
	claim := durable.Claim{Owner: "", Operation: operation, Token: 0, ExpiresAt: time.Time{}}

	op, err := s.operations.Get(ctx, operation)
	if err != nil {
		s.denials.record(ctx, fence, "", claim, "the operation of the report is not readable")

		return nil, fmt.Errorf("read the operation of the report: %w", err)
	}

	claim = durable.Claim{
		Owner: op.Claim.Owner, Operation: operation, Token: op.Claim.Token, ExpiresAt: time.Time{},
	}

	sweep, err := s.scans.Scan(ctx, ns, op.Key)
	if err != nil {
		s.denials.record(ctx, fence, op.Key, claim, "the sweep of the report is not readable")

		return nil, fmt.Errorf("read the sweep of the report: %w", err)
	}

	scope, err := sweepReportScope(sweep, op)
	if err != nil {
		s.denials.record(ctx, fence, sweep.ID, claim, refusalReason(err))

		return nil, err
	}

	key, err := s.scans.ScanReportKey(ctx, sweep.Namespace, sweep.ID)
	if err != nil {
		s.denials.record(ctx, fence, sweep.ID, claim, "the report key is not readable")

		return nil, fmt.Errorf("read the report key: %w", err)
	}

	if err = openReportKeyCheck(key); err != nil {
		s.denials.record(ctx, fence, sweep.ID, claim, refusalReason(err))

		return nil, err
	}

	r, err := s.openReport(ctx, scope, key)
	if err != nil {
		s.denials.record(ctx, fence, sweep.ID, claim, "the report cannot be opened")

		return nil, err
	}

	return r, nil
}

// openFence returns the current fence of the namespace of the sweep for the
// open path. When the home is not known, it returns the namespace of the
// request with no version, and the denial writer routes the entry by its own
// rules.
func (s *sweepReportStore) openFence(ctx context.Context, ns namespace.Name, operation durable.ID) namespace.Fence {
	if s.denials.home != nil {
		claim := durable.Claim{Owner: "", Operation: operation, Token: 0, ExpiresAt: time.Time{}}
		if own, ok := s.denials.home.of(ctx, claim); ok {
			return own
		}
	}

	return namespace.Fence{Namespace: ns, FailoverVersion: 0}
}

// openReportKeyCheck refuses a report key that is not a blob key. The key comes
// from the stored sweep row.
func openReportKeyCheck(key string) error {
	if _, err := blob.ParseKey(key); err != nil {
		return fmt.Errorf("%w: %w", unmanaged.ErrInvalidReport, err)
	}

	return nil
}

// complete ends the claim and the sweep with the event uploaded. It drops the
// staged blob and writes a denial entry when the completion fails.
func (s *sweepReportStore) complete(ctx context.Context, done reportDone) error {
	fence, c := done.fence, done.claim

	_, err := s.scans.CompleteScan(ctx, unmanaged.ScanCompletion{
		Namespace: fence.Namespace,
		ID:        done.sweep,
		Claim:     c,
		Event:     unmanaged.ScanEventUploaded,
		ReportKey: done.key,
		Update:    unmanaged.ScanUpdate{Scopes: done.scopes, Counts: nil, Reason: ""},
	}, fence, sweepReportEntry(fence.Namespace, done.sweep, c))
	if err != nil {
		s.drop(ctx, done.key)

		// CompleteScan rolled back its own entry, so the denial goes in a write
		// of its own.
		s.denials.record(ctx, fence, done.sweep, c, "the completion of the report failed")

		return fmt.Errorf("complete the sweep of the report: %w", err)
	}

	return nil
}

// checkLiveClaim returns durable.ErrClaimLost when c is not the claim that op
// holds now: a claim that ended, a takeover under another token, or a claim of
// another owner or operation. It also refuses a claim whose stored lease is not
// after now, and a stored claim with no expiry. A stale claim then writes no
// blob.
func checkLiveClaim(op durable.Operation, c durable.Claim, now time.Time) error {
	held := op.Claim
	if held.Token == 0 || held.Token != c.Token || held.Owner != c.Owner || held.Operation != c.Operation {
		return fmt.Errorf("%w: the claim of the report is not the live claim of the sweep", durable.ErrClaimLost)
	}

	// Fail closed: a lease that expired, or that carries no expiry, is lost. The
	// check reads the stored lease: the caller's copy of the claim is untrusted.
	// CompleteScan checks the expiry again on the clock of the store; this check
	// stays so that no byte of the report is written under an expired claim.
	if !held.ExpiresAt.After(now) {
		return fmt.Errorf("%w: the claim of the report expired", durable.ErrClaimLost)
	}

	return nil
}

// checkSweepPool returns durable.ErrClaimLost when the pool of the claim is
// no longer a pool of the namespace of the sweep with the sweep purpose. The
// pool ID comes from the kind of the stored operation, never from the request.
// It applies runner.CheckSweepPool, the pool rule of CheckSweepClaim.
func (s *sweepReportStore) checkSweepPool(
	ctx context.Context, op durable.Operation, fence namespace.Fence,
) error {
	// Defense in depth: the pool store refuses an unknown or empty pool ID too.
	// This check stays so that a kind that is not a sweep kind never reaches
	// the pool store, and it does not rely on that layer.
	poolID, err := runner.SweepPoolID(op.Kind)
	if err != nil {
		return fmt.Errorf("%w: %w", durable.ErrClaimLost, err)
	}

	pool, err := s.pools.Pool(ctx, poolID)
	if err != nil {
		return fmt.Errorf("%w: the pool of the claim is not readable: %w", durable.ErrClaimLost, err)
	}

	if err := runner.CheckSweepPool(pool, fence); err != nil {
		return fmt.Errorf("%w: %w", durable.ErrClaimLost, err)
	}

	return nil
}

// reportInput is one report write: the staged key, the data key scope, the
// stream and the target whose scopes bound it.
type reportInput struct {
	key    string
	scope  secret.Scope
	reader io.Reader
	target unmanaged.Target
}

// sweepReportScope returns the data key scope of the report of a sweep: the
// namespace of the stored sweep and its operation. Both come from stored rows.
// A request never names them.
func sweepReportScope(sweep unmanaged.Scan, op durable.Operation) (secret.Scope, error) {
	// Defense in depth: the callers read the operation of the sweep by its
	// claim; this check stays so that a new caller cannot seal or open a report
	// of one sweep under the operation of another.
	if op.Key != sweep.ID {
		return secret.Scope{}, fmt.Errorf("%w: the operation is not the operation of the sweep", runner.ErrInvalid)
	}

	scope, err := secret.NewScope(sweep.Namespace, string(op.ID))
	if err != nil {
		return secret.Scope{}, fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	return scope, nil
}

// openReport reads the blob of key and opens it under scope. A blob sealed
// under another scope fails closed with secret.ErrDecrypt.
func (s *sweepReportStore) openReport(ctx context.Context, scope secret.Scope, key string) (io.ReadCloser, error) {
	blobKey, err := blob.ParseKey(key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", unmanaged.ErrNotFound, err)
	}

	stored, err := s.blobs.Get(ctx, blobKey)
	if err != nil {
		return nil, fmt.Errorf("read the sweep report blob: %w", err)
	}

	opened, err := s.secrets.OpenStream(ctx, scope, []byte(key), stored)
	if err != nil {
		if closeErr := stored.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}

		return nil, fmt.Errorf("open the sweep report: %w", err)
	}

	return &closingReader{opened: opened, source: stored}, nil
}

// closingReader reads the opened report and closes the blob reader with it.
type closingReader struct {
	opened io.ReadCloser
	source io.Closer
}

// Read reads the plaintext of the report.
func (c *closingReader) Read(p []byte) (int, error) {
	n, err := c.opened.Read(p)
	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		return n, io.EOF
	default:
		return n, fmt.Errorf("read the sweep report: %w", err)
	}
}

// Close closes both readers and returns the first error.
func (c *closingReader) Close() error {
	err := c.opened.Close()
	if sourceErr := c.source.Close(); err == nil {
		err = sourceErr
	}

	return err
}

// readAndCheckHeader reads the first line of the report, at most
// MaxLineBytes, and checks it against the target before the blob write
// starts. It returns the checked line with its newline and the rest of the
// stream. A bad header creates no blob.
func readAndCheckHeader(r io.Reader, target unmanaged.Target) ([]byte, io.Reader, error) {
	br := bufio.NewReaderSize(r, unmanaged.MaxLineBytes)

	raw, err := br.ReadSlice('\n')

	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, nil, fmt.Errorf(
			"%w: a line is above %d bytes", runner.ErrReportTooLarge, unmanaged.MaxLineBytes,
		)
	case err != nil && !errors.Is(err, io.EOF):
		return nil, nil, fmt.Errorf("read the sweep report: %w", err)
	}

	line := bytes.TrimSuffix(raw, []byte("\n"))
	if len(line) == 0 {
		return nil, nil, errNoReportHeader
	}

	header, err := unmanaged.ParseHeader(line)
	if err != nil {
		return nil, nil, err
	}

	if scopeErr := unmanaged.CheckHeaderScopes(target.Scopes, header.Scopes); scopeErr != nil {
		return nil, nil, scopeErr
	}

	return bytes.Clone(raw), br, nil
}

// write reads the report from the input stream under the bounds and the scope
// rules, and writes it encrypted under the staged key. It returns the scopes
// of the header. It drops the staged blob when a step fails.
func (s *sweepReportStore) write(ctx context.Context, in reportInput) ([]unmanaged.ReportScope, error) {
	// Defense in depth: stagedKey checks the key when it builds it, and the blob
	// store and CompleteScan check it too; this check stays so that a new caller
	// of write cannot store a blob under a key that is not a blob key.
	blobKey, err := blob.ParseKey(in.key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	// The header is read and checked before the blob write starts, so a bad
	// header creates no blob. The checker then reads the checked header line
	// and the rest of the stream once while the blob store reads the sealed
	// stream, so the server holds at most one line of the report in memory. A
	// failed check fails the read, so the write fails and the blob is dropped.
	headerLine, rest, err := readAndCheckHeader(in.reader, in.target)
	if err != nil {
		return nil, err
	}

	combined := io.MultiReader(bytes.NewReader(headerLine), rest)
	checked := newReportReader(combined, in.target, unmanaged.MaxReportBytes, unmanaged.MaxReportRecords)

	sealed, err := s.secrets.SealStream(ctx, in.scope, []byte(in.key), checked)
	if err != nil {
		return nil, fmt.Errorf("seal the sweep report: %w", err)
	}

	stored := &eofReader{r: sealed, eof: false}

	if err := s.blobs.Put(ctx, blobKey, stored); err != nil {
		s.drop(ctx, in.key)

		if checked.err != nil {
			return nil, checked.err
		}

		return nil, fmt.Errorf("write the sweep report blob: %w", err)
	}

	// Defense in depth: a failed check fails the read and the write above;
	// this check stays so that a blob store that stops before the end of the
	// sealed stream cannot keep a part of a report as the report.
	if !checked.finished() || !stored.eof {
		s.drop(ctx, in.key)

		return nil, fmt.Errorf("%w: the blob store did not read the report to its end", unmanaged.ErrInvalidReport)
	}

	return checked.parser.header.Scopes, nil
}

// eofReader records that its caller read r to its end.
type eofReader struct {
	r   io.Reader
	eof bool
}

// Read reads from r and records the end of the stream.
func (e *eofReader) Read(b []byte) (int, error) {
	n, err := e.r.Read(b)

	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		e.eof = true

		return n, io.EOF
	default:
		return n, fmt.Errorf("read the sealed sweep report: %w", err)
	}
}

// errNoReportHeader is the refusal of a report whose first line is not a
// header.
var errNoReportHeader = fmt.Errorf("%w: the first line is not a header", unmanaged.ErrInvalidReport)

// reportReader checks a report line by line while a caller reads it, and gives
// the caller the bytes of each line only after the line passed its checks. A
// failed check, a read error or a bound gives an error to the caller and keeps
// it in err.
type reportReader struct {
	br      *bufio.Reader
	parser  reportParser
	pending []byte
	done    bool
	err     error
}

// newReportReader returns a checking reader over r for the target, with the
// byte and record bounds.
func newReportReader(r io.Reader, target unmanaged.Target, maxBytes int64, maxRecords int) *reportReader {
	return &reportReader{
		br: bufio.NewReaderSize(r, unmanaged.MaxLineBytes),
		parser: reportParser{
			target: target, header: unmanaged.ReportHeader{Format: "", Scopes: nil, Version: 0},
			headerSeen: false, records: 0, seen: 0, maxBytes: maxBytes, maxRecords: maxRecords,
		},
		pending: nil, done: false, err: nil,
	}
}

// Read gives the bytes of the checked lines of the report.
func (r *reportReader) Read(b []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}

		if r.done {
			return 0, io.EOF
		}

		line, done, err := r.parser.next(r.br)
		if err != nil {
			r.err = err

			return 0, err
		}

		r.pending, r.done = line, done
	}

	n := copy(b, r.pending)
	r.pending = r.pending[n:]

	return n, nil
}

// finished reports whether the reader gave every byte of a report that passed
// all checks.
func (r *reportReader) finished() bool {
	return r.err == nil && r.done && len(r.pending) == 0 && r.parser.headerSeen
}

// reportParser checks the lines of one report: its size, the header and each
// record.
type reportParser struct {
	target     unmanaged.Target
	header     unmanaged.ReportHeader
	headerSeen bool
	records    int
	seen       int64
	maxBytes   int64
	maxRecords int
}

// next reads and checks one line of the report: the header for the first
// line, a record for any other line. It returns a copy of the line with its
// newline, and true at the end of the stream. It returns
// runner.ErrReportTooLarge past a bound and unmanaged.ErrInvalidReport for a
// malformed line, a scope outside the target or a report with no header.
func (p *reportParser) next(br *bufio.Reader) ([]byte, bool, error) {
	raw, err := br.ReadSlice('\n')
	p.seen += int64(len(raw))

	switch {
	case p.seen > p.maxBytes:
		return nil, false, fmt.Errorf("%w: the report is above %d bytes", runner.ErrReportTooLarge, p.maxBytes)
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, false, fmt.Errorf(
			"%w: a line is above %d bytes", runner.ErrReportTooLarge, unmanaged.MaxLineBytes,
		)
	case err != nil && !errors.Is(err, io.EOF):
		return nil, false, fmt.Errorf("read the sweep report: %w", err)
	}

	eof := errors.Is(err, io.EOF)
	line := bytes.Clone(raw)

	if checkErr := p.check(bytes.TrimSuffix(line, []byte("\n"))); checkErr != nil {
		return nil, false, checkErr
	}

	if eof && !p.headerSeen {
		return nil, false, errNoReportHeader
	}

	return line, eof, nil
}

// check checks one line without its newline. The first line must be the
// header; an empty line after the header is skipped.
func (p *reportParser) check(line []byte) error {
	if !p.headerSeen {
		if len(line) == 0 {
			return errNoReportHeader
		}

		return p.parseHeader(line)
	}

	if len(line) == 0 {
		return nil
	}

	return p.parseRecord(line)
}

// parseHeader checks the header line and keeps its scopes.
func (p *reportParser) parseHeader(line []byte) error {
	header, err := unmanaged.ParseHeader(line)
	if err != nil {
		return err
	}

	if scopeErr := unmanaged.CheckHeaderScopes(p.target.Scopes, header.Scopes); scopeErr != nil {
		return scopeErr
	}

	p.header = header
	p.headerSeen = true

	return nil
}

// parseRecord checks one record line and counts it.
func (p *reportParser) parseRecord(line []byte) error {
	if _, _, recErr := unmanaged.ParseRecord(line); recErr != nil {
		return recErr
	}

	p.records++

	if p.records > p.maxRecords {
		return fmt.Errorf("%w: the report is above %d records", runner.ErrReportTooLarge, p.maxRecords)
	}

	return nil
}

// drop deletes the staged blob of key. A delete that fails is only logged:
// the blob is garbage for a reaper, and the sweep is already failed.
func (s *sweepReportStore) drop(ctx context.Context, key string) {
	ctx = context.WithoutCancel(ctx)

	blobKey, err := blob.ParseKey(key)
	if err != nil {
		return
	}

	if err := s.blobs.Delete(ctx, blobKey); err != nil {
		s.log.WarnContext(ctx, "staged sweep report blob remains for the sweep",
			slog.String("key", key), slog.String("error", err.Error()))
	}
}

// claimedTarget returns the target of the sweep under the live claim c. A
// sweep whose target is gone or cannot be read has no scopes to check the
// report against. The report is then refused before the server reads a byte,
// the sweep fails under the live claim and a denial entry is written, so the
// claim does not stay open until its lease ends and the sweep does not stay
// running.
func (s *sweepReportStore) claimedTarget(
	ctx context.Context, fence namespace.Fence, sweep unmanaged.Scan, c durable.Claim,
) (unmanaged.Target, error) {
	target, err := s.targetOf(ctx, fence.Namespace, sweep)
	if err != nil {
		s.failSweep(ctx, fence, sweep.ID, c, refusalReason(err))
		s.denials.record(ctx, fence, sweep.ID, c, "the target of the sweep is not readable")

		return unmanaged.Target{}, err
	}

	return target, nil
}

// targetOf returns the target of the sweep, whose scopes bound the report.
func (s *sweepReportStore) targetOf(
	ctx context.Context, ns namespace.Name, sweep unmanaged.Scan,
) (unmanaged.Target, error) {
	// Defense in depth: the store refuses to decode a cloud sweep without a
	// valid target ID, and no stored target has an empty ID; this check stays
	// so that a sweep without a target ID matches no target, also when a
	// store or a fake does not apply those rules.
	if !unmanaged.ValidTargetID(sweep.TargetID) {
		return unmanaged.Target{}, fmt.Errorf("%w: the sweep %q names no target ID", unmanaged.ErrNotFound, sweep.ID)
	}

	targets, err := s.scans.Targets(ctx, ns)
	if err != nil {
		return unmanaged.Target{}, fmt.Errorf("read the targets of the sweep: %w", err)
	}

	// A target that a person deleted and made again with the same name is
	// another target: the sweep names its target by the stable ID.
	for i := range targets {
		if targets[i].ID == sweep.TargetID {
			return targets[i], nil
		}
	}

	return unmanaged.Target{}, fmt.Errorf("%w: target %q of the sweep", unmanaged.ErrNotFound, sweep.Target)
}

// stagedKey returns the per-attempt blob key of the report: the sweep prefix,
// the claim token, the operation and a random value that the server makes for
// this call. Two uploads under one claim write two keys, so a call deletes only
// a blob that it wrote itself.
func stagedKey(ns namespace.Name, sweep string, c durable.Claim) (string, error) {
	attempt := fmt.Sprintf("%d-%s-%s", c.Token, c.Operation, ident.NewID("a"))
	key := unmanaged.SweepReportPrefix(ns.String(), sweep) + attempt

	// Defense in depth: write checks the key again before it stores a blob, and
	// the blob store and CompleteScan check it too; this check stays so that a
	// new caller of stagedKey cannot use a key that is not a blob key.
	if _, err := blob.ParseKey(key); err != nil {
		return "", fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	return key, nil
}

// sweepReportEntry is the audit entry of an uploaded report: it names the
// runner (the claim owner), the operation and the token.
func sweepReportEntry(ns namespace.Name, sweep string, c durable.Claim) audit.Entry {
	return sweepClaimEntry("runner.sweep.report", ns, sweep, c)
}

// sweepFailEntry is the audit entry of a sweep that a refused report fails: it
// names the runner (the claim owner), the operation, the token and the class
// of the refusal, with the outcome of a failure.
func sweepFailEntry(ns namespace.Name, sweep string, c durable.Claim, reason string) audit.Entry {
	e := sweepReportEntry(ns, sweep, c)
	e.Outcome = audit.OutcomeFailure
	e.Reason = reason

	return e
}

// refusalReason names the class of a refused report for the fail entry and
// the completion. The sentences are fixed, so a hostile report cannot put its
// bytes into the audit log. The log of the server holds the error itself.
func refusalReason(err error) string {
	switch {
	case errors.Is(err, runner.ErrReportTooLarge):
		return "the report is above its bound"
	case errors.Is(err, runner.ErrInvalid) || errors.Is(err, unmanaged.ErrInvalidReport):
		return "the report is not valid"
	default:
		return "the report write failed"
	}
}

// failSweep ends the sweep with the event fail under the live claim after a
// refused report, so the claim does not stay open until its lease ends and
// the sweep does not stay running. A completion that fails writes a denial
// entry: the claim then ends at its lease, and the sweep stays running for an
// operator.
func (s *sweepReportStore) failSweep(
	ctx context.Context, fence namespace.Fence, sweep string, c durable.Claim, reason string,
) {
	ctx = context.WithoutCancel(ctx)

	_, err := s.scans.CompleteScan(ctx, unmanaged.ScanCompletion{
		Namespace: fence.Namespace,
		ID:        sweep,
		Claim:     c,
		Event:     unmanaged.ScanEventFail,
		ReportKey: "",
		Update:    unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: reason},
	}, fence, sweepFailEntry(fence.Namespace, sweep, c, reason))
	if err != nil {
		s.log.WarnContext(ctx, "fail of the sweep after a refused report",
			slog.String("sweep", sweep), slog.String("reason", reason), slog.Any("error", err))

		// The denial writer sends a stale own fence to the installation scope and
		// a foreign fence to the namespace of the sweep. Any other refusal of the
		// fail (a lost claim, a move that is not valid, a sweep that is gone)
		// writes its denial through the denial writer, so that no refusal is
		// dropped.
		why := "the fail of the sweep was refused: " + reason
		s.denials.record(ctx, fence, sweep, c, why)
	}
}

// sweepScopeReader is the runner.SweepScopeReader over the runner pool store
// and the namespace service. It reads the stored purpose of the pool, never a
// purpose that the request carries.
type sweepScopeReader struct {
	pools      runner.PoolStore
	namespaces *namespace.Service
}

var _ runner.SweepScopeReader = (*sweepScopeReader)(nil)

// newSweepScopeReader returns the scope reader of the sweeps.
func newSweepScopeReader(pools runner.PoolStore, namespaces *namespace.Service) *sweepScopeReader {
	return &sweepScopeReader{pools: pools, namespaces: namespaces}
}

// Scope returns the pool that kind names and the current fence of its
// namespace. It returns runner.ErrInvalid for a kind that names no pool.
func (s *sweepScopeReader) Scope(ctx context.Context, kind durable.Kind) (runner.Pool, namespace.Fence, error) {
	id, ok := strings.CutPrefix(string(kind), runner.SweepKindPrefix)
	if !ok || id == "" {
		return runner.Pool{}, namespace.Fence{}, fmt.Errorf("%w: kind %q is not a sweep kind", runner.ErrInvalid, kind)
	}

	pool, err := s.pools.Pool(ctx, id)
	if err != nil {
		return runner.Pool{}, namespace.Fence{}, fmt.Errorf("read the sweep pool: %w", err)
	}

	fence, err := s.currentFence(ctx, pool.Namespace)
	if err != nil {
		return runner.Pool{}, namespace.Fence{}, err
	}

	return pool, fence, nil
}

// Fence returns the current fence of the namespace called name.
func (s *sweepScopeReader) Fence(ctx context.Context, name namespace.Name) (namespace.Fence, error) {
	return s.currentFence(ctx, name)
}

// currentFence returns the current fence of the namespace called name.
func (s *sweepScopeReader) currentFence(ctx context.Context, name namespace.Name) (namespace.Fence, error) {
	ns, err := s.namespaces.Get(ctx, name)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read the namespace of the sweep: %w", err)
	}

	return ns.Fence(), nil
}
