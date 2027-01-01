package metrics

import (
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Adapter labels for the request metrics. The middleware maps each request
// to one of these from the adapter that registered its route pattern. It
// never uses the path itself as a label.
const (
	AdapterPulumi    = "pulumi"
	AdapterOpenTofu  = "opentofu"
	AdapterInventory = "inventory"
	AdapterServer    = "server"
)

// UnmatchedRoute is the route label for a request that matches no pattern.
// It is fixed, so scans cannot grow the label set.
const UnmatchedRoute = "unmatched"

// Series caps for the request families. The route label holds one registered
// pattern per route, so a small cap fits the in-flight gauge, while the
// count and the duration cover every adapter, route, method and status.
const (
	maxRequestSeries = 1024
	maxInFlightCount = 16
	maxBuildCount    = 4
	// maxSinkSeries caps the series of the audit sink families: one per
	// configured sink.
	maxSinkSeries = MaxSinkSeries
	// maxSinkFailureReasons counts the reasons of
	// dustpan_audit_sink_failures_total: size, unreachable, write, read and
	// lease. The failure family holds one series per sink and reason, so
	// its cap is maxSinkSeries times this count: a failure on any sink is
	// never dropped.
	maxSinkFailureReasons = 5
	// maxReloadSeries holds one series for each reload result.
	maxReloadSeries = 2
	// maxSweepResults holds one series for each result of the inactivity
	// disable.
	maxSweepResults = 2
	// maxDeletedSweepResults holds one series for each outcome of the
	// retention sweep.
	maxDeletedSweepResults = 4
	// maxSignInCounterOperations holds one series for each operation of
	// the shared sign-in failure counter.
	maxSignInCounterOperations = 2
	// maxExchangeLimitResults holds one series for each result of the limit of
	// the token requests of the sign-in callbacks.
	maxExchangeLimitResults = 2
)

// Label names of the request families. No label holds a namespace, a
// principal, an access token or a unit name.
const (
	labelAdapter = "adapter"
	labelRoute   = "route"
	labelMethod  = "method"
	labelKind    = "kind"
	labelCode    = "code"
	labelVersion = "version"
	// labelSink names a configured audit sink, for example "siem". The
	// operator sets the name; it never holds an address or a secret.
	labelSink      = "sink"
	labelReason    = "reason"
	labelResult    = "result"
	labelOperation = "operation"
)

// Operations of the shared sign-in failure counter: the add of a miss and
// the prune of old windows.
const (
	SignInCounterAdd   = "add"
	SignInCounterPrune = "prune"
)

// Results of the limit of the token requests that run at once for one identity
// provider: a callback that had to wait, and one that got no place.
const (
	ExchangeLimitWaited  = "waited"
	ExchangeLimitRefused = "refused"
)

// Results of a reload of the configuration file (ADR 63 decision 5).
const (
	ReloadSuccess = "success"
	ReloadFailure = "failure"
)

// MaxSinkSeries is the count of sinks that the audit sink families label.
// The metrics of a sink past this count go to no series.
const MaxSinkSeries = 16

// ServerMetrics holds the request count, the request duration histogram,
// the requests in flight gauge, the build info, the process start time, the
// runtime gauges, the readiness failure counter (ADR 32 decision 5) and the
// audit append failure counter (ADR 41 decision 5), and the audit sink
// counters and the log sink drop counter (ADR 60 decisions 13 and 14). All
// names start with dustpan_. The middleware in dustpan.go records each
// request through ObserveRequest with the registered route pattern, never
// the path. Domain packages never import this package. Only dustpan.go and
// the HTTP middleware do (ADR 32 decision 9). It also holds the two
// families of the reload of the configuration file (ADR 63 decision 5),
// and counts the runs of the inactivity disable by result (ADR 53).
// It also holds the audit chain families: the scopes whose check failed,
// and the restores whose restored log failed the check. It also counts the
// blob deletes that wait, by reason.
//
// Create it with NewServerMetrics. It is safe for concurrent use.
type ServerMetrics struct {
	registry   *Registry
	requests   *Counter
	duration   *Histogram
	inFlight   *Gauge
	ready      *Counter
	audit      *Counter
	chain      *chainFamilies
	sinks      sinkFamilies
	reloads    *Counter
	reloadOK   *Gauge
	sweeps     *Counter
	deleted    *Counter
	blobWait   *Counter
	regSweep   *Counter
	regSweepAt *Gauge
	signin     *Counter
	exchange   *Counter
	gitHost    *Counter
	gitEvent   *Counter
	claimSkip  *Counter
	pollSkip   *Counter
	mtlsRefuse *Counter
}

// NewServerMetrics creates the request, build, process, runtime and
// readiness families in a new registry. version names the server release for
// dustpan_build_info; empty means dev. startedAt sets
// dustpan_process_start_time_seconds. It registers the runtime gauges from
// runtime/metrics and the counter of failed GET /health/ready probes.
func NewServerMetrics(version string, startedAt time.Time) *ServerMetrics {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}

	reg := NewRegistry()

	m := &ServerMetrics{
		registry: reg,
		requests: reg.NewCounter(
			"dustpan_http_requests_total",
			"HTTP requests by adapter, route, method and status.",
			[]string{labelAdapter, labelRoute, labelMethod, labelCode},
			maxRequestSeries,
		),
		duration: reg.NewHistogram(
			"dustpan_http_request_duration_seconds",
			"HTTP request duration in seconds by adapter, route and method.",
			[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
			[]string{labelAdapter, labelRoute, labelMethod},
			maxRequestSeries,
		),
		inFlight: reg.NewGauge(
			"dustpan_http_requests_in_flight",
			"HTTP requests in flight by adapter.",
			[]string{labelAdapter},
			maxInFlightCount,
		),
		ready: newReadinessCounter(reg),
		audit: reg.NewCounter(
			"dustpan_audit_append_failures_total",
			"Audit entries lost because the append failed.",
			nil,
			1,
		),
		chain: newChainFamilies(reg),
		sinks: newSinkFamilies(reg),
		reloads: reg.NewCounter(
			"dustpan_config_reloads_total",
			"Reloads of the configuration file by result.",
			[]string{labelResult},
			maxReloadSeries,
		),
		reloadOK: reg.NewGauge(
			"dustpan_config_last_reload_success",
			"1 when the last reload of the configuration file succeeded, else 0.",
			nil,
			1,
		),
		sweeps:     newSweepCounter(reg),
		deleted:    newDeletedSweepCounter(reg),
		blobWait:   newBlobDeleteWaitCounter(reg),
		regSweep:   newRegistrySweepCounter(reg),
		regSweepAt: newRegistrySweepRunGauge(reg),
		signin:     newSignInCounterErrors(reg),
		exchange:   newExchangeLimitCounter(reg),
		gitHost:    newGitHostRefusedCounter(reg),
		gitEvent:   newGitHostEventRejectedCounter(reg),
		claimSkip:  newClaimPollSkippedCounter(reg),
		pollSkip:   newPollSkippedJobsCounter(reg),
		mtlsRefuse: newMtlsRefusedCounter(reg),
	}

	// The configuration that the server started with is valid, so the gauge
	// starts at 1: an alert on 0 fires only after a failed reload.
	m.reloadOK.Set(1, []string{}...)

	reg.NewGauge("dustpan_build_info", "Server build info.", []string{labelVersion}, maxBuildCount).Set(1, version)
	registerProcessMetrics(reg, startedAt)

	return m
}

func registerProcessMetrics(reg *Registry, startedAt time.Time) {
	start := reg.NewGauge("dustpan_process_start_time_seconds", "Process start time in seconds.", nil, 1)
	start.Set(float64(startedAt.Unix()), []string{}...)

	reg.RegisterFunc("dustpan_go_goroutines", "Goroutine count.", Goroutines)
	reg.RegisterFunc("dustpan_go_heap_bytes", "Live heap size in bytes.", HeapBytes)
	reg.RegisterFunc("dustpan_go_gc_cycles_total", "Completed garbage collection cycles.", GCCycles)
}

// Registry returns the registry that holds every family.
func (m *ServerMetrics) Registry() *Registry {
	return m.registry
}

// Write writes the registry in the Prometheus text format. The metrics route
// of issue #165 reads through this method without importing this package.
func (m *ServerMetrics) Write(w io.Writer) error {
	return m.registry.Write(w)
}

// ObserveRequest records one finished request. adapter is one of the Adapter
// constants, route is the registered ServeMux pattern or UnmatchedRoute,
// method is the HTTP method and code is the status. duration is the time the
// handler took. It normalizes an empty or unknown adapter to server and an
// empty or bare-prefix route to UnmatchedRoute, so no path leaks into a label.
func (m *ServerMetrics) ObserveRequest(adapter, route, method string, code int, duration time.Duration) {
	adapter = NormalizeAdapter(adapter)
	route = NormalizeRoute(route)
	if method == "" {
		method = "UNKNOWN"
	}

	m.requests.Inc(adapter, route, method, strconv.Itoa(code))
	m.duration.Observe(duration.Seconds(), adapter, route, method)
}

// IncInFlight adds one to the in-flight gauge of adapter. The middleware
// calls it before the next handler runs, with the label of the route that the
// root mux matches. The gauge has no route label.
func (m *ServerMetrics) IncInFlight(adapter string) {
	m.inFlight.Inc(NormalizeAdapter(adapter))
}

// DecInFlight subtracts one from the in-flight gauge of adapter. The caller
// must pass the same adapter value as IncInFlight.
func (m *ServerMetrics) DecInFlight(adapter string) {
	m.inFlight.Dec(NormalizeAdapter(adapter))
}

// IncReadinessFailure adds one to the readiness failure counter. The GET
// /health/ready probe calls it when a readiness check fails.
func (m *ServerMetrics) IncReadinessFailure() {
	m.ready.Inc()
}

// ReadinessFailures returns the readiness failure counter, so the readiness
// probe can count on the same registry as the request families.
func (m *ServerMetrics) ReadinessFailures() *Counter {
	return m.ready
}

// IncAuditAppendFailure adds one to the audit append failure counter. The
// Pulumi decrypt audit routes call it when the audit append fails: the
// request still answers 204, so the counter is the only record of the lost
// entry besides the log line. Operators alert when it is above zero.
func (m *ServerMetrics) IncAuditAppendFailure() {
	m.audit.Inc()
}

// chainInvalidHelp is the help text of dustpan_audit_chain_invalid.
const chainInvalidHelp = "Audit scopes whose chain or checkpoints did not match in the last scheduled check."

// SetAuditChainInvalid sets the count of audit scopes whose chain check
// failed in the last scheduled check, for a server that reads no stored
// result. No label names a scope. Operators alert when it is above zero.
func (m *ServerMetrics) SetAuditChainInvalid(scopes int) {
	m.chain.local.Store(int64(scopes))
}

// SetAuditChainInvalidSource makes dustpan_audit_chain_invalid read fn at
// scrape time, instead of the count that SetAuditChainInvalid sets. The
// server passes a read of the stored result of the check, so each instance
// exports the value of the instance that ran the check. fn must be cheap and
// safe for concurrent use.
func (m *ServerMetrics) SetAuditChainInvalidSource(fn func() int) {
	m.chain.source.Store(&fn)
}

// IncAuditChainCheckError adds one to the count of audit chain checks
// that could not check every scope, because a read or a checkpoint write
// failed. Such a scope does not count in dustpan_audit_chain_invalid.
// Operators alert when it increases on each check.
func (m *ServerMetrics) IncAuditChainCheckError() {
	m.chain.checkErr.Inc()
}

// IncAuditChainReadError adds one to the count of scrapes that could not read
// the stored check result. The gauge exports 1 for such a scrape, so this
// counter tells a database fault from a scope that does not match.
func (m *ServerMetrics) IncAuditChainReadError() {
	m.chain.readErr.Inc()
}

// chainFamilies holds the audit chain families: the count of scopes whose
// check failed, the count of checks that could not check every scope, the
// count of scrapes that could not read the stored result, and the count of
// restores whose restored log failed the check.
type chainFamilies struct {
	// local is the count that SetAuditChainInvalid sets. source, when set,
	// replaces it at scrape time.
	local      atomic.Int64
	source     atomic.Pointer[func() int]
	checkErr   *Counter
	readErr    *Counter
	restoreBad *Counter
}

// invalid answers the value of dustpan_audit_chain_invalid at scrape time.
func (f *chainFamilies) invalid() float64 {
	if fn := f.source.Load(); fn != nil {
		return float64((*fn)())
	}

	return float64(f.local.Load())
}

// newChainFamilies registers the audit chain families in reg.
func newChainFamilies(reg *Registry) *chainFamilies {
	f := &chainFamilies{
		local:      atomic.Int64{},
		source:     atomic.Pointer[func() int]{},
		checkErr:   newChainCheckErrorCounter(reg),
		readErr:    newChainReadErrorCounter(reg),
		restoreBad: newRestoreCheckCounter(reg),
	}

	reg.RegisterFunc("dustpan_audit_chain_invalid", chainInvalidHelp, f.invalid)

	return f
}

// newChainCheckErrorCounter registers
// dustpan_audit_chain_check_errors_total in reg.
func newChainCheckErrorCounter(reg *Registry) *Counter {
	c := reg.NewCounter("dustpan_audit_chain_check_errors_total",
		"Audit chain checks that could not check every scope because a call failed.", nil, 1)

	// The series starts at 0, so an alert on increase() sees the first
	// error.
	c.Add(0, []string{}...)

	return c
}

// newChainReadErrorCounter registers dustpan_audit_chain_read_errors_total in
// reg.
func newChainReadErrorCounter(reg *Registry) *Counter {
	c := reg.NewCounter("dustpan_audit_chain_read_errors_total",
		"Scrapes that could not read the stored audit chain check result.", nil, 1)

	// The series starts at 0, so an alert on increase() sees the first
	// error.
	c.Add(0, []string{}...)

	return c
}

// newRestoreCheckCounter registers dustpan_audit_restore_check_failures_total
// in reg.
func newRestoreCheckCounter(reg *Registry) *Counter {
	c := reg.NewCounter("dustpan_audit_restore_check_failures_total",
		"Restores whose restored audit log failed the chain check.", nil, 1)

	// The series starts at 0, so an alert on increase() sees the first
	// failure.
	c.Add(0, []string{}...)

	return c
}

// IncAuditRestoreCheckFailure adds one to the count of restores whose
// restored audit log failed the chain check. The server still serves after
// such a restore, so the counter and the error log are its record.
// Operators alert when it is above zero.
func (m *ServerMetrics) IncAuditRestoreCheckFailure() {
	m.chain.restoreBad.Inc()
}

// sinkFamilies holds the audit and log sink families: counters labeled by sink,
// with one series for each configured sink.
type sinkFamilies struct {
	shipped        *Counter
	sinkFail       *Counter
	sinkSkip       *Counter
	logDrop        *Counter
	sinkLag        *Gauge
	sinkLagEntries *Gauge
}

// newSinkFamilies registers the audit sink families in reg.
func newSinkFamilies(reg *Registry) sinkFamilies {
	family := func(name, help string) *Counter {
		return reg.NewCounter(name, help, []string{labelSink}, maxSinkSeries)
	}

	return sinkFamilies{
		shipped: family("dustpan_audit_sink_entries_total", "Audit entries that a sink accepted, by sink."),
		sinkFail: reg.NewCounter(
			"dustpan_audit_sink_failures_total",
			"Failed audit sink deliveries by sink and reason: size for a refused entry, else the failed step.",
			[]string{labelSink, labelReason},
			maxSinkSeries*maxSinkFailureReasons,
		),
		sinkSkip: family(
			"dustpan_audit_sink_skipped_total",
			"Audit entries that a sink skipped because it cannot hold them, by sink.",
		),
		logDrop: family("dustpan_log_sink_dropped_total", "Application log records a log sink dropped, by sink."),
		sinkLag: reg.NewGauge(
			"dustpan_audit_sink_lag_seconds",
			"Delivery lag of an audit sink in seconds, by sink.",
			[]string{labelSink},
			maxSinkSeries,
		),
		sinkLagEntries: reg.NewGauge(
			"dustpan_audit_sink_lag_entries",
			"Delivery lag of an audit sink in entries, by sink.",
			[]string{labelSink},
			maxSinkSeries,
		),
	}
}

// AddAuditShipped adds entries to the count of audit entries that the sink
// named sink accepted.
func (m *ServerMetrics) AddAuditShipped(sink string, entries int) {
	if entries > 0 {
		m.sinks.shipped.Add(uint64(entries), sink)
	}
}

// IncAuditSinkFailure adds one to the failed deliveries of the sink named
// sink for reason: size for an entry the sink refused, else the failed step
// (unreachable, write, read or lease). The shipper retries a failed batch,
// so a failure loses no entry, but a count that keeps growing means the sink
// falls behind. A refused entry never arrives: operators alert on it.
func (m *ServerMetrics) IncAuditSinkFailure(sink, reason string) {
	if reason == "" {
		reason = "write"
	}

	m.sinks.sinkFail.Inc(sink, reason)
}

// AddAuditSkipped adds entries to the count of audit entries that the sink
// named sink skipped because it cannot hold them, for example an entry
// above the message size cap of a syslog sink. The sink never receives
// such an entry. Operators alert when it is above zero.
func (m *ServerMetrics) AddAuditSkipped(sink string, entries int) {
	if entries > 0 {
		m.sinks.sinkSkip.Add(uint64(entries), sink)
	}
}

// SetAuditSinkLag sets the delivery lag of the sink named sink in seconds:
// the age of the oldest entry the sink has not delivered yet, or 0 when it
// is up to date. Operators alert when it keeps growing.
func (m *ServerMetrics) SetAuditSinkLag(sink string, seconds float64) {
	if seconds < 0 {
		seconds = 0
	}

	m.sinks.sinkLag.Set(seconds, sink)
}

// SetAuditSinkLagEntries sets the delivery lag of the sink named sink in
// entries: the count of entries above its cursors, or 0 when it is up to
// date. Operators alert when it keeps growing.
func (m *ServerMetrics) SetAuditSinkLagEntries(sink string, entries int64) {
	if entries < 0 {
		entries = 0
	}

	m.sinks.sinkLagEntries.Set(float64(entries), sink)
}

// newSweepCounter creates dustpan_inactivity_sweeps_total in reg.
func newSweepCounter(reg *Registry) *Counter {
	return reg.NewCounter(
		"dustpan_inactivity_sweeps_total",
		"Runs of the inactivity disable by result.",
		[]string{labelResult},
		maxSweepResults,
	)
}

// Results of a run of the inactivity disable.
const (
	SweepSuccess = "success"
	SweepFailure = "failure"
)

// ObserveSweep adds one to the inactivity disable counter for result:
// SweepSuccess or SweepFailure. Any other value counts as SweepFailure. The
// server calls it after each run (ADR 53). Operators alert when the failure
// series grows: a failed run disables nothing.
func (m *ServerMetrics) ObserveSweep(result string) {
	if result != SweepSuccess {
		result = SweepFailure
	}

	m.sweeps.Inc(result)
}

// newDeletedSweepCounter creates dustpan_deleted_unit_sweep_total in reg.
func newDeletedSweepCounter(reg *Registry) *Counter {
	return reg.NewCounter(
		"dustpan_deleted_unit_sweep_total",
		"Outcomes of the retention sweep of deleted units by result.",
		[]string{labelResult},
		maxDeletedSweepResults,
	)
}

// Outcomes of the retention sweep.
const (
	// DeletedSweepPurged counts the deleted units that the sweep purged.
	DeletedSweepPurged = "purged"
	// DeletedSweepSkipped counts the expired units that the sweep left to
	// another installation or that a restore took first.
	DeletedSweepSkipped = "skipped"
	// DeletedSweepFailed counts the failed purges, blob deletes and record
	// finishes, and the runs that could not read the store.
	DeletedSweepFailed = "failed"
	// DeletedSweepFinished counts the blob purge records that the sweep
	// finished.
	DeletedSweepFinished = "finished"
)

// ObserveDeletedSweep adds n to the retention sweep counter for result: one
// of the DeletedSweep outcomes. Any other value counts as
// DeletedSweepFailed, so the label set stays fixed. Operators alert when the
// failed series grows: a failed purge keeps the unit until the next run.
func (m *ServerMetrics) ObserveDeletedSweep(result string, n int) {
	switch result {
	case DeletedSweepPurged, DeletedSweepSkipped, DeletedSweepFinished:
	default:
		result = DeletedSweepFailed
	}

	if n > 0 {
		m.deleted.Add(uint64(n), result)
	}
}

// Reasons of dustpan_blob_deletes_waiting_total.
const (
	// BlobDeleteWaitBackup counts a blob delete that waits for a backup.
	BlobDeleteWaitBackup = "backup"
	// BlobDeleteWaitRestore counts a blob delete that waits for a restore.
	BlobDeleteWaitRestore = "restore"
	// BlobDeleteWaitNoGuard counts a blob delete of a deleter that has no
	// guard.
	BlobDeleteWaitNoGuard = "no-guard"
	// BlobDeleteWaitGuardError counts a blob delete that a failed take, an
	// unknown answer or another guard failure kept back.
	BlobDeleteWaitGuardError = "guard-error"
)

// maxBlobDeleteWaitReasons holds one series for each reason.
const maxBlobDeleteWaitReasons = 4

// newBlobDeleteWaitCounter creates dustpan_blob_deletes_waiting_total in reg.
// It registers the four reasons at zero, so an alert sees them before the
// first wait.
func newBlobDeleteWaitCounter(reg *Registry) *Counter {
	c := reg.NewCounter(
		"dustpan_blob_deletes_waiting_total",
		"Blob deletes that did not run because a backup or a restore runs, or because the guard failed, by reason.",
		[]string{labelReason},
		maxBlobDeleteWaitReasons,
	)

	for _, reason := range []string{
		BlobDeleteWaitBackup, BlobDeleteWaitRestore, BlobDeleteWaitNoGuard, BlobDeleteWaitGuardError,
	} {
		c.Add(0, reason)
	}

	return c
}

const (
	// MtlsRefusedRateLimit counts an mTLS exchange call that the rate limit
	// refused.
	MtlsRefusedRateLimit = "rate-limit"
	// MtlsRefusedBodySize counts an mTLS exchange call that the body size
	// limit refused.
	MtlsRefusedBodySize = "body-size"
)

// maxMtlsRefusedReasons holds one series for each reason.
const maxMtlsRefusedReasons = 2

// newMtlsRefusedCounter creates dustpan_mtls_exchange_refused_total in reg.
// It registers the two reasons at zero, so an alert sees them before the
// first refusal.
func newMtlsRefusedCounter(reg *Registry) *Counter {
	c := reg.NewCounter(
		"dustpan_mtls_exchange_refused_total",
		"mTLS exchange calls that the guard refused before any certificate check, by reason.",
		[]string{labelReason},
		maxMtlsRefusedReasons,
	)

	c.Add(0, MtlsRefusedRateLimit)
	c.Add(0, MtlsRefusedBodySize)

	return c
}

// IncMtlsRefused adds one to the mTLS exchange calls that the guard refused,
// for reason: MtlsRefusedRateLimit or MtlsRefusedBodySize. Any other value
// counts as MtlsRefusedRateLimit, so the label set stays fixed.
func (m *ServerMetrics) IncMtlsRefused(reason string) {
	// Defense in depth: the handler passes one of the two values already.
	// This check stays so that a new caller cannot add a label value.
	if reason != MtlsRefusedBodySize {
		reason = MtlsRefusedRateLimit
	}

	m.mtlsRefuse.Inc(reason)
}

// IncBlobDeleteWaiting adds one to the blob deletes that a refused take kept
// back, for reason: one of the BlobDeleteWait constants. Any other value
// counts as BlobDeleteWaitGuardError, so the label set stays fixed.
// Operators alert when a series keeps growing while no backup or restore
// runs: the deletes do not drain.
func (m *ServerMetrics) IncBlobDeleteWaiting(reason string) {
	// Defense in depth: blobguard.ReasonOf returns the four values already.
	// This check stays so that a new caller cannot add a label value.
	switch reason {
	case BlobDeleteWaitBackup, BlobDeleteWaitRestore, BlobDeleteWaitNoGuard:
	default:
		reason = BlobDeleteWaitGuardError
	}

	m.blobWait.Inc(reason)
}

// Kinds of dustpan_registry_sweep_deleted_total.
const (
	registrySweepStaged  = "staged"
	registrySweepContent = "content"
	// maxRegistrySweepKinds holds one series for each kind.
	maxRegistrySweepKinds = 2
)

// newRegistrySweepCounter creates dustpan_registry_sweep_deleted_total in reg,
// with both kinds at zero.
func newRegistrySweepCounter(reg *Registry) *Counter {
	c := reg.NewCounter(
		"dustpan_registry_sweep_deleted_total",
		"Files that the registry sweep deleted, by kind.",
		[]string{labelKind},
		maxRegistrySweepKinds,
	)

	for _, kind := range []string{registrySweepStaged, registrySweepContent} {
		c.Add(0, kind)
	}

	return c
}

// newRegistrySweepRunGauge creates dustpan_registry_sweep_last_run_time_seconds in
// reg.
func newRegistrySweepRunGauge(reg *Registry) *Gauge {
	g := reg.NewGauge(
		"dustpan_registry_sweep_last_run_time_seconds",
		"Time of the end of the last registry sweep run that this instance completed, in seconds since the epoch.",
		nil,
		1,
	)
	g.Set(0)

	return g
}

// ObserveRegistrySweep records one run of the registry sweep: the staged files
// and the content blobs that it deleted, and its end. A zero end is a run that
// did not complete: it keeps the time of the last completed run.
func (m *ServerMetrics) ObserveRegistrySweep(staged, content int, end time.Time) {
	m.regSweep.Add(uint64(max(staged, 0)), registrySweepStaged)
	m.regSweep.Add(uint64(max(content, 0)), registrySweepContent)

	if !end.IsZero() {
		m.regSweepAt.Set(float64(end.Unix()))
	}
}

// ObserveConfigReload records one reload of the configuration file (ADR 63
// decision 5): it counts result (ReloadSuccess or ReloadFailure) in
// dustpan_config_reloads_total and sets dustpan_config_last_reload_success
// to 1 for a success and 0 for a failure. Any other result counts as a
// failure, so the label set stays fixed.
func (m *ServerMetrics) ObserveConfigReload(result string) {
	if result == ReloadSuccess {
		m.reloads.Inc(ReloadSuccess)
		m.reloadOK.Set(1, []string{}...)

		return
	}

	m.reloads.Inc(ReloadFailure)
	m.reloadOK.Set(0, []string{}...)
}

// AddLogSinkDropped adds records to the count of application log records
// that the log sink named sink dropped: its queue was full or its write
// failed (ADR 60 decision 14).
func (m *ServerMetrics) AddLogSinkDropped(sink string, records int) {
	if records > 0 {
		m.sinks.logDrop.Add(uint64(records), sink)
	}
}

// NormalizeAdapter maps an adapter label to one of the four adapters. Any
// other value becomes server, so a new prefix cannot grow the label set.
func NormalizeAdapter(adapter string) string {
	switch adapter {
	case AdapterPulumi, AdapterOpenTofu, AdapterInventory, AdapterServer:
		return adapter
	default:
		return AdapterServer
	}
}

// NormalizeRoute maps a route label to itself when it is the registered
// pattern or UnmatchedRoute, and to UnmatchedRoute otherwise. A registered
// pattern always holds a method and a space (for example "GET /api/user").
// A bare prefix such as "/api/v2/" means the adapter found no route, so it
// becomes UnmatchedRoute too. The path never passes through.
func NormalizeRoute(route string) string {
	if route == "" {
		return UnmatchedRoute
	}

	if route == UnmatchedRoute {
		return UnmatchedRoute
	}

	if !strings.Contains(route, " ") {
		return UnmatchedRoute
	}

	return route
}

// newReadinessCounter creates dustpan_readiness_failures_total in reg.
func newReadinessCounter(reg *Registry) *Counter {
	return reg.NewCounter("dustpan_readiness_failures_total", "Readiness check failures.", nil, 1)
}

// newSignInCounterErrors creates
// dustpan_signin_failure_counter_errors_total in reg.
func newSignInCounterErrors(reg *Registry) *Counter {
	return reg.NewCounter(
		"dustpan_signin_failure_counter_errors_total",
		"Failed calls of the shared sign-in failure counter by operation.",
		[]string{labelOperation},
		maxSignInCounterOperations,
	)
}

// IncSignInCounterError adds one to the failed calls of the shared sign-in
// failure counter for operation: SignInCounterAdd or SignInCounterPrune.
// Any other operation counts nothing. While calls fail, each instance keeps
// only its own budget of failed sign-ins. Operators alert when it grows.
func (m *ServerMetrics) IncSignInCounterError(operation string) {
	if operation != SignInCounterAdd && operation != SignInCounterPrune {
		return
	}

	m.signin.Inc(operation)
}

// newExchangeLimitCounter creates dustpan_signin_exchange_limit_total in reg.
func newExchangeLimitCounter(reg *Registry) *Counter {
	return reg.NewCounter(
		"dustpan_signin_exchange_limit_total",
		"Sign-in callbacks that found every place for a token request in use, by result.",
		[]string{labelResult},
		maxExchangeLimitResults,
	)
}

// IncSignInExchangeLimit adds one to the sign-in callbacks that met the limit of
// the token requests, for result: ExchangeLimitWaited or ExchangeLimitRefused.
// Any other result counts nothing. A refused callback counts as waited too.
func (m *ServerMetrics) IncSignInExchangeLimit(result string) {
	if result != ExchangeLimitWaited && result != ExchangeLimitRefused {
		return
	}

	m.exchange.Inc(result)
}

// Reasons of dustpan_git_host_connection_refused_total.
const (
	// GitHostRefusedNotAssigned counts a connection whose installation the map
	// does not assign to its namespace, or a map that the server cannot read.
	GitHostRefusedNotAssigned = "installation-not-assigned"
	// GitHostRefusedAddressChanged counts a credential whose address digest
	// differs from the address that the registration holds now.
	GitHostRefusedAddressChanged = "address-changed"
	// GitHostRefusedNoRegistration counts a connection of the
	// installation-level app while the installation has no valid registration.
	GitHostRefusedNoRegistration = "no-registration"
	// GitHostRefusedKeyNotOpened counts a stored key that does not open with
	// the binding of the address that the registration holds now.
	GitHostRefusedKeyNotOpened = "key-not-opened"
	// GitHostRefusedAddressRefused counts an API address that the outbound
	// address rules refuse.
	GitHostRefusedAddressRefused = "address-refused"
	// GitHostRefusedOther counts any other reason, so the label set stays
	// fixed.
	GitHostRefusedOther = "other"
)

// maxGitHostRefusedReasons holds one series for each reason.
const maxGitHostRefusedReasons = 6

// newGitHostRefusedCounter creates dustpan_git_host_connection_refused_total
// in reg.
func newGitHostRefusedCounter(reg *Registry) *Counter {
	return reg.NewCounter(
		"dustpan_git_host_connection_refused_total",
		"Connections to a Git host that the server refused to open, by reason.",
		[]string{labelReason},
		maxGitHostRefusedReasons,
	)
}

// ObserveGitHostRefused counts one refused open of a connection to a Git host
// for reason: one of the GitHostRefused constants. Any other value counts as
// GitHostRefusedOther. No label holds a namespace, a connection or an address.
// Operators alert when the series grows: a reassignment by the operator or a
// registration that changed stops the connections that it names.
func (m *ServerMetrics) ObserveGitHostRefused(reason string) {
	switch reason {
	case GitHostRefusedNotAssigned, GitHostRefusedAddressChanged, GitHostRefusedNoRegistration,
		GitHostRefusedKeyNotOpened, GitHostRefusedAddressRefused:
	default:
		reason = GitHostRefusedOther
	}

	m.gitHost.Inc(reason)
}

// Reasons of dustpan_git_host_event_rejected_total. Each one is a class of
// refusal: none names a hook ID, an installation or a repository.
const (
	GitHostEventUnknownHook     = "unknown-hook"
	GitHostEventNoRegistration  = "no-registration"
	GitHostEventSignature       = "signature"
	GitHostEventTooLarge        = "too-large"
	GitHostEventMalformed       = "malformed"
	GitHostEventUnsupported     = "unsupported"
	GitHostEventDuplicate       = "duplicate"
	GitHostEventNotAssigned     = "not-assigned"
	GitHostEventNotPrimary      = "not-primary"
	GitHostEventSecretNotOpened = "secret-not-opened"
	GitHostEventReceiptsFull    = "receipts-full"
	GitHostEventHandled         = "already-handled"
	// GitHostEventOther counts any other reason, so the label set stays fixed.
	GitHostEventOther = "other"
)

// maxGitHostEventRejectedReasons holds one series for each reason.
const maxGitHostEventRejectedReasons = 13

// newGitHostEventRejectedCounter creates dustpan_git_host_event_rejected_total
// in reg.
func newGitHostEventRejectedCounter(reg *Registry) *Counter {
	return reg.NewCounter(
		"dustpan_git_host_event_rejected_total",
		"Deliveries of Git host events that the server refused, by reason.",
		[]string{labelReason},
		maxGitHostEventRejectedReasons,
	)
}

// ObserveGitHostEventRejected counts one refused delivery of a Git host event
// for reason: one of the GitHostEvent constants. Any other value counts as
// GitHostEventOther. No label holds a hook ID, an installation or a
// repository. The sender gets the same answer for every reason, so this
// counter and the audit entry are the only places where an operator reads it.
func (m *ServerMetrics) ObserveGitHostEventRejected(reason string) {
	switch reason {
	case GitHostEventUnknownHook, GitHostEventNoRegistration, GitHostEventSignature, GitHostEventTooLarge,
		GitHostEventMalformed, GitHostEventUnsupported, GitHostEventDuplicate, GitHostEventNotAssigned,
		GitHostEventNotPrimary, GitHostEventSecretNotOpened, GitHostEventReceiptsFull, GitHostEventHandled:
	default:
		reason = GitHostEventOther
	}

	m.gitEvent.Inc(reason)
}

func newPollSkippedJobsCounter(reg *Registry) *Counter {
	counter := reg.NewCounter("dustpan_runner_poll_skipped_jobs_total",
		"Matching jobs beyond the candidate bound at each runner poll.", nil, 1)
	counter.Add(0)
	return counter
}

// AddRunnerPollSkippedJobs counts matching jobs beyond the poll bound.
func (m *ServerMetrics) AddRunnerPollSkippedJobs(n int64) {
	if m != nil && n > 0 {
		m.pollSkip.Add(uint64(n))
	}
}

// newClaimPollSkippedCounter creates dustpan_job_claim_poll_skipped_total in
// reg.
func newClaimPollSkippedCounter(reg *Registry) *Counter {
	counter := reg.NewCounter(
		"dustpan_job_claim_poll_skipped_total",
		"Operations that one claim poll skipped past its bound.",
		nil,
		1,
	)

	// Create the unlabeled series before the first poll reaches the bound.
	counter.Add(0)

	return counter
}

// AddClaimPollSkipped adds n to the count of operations that the claim poll
// skipped past its bound. The claimer reports the count when a poll reaches the
// bound and returns no work. Operators alert when the count keeps growing: the
// bound keeps operations from the runners that poll.
func (m *ServerMetrics) AddClaimPollSkipped(n int) {
	if n > 0 {
		m.claimSkip.Add(uint64(n))
	}
}
