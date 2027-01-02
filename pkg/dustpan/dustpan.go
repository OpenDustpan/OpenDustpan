// Package dustpan is the OpenDustpan server as a library.
//
// The opendustpan binary is a thin main around this package. To swap a
// built-in adapter (persistence, identity, storage) for your own, write your
// own main and pass your implementations as options, in the style of
// Temporal's server SDK:
//
//	srv, err := dustpan.NewServer(
//		dustpan.WithInstallation("eu-west"),
//		dustpan.WithNamespaceStore(myStore),
//		dustpan.WithStackStore(myStore),
//		dustpan.WithUpdateStore(myStore),
//		dustpan.WithCheckpointStore(myStore),
//		dustpan.WithEventStore(myStore),
//		dustpan.WithSecretKeyStore(myStore),
//		dustpan.WithSecretWrapper(myWrapper),
//		dustpan.WithWorkspaceStore(myStore),
//		dustpan.WithStateStore(myStore),
//		dustpan.WithBlobStore(myBlobs),
//		dustpan.WithBackupTarget(myBackupTarget, "dir:/var/backups"),
//		dustpan.WithInventoryReader(myStore),
//		dustpan.WithAuthenticator(myAuthenticator),
//	)
//
// WithSecretWrapper is required: NewServer answers ErrMissingOption without
// it, because the server seals OpenTofu state and Pulumi secret values with
// data keys that the key-encryption key wraps (ADR 41).
//
// Custom stores should pass the store/storetest conformance suite. The SDK is
// pre-1.0: ports may still change between minor versions.
package dustpan

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/activejobs"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	auditapi "opendustpan.org/opendustpan/internal/api/audit"
	"opendustpan.org/opendustpan/internal/api/githubwebhook"
	inventoryapi "opendustpan.org/opendustpan/internal/api/inventory"
	contextapi "opendustpan.org/opendustpan/internal/api/objectcontext"
	"opendustpan.org/opendustpan/internal/api/pulumi"
	"opendustpan.org/opendustpan/internal/api/refusal"
	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/state"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/internal/claimdenial"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/devsignin"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/forgelinksvc"
	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/internal/instance"
	"opendustpan.org/opendustpan/internal/issuersvc"
	"opendustpan.org/opendustpan/internal/itemkeycleanup"
	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/internal/jobcancel"
	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/internal/jobunits"
	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/internal/storecheck"
	"opendustpan.org/opendustpan/internal/tempadminwarnsvc"
	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	blobcache "opendustpan.org/opendustpan/pkg/blob/cache"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/drift"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/forgelink"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/savedview"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/source"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/tempadmin"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ErrMissingOption reports that a required option was not provided.
var ErrMissingOption = errors.New("missing required option")

// ErrInvalidOption reports an option with a value that the server refuses.
var ErrInvalidOption = errors.New("invalid option")

// errBuiltinStoreWithoutSettings is returned when a built-in store has no
// WithSettings. It wraps ErrMissingOption and names the fix.
var errBuiltinStoreWithoutSettings = fmt.Errorf(
	"%w: WithSettings. Open the store with OpenStore, pass it with WithBuiltinStore, and give WithSettings",
	ErrMissingOption,
)

// MinSoftDeleteRetention is the shortest soft-delete retention that
// WithSoftDeleteRetention accepts (ADR 47, decision 2). There is no maximum.
const MinSoftDeleteRetention = time.Hour

// The secret service seals OpenTofu state blobs and outputs documents behind
// the workspace Sealer port.
var _ workspace.Sealer = (*secret.Service)(nil)

// errMaintenanceNeedsStore reports a namespace store that cannot keep
// the installation state. Every SQL adapter serves it from the same
// database connection; a custom store must serve it too, so every
// instance gates the tool APIs on the same value.
var errJobTokensNeedUnitIDs = errors.New(
	"job tokens need a namespace store that resolves unit IDs (access.Units)",
)

var errMaintenanceNeedsStore = errors.New("namespace store must keep the installation state")

const (
	defaultListenAddr = ":8080"
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
	shutdownTimeout   = 30 * time.Second
	// DefaultDrainPeriod is the drain that the binary sets with
	// WithDrainPeriod: the time between the stop signal and the start of the
	// shutdown. In it, GET /health/ready answers 503 and the server serves
	// all other requests, so a load balancer takes the instance out of its
	// pool before the listener closes. It is fixed: the Helm chart waits in
	// preStop first, and the drain and the shutdown together stay inside
	// maxStopTime.
	DefaultDrainPeriod = 10 * time.Second
	// maxStopTime is the limit of the drain and the shutdown together. The
	// pod grace period of the Helm chart is 60 s, and the preStop wait takes
	// 15 s of it.
	maxStopTime = 45 * time.Second
	// maxHeaderBytes caps the request headers that the server reads. net/http
	// answers 431 past it, so a client cannot grow an audit entry past it
	// through headers.
	maxHeaderBytes = 65536
)

// settings collects every option before NewServer validates them.
type settings struct {
	// accessLimits asks for the access limits alone. NewServer sets it with the
	// chain of authorizer. Empty before that, and for a store with no gates.
	accessLimits stateWriteGates
	// denialLimiter is the one limiter of the audit entries of refused requests.
	// Every adapter gets it, so its bound on keys holds for the whole server.
	denialLimiter *denylimit.Limiter
	// sourceLimit is the one limit of the starts that asked the Git host and made
	// no job. Every job service of the server gets it.
	sourceLimit func(principal string, ns namespace.Name, now time.Time) (giveBack func(), err error)
	// jobTokenRoutes are the patterns of the routes that a job token may call. No
	// option changes them.
	jobTokenRoutes []string
	// jobTokenGateRoutes are the patterns of the gate in front of the handlers. They
	// are the same list. Each layer has its own field, so that a test can open one
	// layer and show that the other one stops the request.
	jobTokenGateRoutes []string
	// giveBackCounter counts the claim give-backs on read errors of the
	// built-in claimer. It is the one of the server, so the flush at shutdown
	// writes the counts that no entry carries yet.
	giveBackCounter *claimdenial.Counter
	// allowlistLimiter is the limiter of the audit entries of IP allowlist
	// refusals. It is not the shared limiter: the gate runs before sign-in and
	// keys each client address, so many addresses must not fill the table of
	// the denials of signed-in principals.
	allowlistLimiter *denylimit.Limiter
	// breakGlassLimitLimiter is the limiter of the audit entries of the failed
	// reads of the limit of a break-glass session. It is not the shared
	// limiter: its one key is the fault of the installation, and its entries
	// have their own label.
	breakGlassLimitLimiter *denylimit.Limiter
	// breakGlassRequestLimiter is the limiter of the audit entries of the
	// refused requests of the break-glass sessions. It is not the shared
	// limiter: its entries have their own label.
	breakGlassRequestLimiter *denylimit.Limiter
	// tokenRefusals is the queue of the audit entries of refused access tokens,
	// with its limiter. It is not the shared limiter: a caller without a valid credential
	// makes these refusals, so they must not fill the table of the denials of
	// signed-in principals, and its entries have their own label.
	tokenRefusals *refusalQueue
	// devRefusal holds the one recorder of the refused dev sign-ins.
	devRefusal *devRefusalState
	// stackRefusals records the refusals of the stack blob scope. newServices
	// builds it once.
	stackRefusals scopeaudit.Recorder
	// blobGuard holds the leases of the blob deletes: the namespace store,
	// which reads the backups table and the restores table. newUpdateService
	// attaches it.
	blobGuard       blobguard.Leases
	namespaceStore  namespace.Store
	stackStore      stack.Store
	updateStore     stack.UpdateStore
	checkpointStore stack.CheckpointStore
	eventStore      stack.EventStore
	secretKeys      secret.KeyStore
	secretWrapper   secret.Wrapper
	streamStop      *streamStop
	pollStop        *pollStop
	workspaceStore  workspace.Store
	stateStore      workspace.StateStore
	blobStore       blob.Store
	blobCacheBytes  int64
	// passwordHashBudgetKiB is the memory that the password hashes of the
	// instance share. WithPasswordHashMemoryBudget sets it.
	passwordHashBudgetKiB uint32
	// scanStore is the sweep store: the targets and the sweeps. The server
	// wires the sweep claimer only when it, the blob store, the durable store
	// and the secret key store are set. It is nil otherwise, and a sweep pool
	// gets no work.
	scanStore unmanaged.ScanStore
	// workspaceBlobs is the blob store of the workspace service: the blob
	// store behind the in-process cache when WithBlobCache sets a size, else
	// blobStore. Every other user reads blobStore.
	workspaceBlobs  blob.Store
	inventoryReader inventory.Reader
	profiles        profileSettings
	// issuerStore keeps the signing keys and the settings of the OIDC issuer
	// of each namespace, or is nil. issuerBaseURL is the host of the issuer URL,
	// and issuerOutbox receives its notices.
	issuerStore profile.IssuerStore
	// sourceSnapshots keeps the code of the runner jobs.
	sourceSnapshots sourceSnapshotSettings
	issuerBaseURL   string
	issuerOutbox    notify.Outbox
	sinks           sinkSettings
	jobStore        job.Store
	// jobTokenStore keeps the job tokens that the server issues to the runner
	// sessions of a job, or is nil when the server issues none. With a store,
	// the authenticator chain resolves a job token behind its own failure
	// budget, and the authorizer chain bounds every action of the principal to
	// the unit of its job.
	jobTokenStore jobtoken.Store
	triggerStore  trigger.Store
	// triggerLimits reads the live trigger limits and counts of the trigger
	// store, for the checks of a save before the write.
	triggerLimits        trigger.LimitReader
	unitSettingsStore    unitsettings.Store
	driftStore           drift.Store
	changeOrderStore     changeorder.Store
	savedViewStore       savedview.Store
	settingsConfig       settingsConfig
	gitHost              gitHostSettings
	registry             *registrySettings
	idempotencyStore     idempotency.Store
	authenticator        identity.Authenticator
	authorizer           identity.Authorizer
	logger               *slog.Logger
	now                  func() time.Time
	installation         namespace.InstallationName
	listenAddr           string
	listener             net.Listener
	consoleDir           string
	allowedOrigins       []string
	consoleHeaders       ConsoleHeaders
	proxies              proxySettings
	tlsCertFile          string
	tlsKeyFile           string
	tlsPolicy            tlspolicy.Policy
	publicURL            string
	version              string
	maxCheckpointBytes   int
	maxSecretBatchBytes  int
	maxStateBytes        int64
	softDeleteRetention  time.Duration
	jobRetention         jobRetention
	maxBodyBytesInFlight int64
	// maxPluginSpools bounds the plugin downloads that hold a spool file at
	// the same time. Zero means the default of the registry service.
	maxPluginSpools int
	// maxPluginSpoolsPerPrincipal bounds the open spools of one principal.
	maxPluginSpoolsPerPrincipal int
	// checkpointDeltaCutoff is the checkpoint size in bytes from which the
	// CLI sends delta uploads. Zero hides the delta capability.
	checkpointDeltaCutoff int
	// backup holds the backup target and the dev backup switches. See
	// WithBackupTarget.
	backup       backupSettings
	ipAllowlists *ipAllowlistSettings
	// disablePulumiJournaling turns Pulumi journaling off. See
	// WithDisablePulumiJournaling.
	disablePulumiJournaling bool
	// auditChain is the hash chain setting. See WithAuditChain.
	auditChain audit.ChainSetting
	// drainPeriod is the drain before the shutdown. See WithDrainPeriod.
	drainPeriod time.Duration
	// auditChainInterval is the time between two audit chain checks. See
	// WithAuditChainCheckInterval.
	auditChainInterval time.Duration
	// auditSinks receive a copy of each audit entry. See WithAuditSinks.
	auditSinks []audit.ShipSink
	// oidcProviders are the OpenID Connect providers of the console
	// sign-in. See WithOIDCProvider.
	oidcProviders []OIDCProvider
	// ldapProviders are the LDAP providers of the sign-in. See
	// WithLDAPProvider.
	ldapProviders []LDAPProvider
	// providerBinds is the switch of oidcProviders and ldapProviders. The
	// start turns each provider on after it bound its issuer.
	providerBinds *providerBinds
	// storedLDAP is what the LDAP providers of the API may use of the host.
	storedLDAP StoredLDAP
	// ldapLoopback lets the LDAP sign-in reach a loopback address. See
	// WithLDAPLoopbackForTests.
	ldapLoopback bool
	// claimTiming is the lease and the sweep period of the apply claims. See
	// WithClaimTimingForTests.
	claimTiming claimTiming
	// casAllowed are the private-network ranges that a CAS server can be in. See
	// WithCASAllowedRanges.
	casAllowed []netip.Prefix
	// headerAllowed are the private-network ranges that a trusted-header key
	// URL can be in. See WithHeaderAllowedRanges.
	headerAllowed []netip.Prefix
	// signInLoopback and signInRoots let the requests of a stored provider
	// that the egress rules guard reach a test server. See
	// WithSignInLoopbackForTests.
	signInLoopback bool
	signInRoots    *x509.CertPool
	// signInHTTPClient makes the requests to the sign-in providers of the
	// API. Nil uses the default client of the sign-in.
	signInHTTPClient *http.Client
	// sessionCookies checks the console session cookie on the inventory,
	// audit and Pulumi APIs. newAdapters sets it before it builds them; nil
	// means no console sign-in.
	sessionCookies *sessionauth.Checker
	// mfaLockoutAllowed lets the settings take mfa.requireForAll, and
	// mfa.enabled with a password sign-in that is set to "true". No option of
	// the package sets it: only a test does, to drive the gate. False, the zero
	// value, refuses both.
	mfaLockoutAllowed bool
	// consoleSignIn is the condition that decides whether the server has a
	// console sign-in. newAdapters sets it with sessionCookies. Empty before
	// that, which is off.
	consoleSignIn consolesignin.Condition
	// instanceID names this server process in its claims, its heartbeat and
	// its sink leases. It is never empty: defaultSettings makes a random ID,
	// and WithInstanceID ignores an empty one.
	instanceID string
	// instanceName is the stable ID of the version row of this process.
	// Empty means the instance ID. See WithInstanceName.
	instanceName string
	// auditShipper ships to auditSinks. assemble sets it before it mounts
	// the adapters, so the installation API lists it.
	auditShipper *audit.Shipper
	// beforeServe runs after the start-up checks and the listen, before
	// the server serves. See WithBeforeServe.
	beforeServe func(ctx context.Context) error
	// installationKind, kindStore and devCode are the installation kind, the
	// store that keeps it and the one-time sign-in code of opendustpan dev.
	// See WithInstallationKind and WithInstallationKindStore.
	installationKind installation.Kind
	kindStore        installation.KindStore
	devSignIn        *devsignin.Config
	// instanceStore keeps the instance version rows. See WithInstanceStore.
	instanceStore installation.InstanceStore
	// agreementStore keeps the record of the signing keys and the admin
	// tokens. See WithAgreementStore.
	agreementStore installation.AgreementStore
	// bootstrapTokens is the list of bootstrap admin tokens of the
	// configured authenticator, or nil. NewServer reads it before the chain
	// replaces the authenticator, because the chain hides the list.
	bootstrapTokens tokenVerifiers
	// builtinStore is the built-in SQLite or PostgreSQL store. See WithSQLite,
	// WithPostgreSQL and WithBuiltinStore.
	builtinStore builtinStoreSettings
	// auditSigner signs audit checkpoints. See WithAuditCheckpoints.
	auditSigner *audit.Signer
	// durableStore keeps the durable operations and the job schedules, or
	// is nil without job schedules. See WithDurableStore.
	durableStore DurableStore
	// runners are the stores of the runner protocol, or nil without the
	// protocol. See WithRunners.
	runners RunnerStores
	// sourceFilters keeps the source filter of each namespace, or nil without
	// it. See WithSourceFilters.
	sourceFilters source.Filters
	// trustRules keeps the workload trust rules of each namespace, or nil
	// without them. See WithTrustRules.
	trustRules trustRuleSettings
	// selfService keeps the store of the blueprints of the self-service API.
	// See WithSelfServiceBlueprints.
	selfService selfServiceSettings
	// jobClaimer builds the claimer of the phases of runner jobs for the
	// runners of the protocol, or is nil. See WithJobClaimer.
	jobClaimer JobClaimerFunc
	// jobRecorder records the steps and the log chunks of the launchers of
	// the runner protocol, or is nil. See WithJobRecorder.
	jobRecorder job.CheckedRecorder
	// components are the components this process runs. See WithComponents.
	components Components
	// operationLease is the lease period of a claim on a durable operation,
	// or 0 for the default. See WithOperationLease.
	operationLease time.Duration
	// watch reads the worker state. assemble sets it before it builds the
	// adapters.
	watch *workerWatch
	// observed is the metrics of the server. NewServer creates it before the
	// services, so each deleter of a blob counts the takes that it refuses on
	// it.
	observed *metrics.ServerMetrics
}

// Option configures a Server.
type Option func(*settings)

// WithNamespaceStore sets the namespace persistence port. Required.
//
// The server also uses the store for the audit entries of the scope @server,
// for example the security entry of a stack blob key that a row names outside
// the scope of its stack. So the store must implement audit.ServerStore, as
// the SQLite and PostgreSQL stores do. It must implement audit.Store too, for
// the entries of refusals and overrides. NewServer answers ErrMissingOption
// for a store that lacks either.
func WithNamespaceStore(s namespace.Store) Option {
	return func(o *settings) { o.namespaceStore = s }
}

// WithStackStore sets the stack persistence port. Required.
func WithStackStore(s stack.Store) Option {
	return func(o *settings) { o.stackStore = s }
}

// WithUpdateStore sets the update persistence port. Required.
func WithUpdateStore(s stack.UpdateStore) Option {
	return func(o *settings) { o.updateStore = s }
}

// WithCheckpointStore sets the checkpoint persistence port. Required.
func WithCheckpointStore(s stack.CheckpointStore) Option {
	return func(o *settings) { o.checkpointStore = s }
}

// WithEventStore sets the engine event persistence port. Required.
func WithEventStore(s stack.EventStore) Option {
	return func(o *settings) { o.eventStore = s }
}

// WithSecretKeyStore sets the wrapped-data-key persistence port. Required.
func WithSecretKeyStore(s secret.KeyStore) Option {
	return func(o *settings) { o.secretKeys = s }
}

// WithSecretWrapper sets the key-encryption key holder. Required: the server
// seals OpenTofu state and Pulumi secret values with data keys that this key
// wraps (ADR 41 decisions 10 and 12). NewServer refuses to build without it.
// Run runs secret.CheckWrapper at start, so a key that does not open the
// wrapped keys in the database stops the start (ADR 23).
func WithSecretWrapper(w secret.Wrapper) Option {
	return func(o *settings) { o.secretWrapper = w }
}

// WithWorkspaceStore sets the workspace persistence port. Required.
func WithWorkspaceStore(s workspace.Store) Option {
	return func(o *settings) { o.workspaceStore = s }
}

// WithStateStore sets the state version persistence port. Required. A store
// without WorkspaceStateAt (workspace.StateAtReader) is valid at start, but a
// state-at read fails at request time with workspace.ErrMissingDependency.
func WithStateStore(s workspace.StateStore) Option {
	return func(o *settings) { o.stateStore = s }
}

// WithBlobStore sets the state content persistence port. Required.
func WithBlobStore(s blob.Store) Option {
	return func(o *settings) { o.blobStore = s }
}

// WithScanStore sets the sweep store: the targets and the sweeps. The server
// wires the sweep claimer only when it, the blob store, the durable store and
// the secret key store are set. Without it, a sweep pool gets no work.
func WithScanStore(s unmanaged.ScanStore) Option {
	return func(o *settings) { o.scanStore = s }
}

// WithBlobCache keeps up to maxBytes of OpenTofu state blobs in memory, so a
// repeat read of a state version does not reach the blob store. Zero, the
// default, turns the cache off. A negative value makes NewServer fail with
// ErrInvalidOption. The cache keeps only key families that are written once,
// so several instances can each keep one over a shared blob store. One
// object takes at most one eighth of maxBytes.
func WithBlobCache(maxBytes int64) Option {
	return func(o *settings) { o.blobCacheBytes = maxBytes }
}

// WithPasswordHashMemoryBudget sets the memory, in KiB, that the password
// hashes of the instance share. The default is
// localuser.DefaultHashMemoryBudgetKiB. NewServer refuses a value below
// localuser.MinHashMemoryBudgetKiB, so one hash at the highest memory cost
// always fits. A password sign-in that finds no room waits at most
// localuser.HashWait and then answers 429. The settings resource shows the
// value under the key password.hashMemoryBudgetKiB.
func WithPasswordHashMemoryBudget(kib uint32) Option {
	return func(o *settings) { o.passwordHashBudgetKiB = kib }
}

// WithIdempotencyStore sets the store of the replay records of the
// Idempotency-Key header. It is optional: without it a request with the
// header answers 400, and the server does not run the sweep of the records.
func WithIdempotencyStore(st idempotency.Store) Option {
	return func(o *settings) { o.idempotencyStore = st }
}

// WithInventoryReader sets the inventory projection reader. Required.
func WithInventoryReader(r inventory.Reader) Option {
	return func(o *settings) { o.inventoryReader = r }
}

// WithAuthenticator sets how access tokens are resolved to principals. Required.
//
// An authenticator that signs in administrators (principals with Admin set,
// which hold every action with no grant) must also implement
// AdminSubjects() []string and answer their subjects, as
// identity.StaticTokens and identity.Chain do. Otherwise those
// administrators are missing from the access-review export (ADR 52,
// decision 10).
//
// Only a principal that identity.StaticToken or identity.StaticTokens
// authenticated is the bootstrap administrator. An administrator that your
// own authenticator makes is not, also when it leaves Kind and Credential
// empty. It cannot make the one-time code of the first administrator. It can
// disable or delete a break-glass account only when its Subject and Kind are
// those of an enabled principal record. A program that makes a static token
// makes a bootstrap administrator by its own decision.
func WithAuthenticator(a identity.Authenticator) Option {
	return func(o *settings) { o.authenticator = a }
}

// WithAuthorizer sets the authorization policy. Defaults to an
// access.Authorizer, which decides with the roles and grants of the store
// (ADR 52), when the namespace store keeps roles, grants and principals,
// as both SQL adapters do. Otherwise it defaults to identity.AdminOnly.
func WithAuthorizer(a identity.Authorizer) Option {
	return func(o *settings) { o.authorizer = a }
}

// WithInstallation sets the name of this installation. Required. It is the
// primary installation of each namespace that this server creates.
func WithInstallation(r namespace.InstallationName) Option {
	return func(o *settings) { o.installation = r }
}

// WithLogger sets the structured logger. Defaults to discarding logs.
func WithLogger(l *slog.Logger) Option {
	return func(o *settings) { o.logger = l }
}

// WithListenAddr sets the address Run listens on. Defaults to ":8080".
// It is ignored when WithListener is set: the passed listener wins.
//
// Run binds this address after the start steps. When the address is in use, Run
// fails, but the record of the installation already has the audit signing key
// and the admin tokens of this start. To bind before the start steps, pass a
// listener with WithListener.
func WithListenAddr(addr string) Option {
	return func(o *settings) { o.listenAddr = addr }
}

// WithListener sets the listener Run serves on. The listener must already
// be bound, for example on 127.0.0.1:0, and stay open until Run starts.
// Run serves plain HTTP or TLS on it and closes it on shutdown. When set,
// it wins over WithListenAddr: Run never dials or binds another address.
func WithListener(l net.Listener) Option {
	return func(o *settings) { o.listener = l }
}

// WithConsoleDir serves a built web console from dir at "/". The console is a
// separate build; this exists so one process can serve both (omnibus installs).
func WithConsoleDir(dir string) Option {
	return func(o *settings) { o.consoleDir = dir }
}

// WithTLS serves HTTPS with the certificate and key in certFile and keyFile,
// read once at start. The minimum version is TLS 1.3, unless WithTLSPolicy
// allows TLS 1.2 for the listener. Both names are required: set both or none.
func WithTLS(certFile, keyFile string) Option {
	return func(o *settings) { o.tlsCertFile, o.tlsKeyFile = certFile, keyFile }
}

// WithTLSPolicy sets the TLS version policy of the listener. Without it, the
// listener takes the zero policy, which gives TLS 1.3. Only a policy that
// allows TLS 1.2 for all connections lowers the minimum version of the listener.
func WithTLSPolicy(p tlspolicy.Policy) Option {
	return func(o *settings) { o.tlsPolicy = p }
}

// WithPublicURL sets the external base URL of the server, for example
// "https://dustpan.acme.internal". Adapters use it for absolute URLs. It
// must be an absolute http or https URL with a host and no query. Empty
// means each request derives it from its own scheme and host.
func WithPublicURL(raw string) Option {
	return func(o *settings) { o.publicURL = raw }
}

// WithAllowedOrigins lists the web console origins allowed to call the API
// cross-origin, for example "https://dustpan.acme.internal".
func WithAllowedOrigins(origins ...string) Option {
	return func(o *settings) { o.allowedOrigins = origins }
}

// WithConsoleHeaders sets the security headers of the web console files. A
// field that is empty keeps the default; ConsoleHeaderOff sends no header.
// Strict-Transport-Security goes out only with WithTLS.
func WithConsoleHeaders(h ConsoleHeaders) Option {
	return func(o *settings) { o.consoleHeaders = h }
}

// WithBeforeServe sets a function that Run calls after the start-up checks
// and the listen, and before the server serves. When it answers an error,
// Run closes the listener and returns the error, so a failed function
// leaves no server running. The binary writes the start audit entry here
// (ADR 63 decision 10), so a start that fails its checks writes no entry.
func WithBeforeServe(fn func(ctx context.Context) error) Option {
	return func(o *settings) { o.beforeServe = fn }
}

// WithClock overrides the time source, for tests.
func WithClock(now func() time.Time) Option {
	return func(o *settings) { o.now = now }
}

// WithVersion sets the server version for dustpan_build_info. Empty means
// dev. The binary passes its stamped version; tests use the default.
func WithVersion(v string) Option {
	return func(o *settings) { o.version = v }
}

// WithMaxCheckpointBytes bounds one checkpoint. Zero means the domain default.
func WithMaxCheckpointBytes(n int) Option {
	return func(o *settings) { o.maxCheckpointBytes = n }
}

// WithMaxSecretBatchBytes bounds one secrets batch. Zero means the domain default.
func WithMaxSecretBatchBytes(n int) Option {
	return func(o *settings) { o.maxSecretBatchBytes = n }
}

// WithSoftDeleteRetention sets how long a deleted stack, workspace or profile
// stays before its final delete. Zero means the domain default,
// inventory.DeletedRetention and profile.DeletedRetention. Any other value below
// MinSoftDeleteRetention makes NewServer fail with ErrInvalidOption.
func WithSoftDeleteRetention(d time.Duration) Option {
	return func(o *settings) { o.softDeleteRetention = d }
}

// WithMaxStateBytes bounds one OpenTofu state version. Zero means the domain default.
func WithMaxStateBytes(n int64) Option {
	return func(o *settings) { o.maxStateBytes = n }
}

// WithMaxBodyBytesInFlight bounds concurrent large request bodies by bytes
// held at once. Zero means the adapter default.
func WithMaxBodyBytesInFlight(n int64) Option {
	return func(o *settings) { o.maxBodyBytesInFlight = n }
}

// WithMaxPluginSpools bounds the plugin downloads that hold a spool file at
// the same time. Zero means the default of the registry service. A negative
// value makes NewServer fail.
func WithMaxPluginSpools(n int) Option {
	return func(o *settings) { o.maxPluginSpools = n }
}

// WithMaxPluginSpoolsPerPrincipal bounds the plugin downloads that one
// principal holds at the same time. Zero means the default of the registry
// service. A negative value makes NewServer fail.
func WithMaxPluginSpoolsPerPrincipal(n int) Option {
	return func(o *settings) { o.maxPluginSpoolsPerPrincipal = n }
}

// WithDisablePulumiJournaling turns Pulumi journaling off when disabled is
// true. The server then answers journalVersion 0 at the start of a Pulumi
// update, so the Pulumi CLI saves checkpoints. Journaling is on by default.
func WithDisablePulumiJournaling(disabled bool) Option {
	return func(o *settings) { o.disablePulumiJournaling = disabled }
}

// WithCheckpointDeltaCutoff sets the checkpoint size in bytes from which
// the CLI sends delta uploads. Zero hides the delta capability, so the CLI
// sends whole checkpoints. A negative value fails NewServer. Without this
// option the server advertises the default cutoff.
func WithCheckpointDeltaCutoff(n int) Option {
	return func(o *settings) { o.checkpointDeltaCutoff = n }
}

// Server is a configured OpenDustpan server.
type Server struct {
	handler http.Handler
	// closeBuiltin closes the store that NewServer opened, or is nil when the
	// caller opened the store or no built-in store exists.
	closeBuiltin *builtinStoreCloser
	// started records that Start succeeded. The gate in front of handler
	// reads it.
	started *startState
	// ungated is the handler before the component gate. Only the tests read
	// it.
	ungated http.Handler
	// mounted holds the adapters of the server. Only the tests of the API
	// description read it.
	mounted *adapters
	// root is the root mux. Only the tests of the API description read it.
	root          *rootMux
	logger        *slog.Logger
	listenAddr    string
	listener      net.Listener
	secrets       *secret.Service
	secretKeys    secret.KeyStore
	secretWrapper secret.Wrapper
	agentKeys     agentKeyStore
	workspaces    *workspace.Service
	manualLocks   *manuallock.Service // Only the tests read it.
	backups       *backup.Service
	restores      *backup.RestoreService
	storeChecks   *storecheck.Service
	// passkeys is the service of the passkeys, or nil. Each process loads the
	// break-glass passkeys that it knows.
	passkeys *mfasvc.Service
	// sessionKeys is the session key ring, or nil. Run reloads it.
	sessionKeys *sessionkeysvc.Ring
	now         func() time.Time
	registry    *metrics.Registry
	tlsCertFile string
	tlsKeyFile  string
	tlsPolicy   tlspolicy.Policy
	observed    *metrics.ServerMetrics
	// chain is the audit chain of the store, or nil when the store keeps
	// its own chain.
	chain *auditChain
	// tokens runs the inactivity disable of access tokens and accounts on a
	// schedule (ADR 53), or is nil when the store keeps no tokens.
	tokens      *accesstoken.Service
	tempAdmins  *tempAdminSweep
	shipper     *audit.Shipper
	beforeServe func(ctx context.Context) error
	// flushDenials writes the counts of refused requests that the limiter still
	// holds. Run calls it once at shutdown.
	flushDenials func(ctx context.Context)
	// deleted runs the retention sweep of the deleted units on a schedule.
	deleted *deletedSweeper
	// claimSweeper ends the apply claims whose lease ended on a schedule, or is
	// nil when the server keeps no claims.
	claimSweeper *claimSweeper
	// grantExpiry ends the grants whose expiry passed on a schedule, or is nil
	// when the store does not end grants.
	grantExpiry *grantExpirySweeper
	// historyExpiry redacts the plans and the job logs whose retention period
	// ended on a schedule, or is nil when the server keeps none.
	historyExpiry *historyExpirySweeper
	// usedTickets holds the used CAS tickets, which the same schedule prunes,
	// or is nil when the store keeps none.
	usedTickets *usedTicketStore
	// enrollmentCodes deletes the expired enrollment codes on the same
	// schedule, or is nil.
	enrollmentCodes  *mfasvc.EnrollmentCodes
	signInPruneEvery time.Duration
	// idempotency deletes the expired replay records on a schedule, or is nil
	// without a store of them. idempotencyEvery is the period of that
	// schedule.
	idempotency      idempotency.Store
	idempotencyEvery time.Duration
	// profileSessions deletes the ended open sessions on a schedule, or is
	// nil without a store of them. profileSessionsEvery is the period of
	// that schedule.
	profileSessions      profile.Sessions
	profileSessionsEvery time.Duration
	// ready is the readiness probe. Run makes it answer 503 when the drain
	// starts. drainPeriod is the length of the drain.
	ready       *readiness
	drainPeriod time.Duration
	// polls ends the waiting polls of the runners when Run shuts down the HTTP
	// server.
	polls *pollStop
	// auditChainEvery is the period of the audit chain check: the schedule
	// audit-chain-check, or the loop of each instance without a durable
	// store.
	auditChainEvery time.Duration
	// signInProviders binds each provider of the console sign-in to its
	// issuer at the start, or is the zero value with no console sign-in.
	signInProviders providerBinding
	// kind is the installation kind of this server and the store that keeps
	// its claim.
	kind kindState
	// instances is the instance version row of this server and the store that
	// keeps it.
	instances instanceState
	// durable keeps the job schedules, or is nil without them. inactivityEvery
	// and deletedEvery are the periods of those schedules.
	durable      DurableStore
	durableOwner string
	// reconciler does the periodic work of the job model: the schedule
	// job.reconcile. It is nil without a job store or a namespace service.
	reconciler *job.Reconciler
	holdSweep  *holdSweep
	// artifactSweeper deletes the plan and log blobs of jobs that no row names:
	// the schedule job.artifact-sweep. It is nil without the ports that it
	// needs.
	artifactSweeper *job.ArtifactSweeper
	// writeBackCleaner takes back what a failed write-back job left on the Git
	// host: the operation job.abandon. It is nil without the ports that it
	// needs.
	writeBackCleaner *writebacksvc.Cleaner
	// writeBackReviews records the merge and the close of the review requests of
	// write-back jobs. It is nil when writeBackCleaner is nil.
	writeBackReviews *writebacksvc.Reviews
	// reviewEnded acts on the events that say that a review request ended. It is nil
	// when writeBackReviews is nil.
	reviewEnded *githostevent.ReviewEnded
	// writeBackExecutor runs the deliver phases of write-back jobs. It is nil on
	// a server that lacks one of its parts.
	writeBackExecutor *writebacksvc.Service
	// registrySweeper deletes the registry files that no release names: the
	// schedule registry.blob-sweep. It is nil without the ports that it needs.
	registrySweeper registrySweeper
	// profilePurger purges the deleted profiles whose recovery window ended.
	// Its zero value runs nothing: the server keeps no profiles.
	profilePurger profilePurger
	// itemKeyCleaner deletes the item key blobs that no record names. It is nil
	// without the ports that it needs.
	itemKeyCleaner     *itemkeycleanup.Cleaner
	changeOrderExpirer *changeordersvc.Expirer
	// sourceFetches gets the code of the runner jobs.
	sourceFetches sourceFetchRunners
	// sourceSweeper deletes the old code of runner jobs: the schedule source.sweep.
	// It is nil for a server that keeps no code.
	sourceSweeper *sourcesvc.Sweeper
	// supersededSweeper deletes the marked checkpoint blobs that a later save
	// replaced: the schedule stack.superseded-checkpoint-sweep. It is nil
	// without the update service.
	supersededSweeper supersededSweeper
	// nameLocks holds the counts of the lockout by name: the schedule
	// name-lock-prune deletes the counts that can no longer change a lock.
	// It is nil when the store keeps no such counts.
	nameLocks nameLockPrune
	// recordPrune deletes the expired state.write decision records: the
	// schedule decision-record-prune. It is nil without the gate store or
	// without the settings.
	recordPrune *recordPruner
	// recordPruneEvery is the period of that schedule.
	recordPruneEvery time.Duration
	// issuer is the OIDC issuer, or nil. The schedule issuer.rotate calls it.
	issuer *issuersvc.Service
	// lockWatch finds the locks that are held for too long, or is nil. The
	// schedule lock-held-too-long calls it.
	lockWatch       *lockwatchsvc.Service
	inactivityEvery time.Duration
	deletedEvery    time.Duration
	// components are the components this process runs. watch reads the
	// worker state for the readiness probe, the metric and the start gate.
	components Components
	watch      *workerWatch
	// stateWrite is the effective value of the state.write gates, which the
	// start writes to the log, and to the audit log when the gates are off.
	stateWrite stateWriteStart
	// ipLock is what the start needs to record a lock of the IP allowlists to off.
	ipLock ipAllowlistLockStart
	// agreement is what the start needs to compare the signing key and the
	// admin tokens with the record of the installation.
	agreement agreementStart
	// signInPath is what the start needs to check that a sign-in path
	// remains when the static layer turns the password sign-in off.
	signInPath signInPathStart
	// storedSettings is what the start needs to check the stored settings.
	storedSettings storedSettingsStart
	// notifyDispatcher routes the notification outbox to deliveries.
	notifyDispatcher notifyRunner
	tokenWarnings    *tokenwarnsvc.Service
	// lastAdminWarnings warns before the last site administrator expires.
	lastAdminWarnings *tempadminwarnsvc.Service
}

// services holds the domain services that NewServer wires together.
type services struct {
	holdRelease *holdReleaseInputs
	// forgeSvc is the Git host service, or nil when no Git host store is set.
	// prepareBackground sets it.
	forgeSvc   *forge.Service
	jobReads   *outputsharesvc.JobReads
	namespaces *namespace.Service
	stacks     *stack.Service
	updates    *stack.Updates
	secrets    *secret.Service
	workspaces *workspace.Service
	// manualLocks is the manual lock service, or nil when the store holds no
	// manual locks.
	manualLocks *manuallock.Service
	// issuer is the OIDC issuer, or nil when the store keeps none. assemble
	// sets it.
	issuer *issuersvc.Service
	// tokens keeps the access tokens of the principals (ADR 53), or is nil
	// when the store keeps none. NewServer sets it after newServices.
	tokens *accesstoken.Service
	// collections is the collection service (ADR 51), or nil when the store
	// holds no collections. NewServer sets it after newServices.
	collections *collection.Service
	// placements is the placement rule service, or nil when the store holds
	// no placement rules. NewServer sets it after newServices.
	placements *collection.PlacementService
	// gates checks the writes of state against the access limits and the
	// gates of state.write, or is nil when the store keeps no gates.
	gates *gateService
	// stateWrite is the rule of the state.write gates that the tool adapters
	// and the claimer share. Its guard is never nil after
	// addCollectionServices.
	stateWrite stateWriteGates
	// deleted runs the retention sweep. assemble sets it, because
	// it counts on the server metrics.
	deleted *deletedSweeper
	// claimSweeper ends the apply claims whose lease ended, or is nil when the
	// server keeps no claims. assemble sets it.
	claimSweeper *claimSweeper
	// grantExpiry ends the grants whose expiry passed, or is nil when the store
	// does not end grants. assemble sets it.
	grantExpiry *grantExpirySweeper
	// historyExpiry redacts the plans and the job logs whose retention period
	// ended, or is nil when the server keeps none. assemble sets it.
	historyExpiry *historyExpirySweeper
	// changeOrders is the change order service, or nil when the server has
	// no change order store. prepareBackground sets it.
	changeOrders       *changeordersvc.Service
	changeOrderExpirer *changeordersvc.Expirer
	// access keeps the roles and grants, or is nil when the store keeps
	// none. NewServer sets it after newServices. The installation API and
	// the token service share it.
	access *access.Service
	// tempAdmins keeps the temporary administrators, or is nil when the
	// store keeps none. NewServer sets it after newServices. The expiry
	// sweep and the banner flag share it.
	tempAdmins *tempadmin.Service
}

// defaultSettings answers the settings of a server before its options.
//
//nolint:funlen // One literal that names every field of settings (exhaustruct); its length is the field count.
func defaultSettings() *settings {
	return &settings{
		accessLimits:             stateWriteGates{svc: nil, guard: nil},
		denialLimiter:            defaultDenialLimiter(),
		sourceLimit:              job.NewSourceLimit(),
		jobTokenRoutes:           jobTokenRoutes(),
		jobTokenGateRoutes:       jobTokenRoutes(),
		giveBackCounter:          claimdenial.New(nil),
		allowlistLimiter:         defaultDenialLimiter(),
		breakGlassLimitLimiter:   defaultDenialLimiter(),
		breakGlassRequestLimiter: defaultDenialLimiter(),
		tokenRefusals:            newRefusalQueue(defaultDenialLimiter()),
		devRefusal:               new(devRefusalState),
		stackRefusals:            nil,
		settingsConfig:           settingsConfig{store: nil, declarations: nil, static: nil},
		blobGuard:                nil,
		disablePulumiJournaling:  false,
		namespaceStore:           nil,
		stackStore:               nil,
		updateStore:              nil,
		checkpointStore:          nil,
		eventStore:               nil,
		secretKeys:               nil,
		secretWrapper:            nil,
		streamStop:               &streamStop{stopped: atomic.Bool{}},
		pollStop:                 newPollStop(),
		workspaceStore:           nil,
		stateStore:               nil,
		blobStore:                nil,
		blobCacheBytes:           0,
		passwordHashBudgetKiB:    localuser.DefaultHashMemoryBudgetKiB,
		scanStore:                nil,
		workspaceBlobs:           nil,
		inventoryReader:          nil,
		profiles:                 defaultProfileSettings(),
		issuerStore:              nil,
		sourceSnapshots:          sourceSnapshotSettings{store: nil},
		issuerBaseURL:            "",
		issuerOutbox:             nil,
		sinks:                    defaultSinkSettings(),
		jobStore:                 nil,
		jobTokenStore:            nil,
		triggerStore:             nil,
		triggerLimits:            nil,
		unitSettingsStore:        nil,
		driftStore:               nil,
		changeOrderStore:         nil,
		savedViewStore:           nil,
		gitHost: gitHostSettings{
			store:       nil,
			allow:       nil,
			cas:         nil,
			loopback:    false,
			checkLimits: nil,
		},
		registry:                    nil,
		idempotencyStore:            nil,
		authenticator:               nil,
		authorizer:                  nil,
		logger:                      slog.New(slog.DiscardHandler),
		now:                         time.Now,
		installation:                "",
		listenAddr:                  defaultListenAddr,
		listener:                    nil,
		consoleDir:                  "",
		allowedOrigins:              nil,
		consoleHeaders:              noConsoleHeaders(),
		proxies:                     defaultProxySettings(),
		tlsCertFile:                 "",
		tlsKeyFile:                  "",
		tlsPolicy:                   tlspolicy.Policy{},
		publicURL:                   "",
		oidcProviders:               nil,
		ldapProviders:               nil,
		providerBinds:               newProviderBinds(),
		storedLDAP:                  StoredLDAP{Passwords: nil, AllowedRanges: nil},
		ldapLoopback:                false,
		claimTiming:                 claimTiming{lease: 0, every: 0},
		casAllowed:                  nil,
		headerAllowed:               nil,
		signInLoopback:              false,
		signInRoots:                 nil,
		signInHTTPClient:            nil,
		sessionCookies:              nil,
		mfaLockoutAllowed:           false,
		consoleSignIn:               "",
		version:                     "",
		maxCheckpointBytes:          0,
		maxSecretBatchBytes:         0,
		maxStateBytes:               0,
		softDeleteRetention:         0,
		jobRetention:                defaultJobRetention(),
		maxBodyBytesInFlight:        0,
		maxPluginSpools:             0,
		maxPluginSpoolsPerPrincipal: 0,
		backup:                      defaultBackupSettings(),
		beforeServe:                 nil,
		installationKind:            "",
		kindStore:                   nil,
		instanceStore:               nil,
		agreementStore:              nil,
		bootstrapTokens:             nil,
		devSignIn:                   nil,
		checkpointDeltaCutoff:       pulumi.DefaultCheckpointDeltaCutoff,
		auditChain:                  audit.ChainOn,
		auditChainInterval:          auditChainCheckInterval,
		drainPeriod:                 0,
		ipAllowlists:                defaultIPAllowlistSettings(),
		auditSinks:                  nil,
		// One ID names this process in every claim, every lease and the worker
		// heartbeat. The store compares the owner of an expired claim with
		// the owner of a heartbeat, so two IDs in one process would count a
		// gap as a crash.
		instanceID:     instance.NewID(),
		instanceName:   "",
		auditShipper:   nil,
		auditSigner:    nil,
		durableStore:   nil,
		runners:        nil,
		sourceFilters:  nil,
		trustRules:     trustRuleSettings{store: nil, cas: nil, loopback: false},
		selfService:    selfServiceSettings{store: nil},
		jobClaimer:     nil,
		jobRecorder:    nil,
		components:     AllComponents(),
		operationLease: 0,
		watch:          nil,
		builtinStore: builtinStoreSettings{
			source: builtinStoreNone, path: "", dsn: "", config: defaultStoreConfig(), handle: nil, jobs: nil,
			open: nil, close: nil,
		},
		observed: nil,
	}
}

// defaultDenialLimiter returns the denial limiter with its default limits.
func defaultDenialLimiter() *denylimit.Limiter {
	return denylimit.New(denylimit.Config{
		Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil,
	})
}

// NewServer validates the options and wires the server together.
func NewServer(opts ...Option) (*Server, error) {
	cfg := defaultSettings()

	for _, opt := range opts {
		opt(cfg)
	}

	// The metrics exist before the built-in store, so the claimer of the
	// store options counts the operations that a claim poll skips on them.
	cfg.observed = metrics.NewServerMetrics(cfg.version, cfg.now())

	if err := applyBuiltinStore(cfg); err != nil {
		return nil, err
	}

	closeStore := cfg.builtinStore.closeFunc()

	if cfg.builtinStore.source != builtinStoreNone && cfg.settingsConfig.store == nil {
		if closeStore == nil {
			return nil, errBuiltinStoreWithoutSettings
		}

		return nil, errors.Join(errBuiltinStoreWithoutSettings, closeStore())
	}

	srv, err := buildServer(cfg)
	if err != nil {
		if closeStore == nil {
			return nil, err
		}

		return nil, errors.Join(err, closeStore())
	}

	if closeStore != nil {
		srv.closeBuiltin = &builtinStoreCloser{mu: sync.Mutex{}, close: closeStore}
	}

	return srv, nil
}

// buildServer wires the server from settings that have their built-in store.
func buildServer(cfg *settings) (*Server, error) {
	base, err := checkSettings(cfg)
	if err != nil {
		return nil, err
	}

	if cacheErr := wrapBlobCache(cfg); cacheErr != nil {
		return nil, cacheErr
	}

	if authzErr := setDefaultAuthorizer(cfg); authzErr != nil {
		return nil, authzErr
	}

	grants, tokens, err := newIdentityServices(cfg)
	if err != nil {
		return nil, err
	}

	// The auth ports need only the token service, so they exist before the
	// services. From the write below, each later reader of cfg.authenticator
	// and cfg.authorizer gets the chain, and no constructor after this point
	// can read the bare configured port. The bare port is visible only to
	// newIdentityServices above (the access service and the token service),
	// which are the named exceptions in bareAuthorizerCallers
	// (authchain_internal_test.go). This is the one write of the chain into
	// cfg: an area constructor takes the ports as arguments instead, and
	// newServices gets the authorizer as an argument for the manual lock
	// service.
	cfg.keepBootstrapTokens()

	ports, err := newAuthPorts(cfg, tokens)
	if err != nil {
		return nil, err
	}

	cfg.authenticator, cfg.authorizer = ports.authenticator, ports.authorizer
	cfg.accessLimits = ports.stateWrite
	limitIdentityServices(ports.stateWrite, grants, tokens)

	svc, err := newServices(cfg, tokens, ports.authorizer)
	if err != nil {
		return nil, err
	}

	svc.tokens, svc.access = tokens, grants

	err = svc.addCollectionServices(cfg, ports.stateWrite)
	if err != nil {
		return nil, err
	}

	if readErr := svc.addJobReads(cfg); readErr != nil {
		return nil, readErr
	}
	// The worker watch does not exist yet: prepareBackground makes it in
	// assemble. So the claims of the backup service do not go through the
	// claim recorder of the watch. The restore service and the store checks
	// get the watch.
	backups, err := newBackupService(backupInputs{
		settings: cfg.backup, store: cfg.namespaceStore, blobs: cfg.blobStore, workspaces: svc.workspaces,
		watch: nil, owner: cfg.instanceID, lease: cfg.operationLease, version: cfg.version,
		now: cfg.now, logger: cfg.logger,
	})
	if err != nil {
		return nil, err
	}

	registerBackupMetrics(cfg.observed.Registry(), backups, cfg.now)

	svc.tempAdmins, err = newTempAdminService(cfg)
	if err != nil {
		return nil, err
	}

	srv, err := assemble(cfg, base, svc, earlyParts{backups: backups, gates: ports.gates})
	if err != nil {
		return nil, err
	}

	// This write changes the store, which another server can use too. So it
	// comes last: a server that is refused changes nothing.
	setSignInFacts(cfg)

	return srv, nil
}

// earlyParts holds what NewServer builds before assemble: the installation
// backup service, or nil when no backup target is configured, and the failure
// gates of the console sign-in.
type earlyParts struct {
	backups *backup.Service
	gates   signInGates
}

// authPorts holds what newAuthPorts builds: the authenticator and the
// authorizer of the adapters, the failure gates of the console sign-in, and the
// state.write gates, whose service checks the access limits of the authorizer.
type authPorts struct {
	authenticator identity.Authenticator
	authorizer    identity.Authorizer
	gates         signInGates
	stateWrite    stateWriteGates
}

// newAuthPorts builds the authenticator chain and the authorizer chain of the
// adapters from the configured ports. The authenticator chain, from the
// inside out, is:
//
//  1. the configured authenticator, then the stored access tokens behind
//     their failure gate, then the job tokens of the runner sessions behind
//     the failure gate of their own kind;
//  2. the marks of the temporary administrators;
//  3. the refusal of dev subjects on an installation that is not dev;
//  4. the refusal of the subjects of namespace service principals.
//
// The authorizer chain, from the inside out, is the configured authorizer,
// the self actions, the namespace service rule, the IP allowlist gate, the rule
// of job tokens and their routes and then the rule of canceling jobs when the server issues job
// tokens, and the access limits when the store keeps gates. The statements here
// have this order.
func newAuthPorts(cfg *settings, tokens *accesstoken.Service) (authPorts, error) {
	var none authPorts

	jobs, units, err := jobTokenPorts(cfg)
	if err != nil {
		return none, err
	}

	authn, gates, err := gatedAuthenticator(cfg.authenticator, tokens, jobs, newGateEnv(cfg))
	if err != nil {
		return none, err
	}

	// The namespace service rule decides the principals that the server
	// builds before the self actions and the configured authorizer, so no
	// authorizer of an embedder can widen them. Every authenticated person
	// lists and revokes its own personal tokens with no grant.
	authz := allowlistGate(identity.NamespaceServiceRule{Next: identity.SelfAllowed{
		Next: cfg.authorizer, Actions: []identity.Action{
			identity.ActionTokenManageOwn, identity.ActionCallerManagePreferences, identity.ActionCallerManageSignIn,
			identity.ActionCallerManageGitHostLinks,
		},
	}}, cfg.ipAllowlists, ipAllowlistSwitch(cfg), ipAllowlistSwitchError(cfg))

	// The rule of job tokens wraps the whole chain of an embedder, so no
	// Authorizer of an embedder can widen a job token: the rule decides
	// before every other rule, and it asks them only for the unit of the job
	// of the token. A server that issues no job token keeps the chain it had.
	if units != nil {
		// The rule refuses a unit with no stable ID when it has no port. A
		// store that does not meet access.Units fails the startup here, so the
		// server never runs with every named unit route refused and no record
		// of the cause. This check does not rely on the rule or on the route
		// resolving the ID.
		unitIDs, ok := cfg.namespaceStore.(access.Units)
		if !ok {
			return none, fmt.Errorf("%w: %T", errJobTokensNeedUnitIDs, cfg.namespaceStore)
		}

		// A cancel ends each right of a job token but the last state write, the
		// unlock and the encryption while the apply step runs. No rule that can give
		// a right wraps this one: the access limits below only take rights away.
		authz = jobcancel.Rule{
			Next: jobRouteRule{Next: authz, Units: units, UnitIDs: unitIDs}, Jobs: units,
		}
	}

	// The access limits come last, after every rule that can refuse: a limit
	// only takes away what the rest of the chain allows. The access service and
	// the access token service hold the grants alone, and
	// limitIdentityServices gives them the limits.
	limited, err := limitedChain(cfg, authz)
	if err != nil {
		return none, err
	}

	authz, stateWrite := limited.authz, limited.gates

	marks, marked, err := tempAdminDecorator(authn, authz, cfg.namespaceStore, cfg.now, cfg.logger)
	if err != nil {
		return none, err
	}

	if marked {
		authn = marks
	}

	// Only opendustpan dev makes a person with a dev subject (a subject that
	// starts with principal.DevSubjectPrefix), so one on another
	// installation comes from a restored dev backup.
	if cfg.installationKind != installation.KindDev && authn != nil {
		authn = principal.RefuseDevSubjects(authn).OnRefused(devRefusalAudit(cfg))
	}

	// The server builds the namespace service principals itself, so no
	// authenticator gives one, on every kind of installation.
	if authn != nil {
		authn = principal.RefuseNamespaceServiceSubjects(authn)
	}

	return authPorts{authenticator: authn, authorizer: authz, gates: gates, stateWrite: stateWrite}, nil
}

// jobTokenPorts returns the service of the job tokens and the reader of the
// unit of a job when the server issues job tokens, and no port when it does
// not: then the chains have no member and no rule for a job token.
//
// A server that issues job tokens keeps the job store too. The rule of job
// tokens reads the unit of the job of every request, so a build without a job
// store fails here: a rule that cannot read the unit of a job must never fall
// back to a wider reach.
func jobTokenPorts(cfg *settings) (*jobtoken.Service, *jobunits.Service, error) {
	if cfg.jobTokenStore == nil {
		return nil, nil, nil
	}

	jobs := jobtoken.NewService(cfg.jobTokenStore, cfg.now)

	units, err := jobunits.New(cfg.jobStore)
	if err != nil {
		return nil, nil, fmt.Errorf("the reader of the unit of a job: %w", err)
	}

	return jobs, units, nil
}

// tempAdminDecorator marks the temporary administrators among the callers
// that next resolves, with a sign-in entry for each use and an expiry entry
// at the first use after the expiry. The second result is false when the
// store keeps no records or no principals: then next stays as it is. A store
// with records and no audit entries is an error.
func tempAdminDecorator(
	next identity.Authenticator, authz identity.Authorizer, store namespace.Store, now func() time.Time,
	logger *slog.Logger,
) (*tempadmin.Decorator, bool, error) {
	records, ok := store.(tempadmin.Store)
	if !ok {
		return nil, false, nil
	}

	principals, ok := store.(tempadmin.Principals)
	if !ok {
		return nil, false, nil
	}

	entries, err := serverAuditOf(store)
	if err != nil {
		return nil, false, err
	}

	expiry, err := housekeepingPrincipalOf("temp-admin-expiry")
	if err != nil {
		return nil, false, err
	}

	dec, err := tempadmin.NewDecorator(tempadmin.DecoratorConfig{
		Next: next, Records: records, Principals: principals, Request: requestOf,
		Expirer: records, Audit: entries, ExpiryPrincipal: expiry, ExpiryAuthorizer: authz,
		Now: now, Logger: logger,
	})
	if err != nil {
		return nil, false, fmt.Errorf("temporary administrator authenticator: %w", err)
	}

	return dec, true, nil
}

// requestOf answers the client address and the request ID that the server
// stored in ctx, for the audit entries of a temporary administrator.
func requestOf(ctx context.Context) tempadmin.Request {
	req := tempadmin.Request{SourceIP: "", RequestID: requestid.FromContext(ctx)}
	if ip := clientip.FromContext(ctx); ip.IsValid() {
		req.SourceIP = ip.String()
	}

	return req
}

// newTempAdminService builds the temporary administrator service, or nil
// when the store keeps no records: the expiry sweep stays off and the
// routes answer no flag.
func newTempAdminService(cfg *settings) (*tempadmin.Service, error) {
	store, ok := cfg.namespaceStore.(tempadmin.Store)
	if !ok {
		return nil, nil //nolint:nilnil // No record store is a valid setup: expiry never runs.
	}

	svc, err := tempadmin.NewService(tempadmin.Config{Store: store, Reviews: nil, Now: cfg.now, Logger: cfg.logger})
	if err != nil {
		return nil, fmt.Errorf("temporary administrator service: %w", err)
	}

	return svc, nil
}

// assemble mounts the adapters and routes around the services and the parts
// that NewServer built before it.
func assemble(cfg *settings, base baseurl.Resolver, svc services, early earlyParts) (*Server, error) {
	parts, err := buildServerParts(cfg, base, &svc, early)
	if err != nil {
		return nil, err
	}

	observed, mount, handlers, workers := parts.observed, parts.mount, parts.handlers, parts.workers
	started := newStartState()
	srv := &Server{
		flushDenials: workers.flush,
		handler:      withStartGate(handlers.served, started, cfg.logger),
		started:      started,
		ungated:      handlers.ungated, mounted: &mount, root: handlers.root, manualLocks: svc.manualLocks,
		logger:        cfg.logger,
		listenAddr:    cfg.listenAddr,
		listener:      cfg.listener,
		secrets:       svc.secrets,
		secretKeys:    cfg.secretKeys,
		secretWrapper: cfg.secretWrapper,
		agentKeys:     nil,
		workspaces:    svc.workspaces,
		backups:       early.backups,
		restores:      mount.restores,
		storeChecks:   mount.storeChecks, sessionKeys: mount.sessionKeys, passkeys: mount.passkeys,
		now:         cfg.now,
		registry:    observed.Registry(),
		tlsCertFile: cfg.tlsCertFile,
		tlsKeyFile:  cfg.tlsKeyFile, tlsPolicy: cfg.tlsPolicy,
		observed: observed, agreement: newAgreementStart(cfg),
		chain: mount.chain,
		ready: mount.ready, drainPeriod: cfg.drainPeriod, polls: cfg.pollStop,
		tokens: svc.tokens, tempAdmins: tempAdminSweepOf(cfg, svc.tempAdmins), grantExpiry: svc.grantExpiry,
		enrollmentCodes: mount.enrollmentCodes(),
		historyExpiry:   svc.historyExpiry,
		shipper:         parts.shipper,
		beforeServe:     cfg.beforeServe,
		deleted:         svc.deleted, claimSweeper: svc.claimSweeper,
		usedTickets:      ticketStoreOf(cfg),
		signInPruneEvery: usedTicketPruneEvery, lastAdminWarnings: workers.adminWarnings,
		signInProviders: bindingOf(cfg, mount.signIn),
		kind:            newKindState(cfg), instances: newInstanceState(cfg),
		durable: cfg.durableStore, sourceSweeper: workers.sourceSweeper,
		durableOwner: cfg.instanceID, profilePurger: workers.purger, sourceFetches: workers.fetches,
		holdSweep:  newHoldSweep(cfg),
		reconciler: workers.reconciler, artifactSweeper: workers.sweeper, writeBackCleaner: workers.cleaner,
		writeBackExecutor: workers.executor, writeBackReviews: workers.reviews, reviewEnded: workers.reviewEnded,
		itemKeyCleaner:     workers.itemKeys,
		changeOrderExpirer: svc.changeOrderExpirer,
		supersededSweeper:  svc.updates, issuer: svc.issuer,
		inactivityEvery: sweepEvery, deletedEvery: deletedSweepEvery, ipLock: newIPAllowlistLockStart(cfg),
		idempotency: cfg.idempotencyStore, idempotencyEvery: idempotencySweepEvery, signInPath: newSignInPathStart(cfg),
		profileSessions: cfg.profiles.sessions, profileSessionsEvery: profileSessionSweepEvery,
		components: cfg.components, nameLocks: nameLocksOf(cfg), storedSettings: newStoredSettingsStart(cfg),
		recordPrune: recordPrunerOf(cfg), recordPruneEvery: decisionRecordPruneEvery, closeBuiltin: nil,
		registrySweeper: workers.registry,
		watch:           cfg.watch, auditChainEvery: cfg.auditChainInterval, stateWrite: newStateWriteStart(cfg, svc),
		notifyDispatcher: workers.notifier, lockWatch: lockWatchOf(cfg), tokenWarnings: workers.warnings,
	}

	srv.bindAgentKeys(cfg)
	cfg.watch.attach(srv, observed.Registry())

	return srv, nil
}

// assembleWorkersOut holds the background workers of assemble: the denial
// flusher, the job reconciler with its artifact sweeper, the cleanup of
// write-back jobs, the token warning service and the notification dispatcher.
type assembleWorkersOut struct {
	flush       func(context.Context)
	reconciler  *job.Reconciler
	sweeper     *job.ArtifactSweeper
	registry    registrySweeper
	cleaner     *writebacksvc.Cleaner
	reviews     *writebacksvc.Reviews
	reviewEnded *githostevent.ReviewEnded
	executor    *writebacksvc.Service
	notifier    notifyRunner
	// fetches gets the code of the runner jobs.
	fetches sourceFetchRunners
	// sourceSweeper deletes the old code of the runner jobs.
	sourceSweeper *sourcesvc.Sweeper
	// purger purges the deleted profiles whose recovery window ended.
	purger profilePurger
	// itemKeys deletes the item key blobs that no record names.
	itemKeys      *itemkeycleanup.Cleaner
	warnings      *tokenwarnsvc.Service
	adminWarnings *tempadminwarnsvc.Service
}

// newCoreWorkers starts the denial flusher, the job workers, the profile purger,
// the item key cleaner and the source fetchers of assemble.
func newCoreWorkers(
	cfg *settings, svc services, observed *metrics.ServerMetrics,
) (assembleWorkersOut, error) {
	flushDenials, err := denialFlusher(cfg, svc, observed)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	reconciler, artifactSweeper, err := newJobWorkers(svc, cfg)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	purger, err := newProfilePurger(svc, cfg, observed.IncAuditAppendFailure)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	itemKeys, _, err := newItemKeyCleaner(svc, cfg)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	fetches, err := newSourceFetchRunners(cfg, svc, observed)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	return assembleWorkersOut{
		cleaner:       nil,
		reviews:       nil,
		reviewEnded:   nil,
		executor:      nil,
		purger:        purger,
		itemKeys:      itemKeys,
		warnings:      nil,
		adminWarnings: nil,
		flush:         flushDenials,
		reconciler:    reconciler,
		sweeper:       artifactSweeper,
		registry:      nil,
		notifier:      nil,
		fetches:       fetches, sourceSweeper: nil,
	}, nil
}

// assembleWorkers starts the background flushers and sweepers of assemble:
// the denial flusher and the job reconciler with its artifact sweeper.
func assembleWorkers(
	cfg *settings, svc services, observed *metrics.ServerMetrics,
) (assembleWorkersOut, error) {
	out, err := newCoreWorkers(cfg, svc, observed)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	if sweepErr := out.configureRegistrySweep(cfg); sweepErr != nil {
		return assembleWorkersOut{}, sweepErr
	}

	if sweepErr := out.setSourceSweeper(cfg, svc); sweepErr != nil {
		return assembleWorkersOut{}, sweepErr
	}
	if writeBackErr := out.configureWriteBack(svc, cfg); writeBackErr != nil {
		return assembleWorkersOut{}, writeBackErr
	}

	if warnErr := out.configureTokenWarnings(cfg, svc.tokens, svc.namespaces); warnErr != nil {
		return assembleWorkersOut{}, warnErr
	}

	if warnErr := out.configureLastAdminWarnings(cfg); warnErr != nil {
		return assembleWorkersOut{}, warnErr
	}

	dispatcher, started, err := newNotifyWorker(cfg, svc, observed)
	if err != nil {
		return assembleWorkersOut{}, err
	}

	// A nil dispatcher in the interface would be a worker that is not nil, so
	// the interface is set only for a dispatcher that started.
	if started {
		out.notifier = dispatcher
	}

	return out, nil
}

// configureWriteBack sets the workers of write-back jobs. A worker stays nil on a
// server that lacks one of its parts.
func (out *assembleWorkersOut) configureWriteBack(svc services, cfg *settings) error {
	var err error

	if out.cleaner, _, err = newWriteBackCleaner(svc, cfg); err != nil {
		return err
	}

	if out.reviews, _, err = newWriteBackReviews(svc, cfg); err != nil {
		return err
	}

	if out.reviewEnded, _, err = newReviewEnded(svc, cfg, out.reviews); err != nil {
		return err
	}

	out.executor, _, err = newWriteBackExecutor(svc, cfg)

	return err
}

// prepareBackground binds the recorder of the refused dev sign-ins and builds
// the worker watch, the sweeper of deleted units and the audit shipper, and
// sets them in cfg and svc, and builds the issuer. One registry holds every
// metric family: the request, runtime and build families, and the readiness
// failure counter of the probe.
func prepareBackground(cfg *settings, svc *services) (*metrics.ServerMetrics, *audit.Shipper, error) {
	observed := cfg.observed

	if err := cfg.devRefusal.bind(cfg, svc.namespaces, func() { observed.IncAuditAppendFailure() }); err != nil {
		return nil, nil, err
	}

	cfg.watch = newWorkerWatch(cfg)

	if err := registerBlobPurgeMetrics(observed.Registry(), cfg); err != nil {
		return nil, nil, err
	}

	registerNameLockMetrics(observed.Registry(), cfg)

	deleted, err := newDeletedSweeper(*svc, cfg, observed)
	if err != nil {
		return nil, nil, err
	}

	svc.deleted = deleted

	svc.claimSweeper, err = newClaimSweeper(cfg, *svc)
	if err != nil {
		return nil, nil, err
	}

	svc.grantExpiry, err = newGrantExpirySweeper(cfg, *svc)
	if err != nil {
		return nil, nil, err
	}

	svc.historyExpiry, err = newHistoryExpirySweeper(cfg, *svc)
	if err != nil {
		return nil, nil, err
	}

	changeOrders, err := newChangeOrderService(cfg, *svc)
	if err != nil {
		return nil, nil, err
	}

	svc.changeOrders = changeOrders.service
	svc.changeOrderExpirer = changeOrders.expirer

	shipper, err := newAuditShipper(cfg, observed)
	if err != nil {
		return nil, nil, err
	}

	cfg.auditShipper = shipper

	if svc.issuer, err = newIssuerService(*svc, cfg); err != nil {
		return nil, nil, err
	}

	// The runner protocol and the routes of the Git host use the one service,
	// so it is built before the adapters.
	if svc.forgeSvc, err = newGitHostService(cfg, svc.namespaces, observed); err != nil {
		return nil, nil, err
	}

	return observed, shipper, nil
}

// adapters holds the HTTP adapters that routes mounts.
type adapters struct {
	// neutralHandlers are the inventory, audit, context and runner
	// handlers.
	neutralHandlers

	// jobRoutes refuses a job token on a route that is not for it.
	jobRoutes jobRouteGate
	pulumi    http.Handler
	tfe       http.Handler
	tofuHTTP  http.Handler
	server    http.Handler
	// removeForged removes the forged trusted headers in front of a handler.
	removeForged func(http.Handler) http.Handler
	ready        *readiness
	maintenance  *maintenance.Watcher
	restores     *backup.RestoreService
	storeChecks  *storecheck.Service
	// passkeys is the service of the passkeys, or nil.
	passkeys *mfasvc.Service
	chain    *auditChain
	// signIn is the console sign-in, or nil with no provider.
	signIn *serverapi.SignIn
	// sessionKeys is the session key ring, or nil for a store with no
	// session keys.
	sessionKeys *sessionkeysvc.Ring
	// gitHostWebhook takes the deliveries of the webhook of a Git host. It is
	// nil when no Git host store is set.
	gitHostWebhook http.Handler
}

// enrollmentCodes returns the service of the enrollment codes, or nil when the
// server issues none.
func (a *adapters) enrollmentCodes() *mfasvc.EnrollmentCodes {
	if a.signIn == nil {
		return nil
	}

	codes, ok := a.signIn.EnrollmentCodes.(*mfasvc.EnrollmentCodes)
	if !ok {
		return nil
	}

	return codes
}

// newAdapters builds every HTTP adapter from the services and settings.
// observed is the server registry: the metrics route writes it, and the
// readiness probe counts its failures on it.
func newAdapters(
	svc services,
	cfg *settings,
	base baseurl.Resolver,
	early earlyParts,
	observed *metrics.ServerMetrics,
) (adapters, error) {
	chain, err := newAuditChain(cfg, observed)
	if err != nil {
		return adapters{}, err
	}

	maint, watcher, err := newMaintenance(svc, cfg, chain)
	if err != nil {
		return adapters{}, err
	}

	gate := bodygate.New(cfg.maxBodyBytesInFlight)

	console, err := newConsoleParts(cfg, svc, early)
	if err != nil {
		return adapters{}, err
	}

	api, err := newPulumiHandler(svc, cfg, observed, pulumiDeps{base: base, gate: gate, console: console})
	if err != nil {
		return adapters{}, err
	}

	neutral, err := newNeutralHandlers(svc, cfg, observed, console)
	if err != nil {
		return adapters{}, err
	}

	tofuHTTPAPI, err := newTofuHTTPHandler(cfg, svc, observed, gate)
	if err != nil {
		return adapters{}, err
	}

	tfeAPI, err := newTFEHandler(cfg, svc, observed, tfeDeps{base: base, gate: gate, console: console})
	if err != nil {
		return adapters{}, err
	}

	parts, err := newInstallationAPI(cfg, installationDeps{
		services: svc, backups: early.backups, maint: maint, observed: observed, chain: chain,
		policies: console.policies, signIn: console.signIn, sessionKeys: console.ring,
	})
	if err != nil {
		return adapters{}, err
	}

	mounted := adapters{
		neutralHandlers: neutral,
		// gatedRoutes builds the gate.
		jobRoutes: closedJobRouteGate(cfg.logger),
		pulumi:    api, tfe: tfeAPI, tofuHTTP: tofuHTTPAPI,
		server: parts.handler, removeForged: parts.handler.RemoveUntrustedHeaders,
		ready:       newReadiness(cfg, observed, chain),
		maintenance: watcher,
		restores:    parts.restores,
		storeChecks: parts.storeChecks, passkeys: parts.passkeys,
		chain:  chain,
		signIn: console.signIn, sessionKeys: console.ring,
		gitHostWebhook: parts.webhook,
	}

	// The server refuses to start with a route under the prefix that has no
	// valid name in the description, so it never serves a partial description.
	if _, err = mounted.describeOperations(); err != nil {
		return adapters{}, err
	}

	return mounted, nil
}

// neutralHandlers are the tool-neutral inventory API, audit API and context
// API. context is nil when the store keeps no context. decisionRecords is
// nil when the store keeps no gates.
type neutralHandlers struct {
	inventory http.Handler
	audit     http.Handler
	context   http.Handler
	// decisionRecords serves the read routes of the gate decision records,
	// or nil when the store keeps no gates.
	decisionRecords http.Handler
	// runners is the runner protocol, or nil.
	runners http.Handler
	// runnerPools is the management API of runner pools, join tokens and runners, or nil.
	runnerPools http.Handler
	// profiles is nil when no profile store is set.
	profiles http.Handler
	// issuer is nil when no issuer store is set.
	issuer http.Handler
	// sinks is nil when no sink store is set.
	sinks http.Handler
	// jobs is nil when no job store is set.
	jobs http.Handler
	// triggers is nil when no trigger store is set, or the server lacks the
	// job service that a trigger starts a plan through.
	triggers http.Handler
	// unitSettings is nil when no store of unit settings is set, or the server
	// lacks the Git host store or the runner stores that the settings check.
	unitSettings http.Handler
	// drift is nil when no drift store is set.
	drift http.Handler
	// changeOrders is nil when no change order store is set.
	changeOrders http.Handler
	// registry is nil when no registry store is set.
	registry http.Handler
	// sourceFilter is nil when no store of the source filter is set.
	sourceFilter http.Handler
	// trustRules is nil when no trust rule store is set.
	trustRules http.Handler
	// selfService is nil when no blueprint store is set.
	selfService http.Handler
	// state is the masked read of the state of a unit.
	state http.Handler
}

// newNeutralHandlers builds the tool-neutral inventory API, audit API and
// context API.
func newNeutralHandlers(
	svc services, cfg *settings, observed *metrics.ServerMetrics, console consoleParts,
) (neutralHandlers, error) {
	onFailure := func() { observed.IncAuditAppendFailure() }

	units, err := inventoryWithHolds(svc, cfg, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	entries, err := newAuditHandler(svc, cfg, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	reads, err := newUnitReadHandlers(svc, cfg, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	runners, err := newRunnerHandlers(cfg, svc, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	profileAPI, err := newProfileAPIs(svc, cfg, onFailure, console.policies)
	if err != nil {
		return neutralHandlers{}, err
	}

	jobAPIs, err := newJobAndDriftHandlers(svc, cfg, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	registries, err := newRegistryHandler(svc, cfg, console.ring, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	late, err := newTriggersAndSettingsHandlers(svc, cfg, onFailure)
	if err != nil {
		return neutralHandlers{}, err
	}

	settingAPIs, err := newNamespaceSettingHandlers(svc, cfg, onFailure, console.policies)
	if err != nil {
		return neutralHandlers{}, err
	}

	return neutralHandlers{
		inventory:       units,
		audit:           entries,
		context:         reads.context,
		decisionRecords: late.decisionRecords,
		runners:         runners.protocol,
		runnerPools:     runners.pools,
		profiles:        profileAPI.profiles,
		issuer:          profileAPI.issuer,
		sinks:           profileAPI.sinkAPI,
		jobs:            jobAPIs.jobs,
		triggers:        late.triggers,
		unitSettings:    late.unitSettings,
		registry:        registries,
		drift:           jobAPIs.drift, changeOrders: jobAPIs.changeOrders,

		sourceFilter: settingAPIs.sourceFilter,
		trustRules:   settingAPIs.trustRules,
		selfService:  settingAPIs.selfService,
		state:        reads.state,
	}, nil
}

// unitReadHandlers holds the context API and the masked read of the state of
// a unit.
type unitReadHandlers struct {
	context http.Handler
	state   http.Handler
}

// newUnitReadHandlers builds the context API and the masked read of the state
// of a unit.
func newUnitReadHandlers(svc services, cfg *settings, onFailure func()) (unitReadHandlers, error) {
	contexts, err := newContextHandler(svc, cfg, onFailure)
	if err != nil {
		return unitReadHandlers{context: nil, state: nil}, err
	}

	states, err := newStateHandler(svc, cfg, onFailure)
	if err != nil {
		return unitReadHandlers{context: nil, state: nil}, err
	}

	return unitReadHandlers{context: contexts, state: states}, nil
}

// newStateHandler builds the masked read of the state of a unit. The cursors
// of its pages are signed with a key that the process makes at start, so a
// cursor is valid only on the instance that made it, and at most for ten
// minutes.
func newStateHandler(svc services, cfg *settings, onFailure func()) (http.Handler, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	key := make([]byte, state.MinCursorKeyBytes)
	// crypto/rand.Read never returns an error: it ends the process when the
	// system has no random source.
	_, _ = rand.Read(key)

	handler, err := state.NewHandler(state.Config{
		AddressGate:    routeAddressGate(cfg),
		Namespaces:     svc.namespaces,
		Stacks:         svc.stacks,
		StackStates:    svc.updates,
		Workspaces:     svc.workspaces,
		Authenticator:  cfg.authenticator,
		Authorizer:     cfg.authorizer,
		Audit:          neutralAudit,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		Sessions:       cfg.sessionCookies,
		CursorKey:      key,
		Logger:         cfg.logger,
		Timeout:        state.ReadTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("state api: %w", err)
	}

	return handler, nil
}

// profileAPIs holds the profiles API, the issuer API and the sinks API.
type profileAPIs struct {
	profiles http.Handler
	issuer   http.Handler
	sinkAPI  http.Handler
}

// newProfileAPIs builds the profiles API, the issuer API and the sinks API.
func newProfileAPIs(
	svc services, cfg *settings, onFailure func(), policies *session.Policies,
) (profileAPIs, error) {
	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return profileAPIs{}, err
	}

	var service *profile.Service

	// newProfileHandler names the store that is missing.
	if cfg.profiles.store != nil && cfg.profiles.sessions != nil {
		service, err = sharedProfileService(svc, cfg)
		if err != nil {
			return profileAPIs{}, err
		}
	}

	deletedUnits, hasDeleted := cfg.inventoryReader.(inventory.DeletedReader)
	if !hasDeleted {
		deletedUnits = nil
	}

	inputs := profileInputs{
		profiles: service, store: cfg.profiles.store, openSessions: cfg.profiles.sessions,
		attachments: cfg.profiles.attachments, entries: cfg.namespaceStore,
		namespaces: svc.namespaces, sealer: svc.secrets,
		authenticator: cfg.authenticator, authorizer: cfg.authorizer,
		addressGate: routeAddressGate(cfg),
		sessions:    cfg.sessionCookies, policies: policies, idempotency: idem,
		denialLimiter: cfg.denialLimiter, onFailure: onFailure, logger: cfg.logger, now: cfg.now,
		retention: cfg.softDeleteRetention, fresh: freshPolicyOf(cfg), notifier: nil,
		units: jobUnits{facts: newInventoryFacts(cfg)}, deletedUnits: deletedUnits,
	}
	inputs.takeOutbox(cfg)

	profiles, err := newProfileHandler(inputs)
	if err != nil {
		return profileAPIs{}, err
	}

	issuer, err := newIssuerHandler(svc, cfg, onFailure, policies)
	if err != nil {
		return profileAPIs{}, err
	}

	sinks, err := newSinksHandler(svc, cfg, onFailure)
	if err != nil {
		return profileAPIs{}, err
	}

	return profileAPIs{profiles: profiles, issuer: issuer, sinkAPI: sinks}, nil
}

// namespaceSettingHandlers holds the source filter API and the trust rule
// API. Each is nil when its store is not set.
type namespaceSettingHandlers struct {
	sourceFilter http.Handler
	trustRules   http.Handler
	selfService  http.Handler
}

// newNamespaceSettingHandlers builds the source filter API and the trust rule
// API of the stores that cfg sets.
func newNamespaceSettingHandlers(
	svc services, cfg *settings, onFailure func(), policies *session.Policies,
) (namespaceSettingHandlers, error) {
	var (
		out namespaceSettingHandlers
		err error
	)

	if cfg.sourceFilters != nil {
		out.sourceFilter, err = newSourceFilterHandler(svc, cfg, onFailure)
		if err != nil {
			return namespaceSettingHandlers{sourceFilter: nil, trustRules: nil, selfService: nil}, err
		}
	}

	if cfg.trustRules.store != nil {
		out.trustRules, err = newTrustRuleHandler(svc, cfg, onFailure, policies)
		if err != nil {
			return namespaceSettingHandlers{sourceFilter: nil, trustRules: nil, selfService: nil}, err
		}
	}

	if cfg.selfService.store != nil {
		out.selfService, err = newSelfServiceHandler(svc, cfg, onFailure)
		if err != nil {
			return namespaceSettingHandlers{sourceFilter: nil, trustRules: nil, selfService: nil}, err
		}
	}

	return out, nil
}

// jobAPIs holds the jobs API and the drift API, which share one job service,
// and the change order API, whose change orders hold the units of jobs.
type jobAPIs struct {
	jobs         http.Handler
	drift        http.Handler
	changeOrders http.Handler
}

// newJobAndDriftHandlers builds the jobs API, the drift API and the change
// order API. One job service starts the jobs of the jobs API and the drift
// checks.
func newJobAndDriftHandlers(svc services, cfg *settings, onFailure func()) (jobAPIs, error) {
	var starter job.Starter

	none := jobAPIs{jobs: nil, drift: nil, changeOrders: nil}

	if cfg.jobStore != nil {
		service, err := newJobService(svc, cfg)
		if err != nil {
			return none, err
		}

		starter = service
	}

	jobs, err := newJobsHandler(svc, cfg, onFailure, starter)
	if err != nil {
		return none, err
	}

	drifts, err := newDriftHandler(svc, cfg, onFailure, starter)
	if err != nil {
		return none, err
	}

	changeOrders, err := newChangeOrderHandler(svc, cfg, onFailure)
	if err != nil {
		return none, err
	}

	return jobAPIs{jobs: jobs, drift: drifts, changeOrders: changeOrders.handler}, nil
}

// newReadiness builds the readiness probe: it pings the store and the blob
// store, and counts its failures on observed.
func newReadiness(cfg *settings, observed *metrics.ServerMetrics, chain *auditChain) *readiness {
	// Defense in depth: checkOptionalStores refuses a store without the check
	// of the binary minimum at the start. This assertion leaves minimum nil
	// for such a store, and the probe then fails its check binary-minimum.
	var minimum minimumChecker
	if checker, ok := cfg.namespaceStore.(minimumChecker); ok {
		minimum = checker
	}

	// A store without the write check leaves writable nil: the probe skips it.
	var writable writeChecker
	if checker, ok := cfg.namespaceStore.(writeChecker); ok {
		writable = checker
	}

	probe := newComponentReadiness(readinessSettings{
		components:  cfg.components,
		streamStop:  cfg.streamStop,
		store:       cfg.namespaceStore,
		blobs:       cfg.blobStore,
		watch:       cfg.watch,
		chainSource: chain,
		minimum:     minimum,
		writable:    writable,
		timeout:     readinessTimeout,
		failures:    observed.ReadinessFailures(),
		logger:      cfg.logger,
	})
	probe.addSinkProbe(cfg)
	probe.drainPeriod = cfg.drainPeriod

	return probe
}

// newTofuHTTPHandler builds the OpenTofu http backend adapter (ADR 49). It
// shares the workspace service with the TFE-compatible adapter; it does not
// call that adapter.
func newTofuHTTPHandler(
	cfg *settings, svc services, observed *metrics.ServerMetrics, gate *bodygate.Gate,
) (*tofuhttp.Handler, error) {
	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	handler, err := tofuhttp.NewHandler(tofuhttp.Config{
		AddressGate:   routeAddressGate(cfg),
		Authenticator: cfg.authenticator,
		Authorizer:    cfg.authorizer,
		Logger:        cfg.logger,
		Workspaces:    svc.workspaces,
		Namespaces:    svc.namespaces,
		Audit:         entries,
		Gate:          gate,
		OnAuditFailure: func() {
			observed.IncAuditAppendFailure()
		},
		DenialLimiter: cfg.denialLimiter,
		StateGuard:    svc.stateWrite.guard,
		Placer:        newWorkspacePlacer(svc),
	})
	if err != nil {
		return nil, fmt.Errorf("tofu http backend: %w", err)
	}

	return handler, nil
}

// newMaintenance builds the maintenance service and the watcher that reads
// the maintenance state for every request. A waiting change of the audit
// chain holds maintenance mode.
func newMaintenance(
	svc services, cfg *settings, chain *auditChain,
) (*maintenance.Service, *maintenance.Watcher, error) {
	maintenanceStore, ok := cfg.namespaceStore.(maintenance.Store)
	if !ok {
		return nil, nil, errMaintenanceNeedsStore
	}

	var hold func(ctx context.Context) (bool, error)
	if chain != nil {
		hold = chain.held
	}

	var jobs maintenance.Jobs

	if cfg.jobStore != nil {
		active, err := activejobs.New(cfg.jobStore)
		if err != nil {
			return nil, nil, fmt.Errorf("active jobs of the maintenance service: %w", err)
		}

		jobs = active
	}

	maint, err := maintenance.NewService(maintenance.Config{
		Store:      maintenanceStore,
		Namespaces: svc.namespaces,
		Stacks:     svc.stacks,
		Updates:    svc.updates,
		Workspaces: svc.workspaces,
		Jobs:       jobs,
		Hold:       hold,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("maintenance service: %w", err)
	}

	// The watcher measures its cache limit in wall-clock time, not the
	// injected domain clock: tests freeze the domain clock, and the limit
	// must still expire.
	watcher := maintenance.NewWatcher(maintenanceStore, nil, 0)

	return maint, watcher, nil
}

// tfeDeps are the shared parts that the TFE-compatible API takes besides the
// settings, the services and the metrics: the external base URL, the body gate
// and the session policy service, nil for a store with no session policy.
type tfeDeps struct {
	base baseurl.Resolver
	gate *bodygate.Gate
	// console holds the session policy service, nil for a store with no
	// session policy, and the session key ring, nil for a store with no
	// session keys. The registry protocol signs its file URLs with a purpose
	// key of the ring.
	console consoleParts
}

// newTFEHandler returns the TFE-compatible API handler that OpenTofu speaks
// to. base reports the external base URL for absolute URLs. observed counts
// failed audit appends: the reveal call, the state download and the single
// output route fail closed with a 500 when the append fails, so the counter
// is the alert for lost entries.
func newTFEHandler(
	cfg *settings, svc services, observed *metrics.ServerMetrics, deps tfeDeps,
) (*tfe.Handler, error) {
	base, gate, policies := deps.base, deps.gate, deps.console.policies

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	grants := grantHolders{access: svc.access}

	registryProtocol, err := newRegistryProtocol(
		cfg, grants, base.String(), deps.console.ring, func() { observed.IncAuditAppendFailure() },
	)
	if err != nil {
		return nil, err
	}

	// A nil *session.Policies must not become a non-nil interface.
	var sessionPolicy tfe.SessionPolicy
	if policies != nil {
		sessionPolicy = policies
	}

	outputChecker, err := newOutputChecker(cfg, svc)
	if err != nil {
		return nil, err
	}

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:      registryProtocol,
		Authenticator: cfg.authenticator,
		Authorizer:    cfg.authorizer,
		Sessions:      cfg.sessionCookies,
		SessionPolicy: sessionPolicy,
		AddressGate:   allowlistAddressGate(cfg.ipAllowlists, ipAllowlistSwitch(cfg), ipAllowlistSwitchError(cfg)),
		Logger:        cfg.logger,
		Namespaces:    svc.namespaces,
		Workspaces:    svc.workspaces,
		OutputChecker: outputChecker,
		BaseURL:       base,
		Audit:         entries,
		Gate:          gate,
		MaxStateBytes: cfg.maxStateBytes,
		OnAuditFailure: func() {
			observed.IncAuditAppendFailure()
		},
		DenialLimiter: cfg.denialLimiter,
		StateGuard:    svc.stateWrite.guard,
		Placer:        newWorkspacePlacer(svc),
		// The same runner pool store that the runner handlers get. Without
		// runner stores the interface is nil, so the lookup stays nil and the
		// agent token route answers 500.
		Pools: cfg.runners,
	})
	if err != nil {
		return nil, fmt.Errorf("tfe api: %w", err)
	}

	if svc.holdRelease != nil {
		release, releaseErr := serverHoldService(&svc, cfg)
		if releaseErr != nil {
			return nil, releaseErr
		}
		handler.SetHoldRelease(release)
	}
	handler.SetFreshPolicy(freshPolicyOf(cfg))

	return handler, nil
}

// checkPeriods validates the options that set a length of time.
func checkPeriods(cfg *settings) error {
	if err := checkDrainPeriod(cfg.drainPeriod); err != nil {
		return err
	}

	return checkAuditChainInterval(cfg.auditChainInterval)
}

// checkSettings validates the required options and the TLS and public URL
// settings. It returns the parsed public URL resolver.
func checkSettings(cfg *settings) (baseurl.Resolver, error) {
	if cfg.authenticator == nil {
		return baseurl.Resolver{}, fmt.Errorf("%w: WithAuthenticator", ErrMissingOption)
	}

	if cfg.namespaceStore == nil {
		return baseurl.Resolver{}, fmt.Errorf("%w: WithNamespaceStore", ErrMissingOption)
	}

	if cfg.secretKeys == nil {
		return baseurl.Resolver{}, fmt.Errorf("%w: WithSecretKeyStore", ErrMissingOption)
	}

	if cfg.workspaceStore == nil {
		return baseurl.Resolver{}, fmt.Errorf("%w: WithWorkspaceStore", ErrMissingOption)
	}

	if err := checkStoreOptions(cfg); err != nil {
		return baseurl.Resolver{}, err
	}

	if err := checkPeriods(cfg); err != nil {
		return baseurl.Resolver{}, err
	}

	if cfg.secretWrapper == nil {
		return baseurl.Resolver{}, fmt.Errorf(
			"%w: WithSecretWrapper: the server needs a key-encryption key to seal OpenTofu state and "+
				"Pulumi secrets",
			ErrMissingOption,
		)
	}

	if err := checkTLSAndAllowlist(cfg); err != nil {
		return baseurl.Resolver{}, err
	}

	if err := checkAllowedOrigins(cfg.allowedOrigins); err != nil {
		return baseurl.Resolver{}, err
	}

	if err := checkConsoleHeaders(cfg.consoleHeaders, cfg.allowedOrigins); err != nil {
		return baseurl.Resolver{}, err
	}

	base, err := baseurl.Parse(cfg.publicURL)
	if err != nil {
		return baseurl.Resolver{}, fmt.Errorf("public URL: %w", err)
	}

	return base, errors.Join(
		checkIssuerBaseURL(cfg.issuerBaseURL),
		checkRetention(cfg.softDeleteRetention),
		checkJobRetention(cfg.jobRetention),
		checkInstanceName(cfg.instanceName),
	)
}

// checkIssuerBaseURL refuses an issuer base URL that does not parse. An empty
// value is valid: the issuer then uses the public URL.
func checkIssuerBaseURL(raw string) error {
	if err := profile.CheckIssuerBaseURL(raw); err != nil {
		return fmt.Errorf("issuer base URL: %w", err)
	}

	return nil
}

// checkStoreOptions refuses a missing state store, blob store or inventory
// reader, and a set of components that names none.
func checkStoreOptions(cfg *settings) error {
	switch {
	case len(cfg.components.Names()) == 0:
		return fmt.Errorf("%w: WithComponents names no component", ErrMissingOption)
	case cfg.stateStore == nil:
		return fmt.Errorf("%w: WithStateStore", ErrMissingOption)
	case cfg.blobStore == nil:
		return fmt.Errorf("%w: WithBlobStore", ErrMissingOption)
	case cfg.inventoryReader == nil:
		return fmt.Errorf("%w: WithInventoryReader", ErrMissingOption)
	default:
		return checkOptionalStores(cfg)
	}
}

// checkOptionalStores refuses a namespace store that keeps no audit entries
// or has no check of the binary minimum, and declarations of settings that
// are not valid.
func checkOptionalStores(cfg *settings) error {
	if err := checkAuditStores(cfg); err != nil {
		return err
	}

	// The readiness probe and the start check of a restore read the check of
	// the binary minimum. A store without it does not start, so no check is
	// skipped.
	if _, ok := cfg.namespaceStore.(minimumChecker); !ok {
		return errNoMinimumCheck
	}

	return checkSettingDeclarations(cfg)
}

// checkAuditStores refuses a namespace store that keeps no audit entries. A
// refusal, a force-unlock override and a state read each write an entry, so
// the server never runs without the stores for them.
//
// Defense in depth: each adapter, each recorder and each builder below checks
// its store too. This check stays so that the server fails at the start, with
// one clear error, before any of them is built.
func checkAuditStores(cfg *settings) error {
	if _, err := auditStoreOf(cfg); err != nil {
		return err
	}

	if _, err := serverAuditOf(cfg.namespaceStore); err != nil {
		return err
	}

	return nil
}

// newWorkspaceService builds the OpenTofu workspace service, which seals
// state with secrets.
func newWorkspaceService(
	cfg *settings, namespaces *namespace.Service, secrets *secret.Service, manual *manuallock.Service,
) (*workspace.Service, *workspace.Config, error) {
	var locks workspace.ManualLocks
	if manual != nil {
		locks = manual
	}

	// The workspace service reads through the blob cache when
	// wrapBlobCache set one.
	blobs := cfg.workspaceBlobs
	if blobs == nil {
		blobs = cfg.blobStore
	}

	refusals, err := blobRefusals(cfg, workspace.StateBlobFamily())
	if err != nil {
		return nil, nil, fmt.Errorf("workspace service: %w", err)
	}

	sweepPrincipal, err := housekeepingPrincipalOf("blob-sweep")
	if err != nil {
		return nil, nil, fmt.Errorf("workspace service: %w", err)
	}

	sweepAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return nil, nil, fmt.Errorf("workspace service: %w", err)
	}

	config := workspace.Config{
		BlobSweep: workspace.SweepAccess{
			Principal: sweepPrincipal, Authorizer: cfg.authorizer, Audit: sweepAudit,
		},
		Workspaces:         cfg.workspaceStore,
		States:             cfg.stateStore,
		Blobs:              blobs,
		Namespaces:         namespaces,
		OutOfScope:         refusals,
		Sealer:             secrets,
		Logger:             cfg.logger,
		Now:                cfg.now,
		MaxStateBytes:      cfg.maxStateBytes,
		MaxPendingVersions: 0,
		Retention:          cfg.softDeleteRetention,
		ManualLocks:        locks,
		JobWrites:          jobStateWrites{claims: newJobClaimSubjects(cfg.jobStore, nil).withClock(cfg.now)},
		BlobGuard:          cfg.blobGuard,
		OnDeleteWait:       blobDeleteWait(cfg.observed),
	}
	var workspaces *workspace.Service
	if claims, ok := cfg.workspaceStore.(workspace.ClaimStore); ok {
		workspaces, err = workspace.NewServiceWithClaims(config, claims)
	} else {
		// No silent fallback: the start log names the effective value.
		cfg.logger.Warn("workspace store holds no apply claims: claim-base reads and merged uploads are off",
			slog.Bool("apply_claims", false))
		workspaces, err = workspace.NewService(config)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("workspace service: %w", err)
	}

	return workspaces, &config, nil
}

// noCollections is the membership of a store that holds no collections.
type noCollections struct{}

// CollectionOf implements stack.Membership. It answers that no collection
// holds the stack.
func (noCollections) CollectionOf(context.Context, stack.Ref) (string, bool, error) {
	return "", false, nil
}

// clockOf returns the clock of the server settings, defaulting to time.Now
// like the update service does. The journal replayer stamps the manifest of
// each checkpoint it builds with it.
func clockOf(cfg *settings) func() time.Time {
	if cfg.now != nil {
		return cfg.now
	}

	return time.Now
}

// newUpdateService builds the update service. A nil token service leaves the
// token checker nil, so the service fails closed for any update that an
// access token started.
func newUpdateService(
	cfg *settings, namespaces *namespace.Service, journal *stack.JournalEntries, tokens *accesstoken.Service,
	manual *manuallock.Service,
) (*stack.Updates, *stack.UpdatesConfig, error) {
	var checker stack.TokenChecker
	if tokens != nil {
		checker = tokens
	}

	var locks stack.ManualLocks
	if manual != nil {
		locks = manual
	}

	attachBlobGuard(cfg)

	// A store that holds no collections cannot place a stack, so every stack
	// is in no collection for it and every update write is refused: the
	// update service fails closed.
	var membership stack.Membership = noCollections{}

	if units, ok := cfg.namespaceStore.(stack.UnitCollections); ok {
		membership = stack.NewCollectionMembership(units)
	}

	sealer, err := newItemSealer(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("update service: %w", err)
	}

	sweepPrincipal, err := housekeepingPrincipalOf("checkpoint-sweep")
	if err != nil {
		return nil, nil, fmt.Errorf("update service: %w", err)
	}

	sweepAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return nil, nil, fmt.Errorf("update service: %w", err)
	}

	config := stack.UpdatesConfig{
		SupersededGrace: supersededGraceOf(newSettingService(cfg, cfg.namespaceStore)),
		CheckpointSweep: stack.SweepAccess{
			Principal: sweepPrincipal, Authorizer: cfg.authorizer, Audit: sweepAudit,
		},
		Updates:            cfg.updateStore,
		Membership:         membership,
		Checkpoints:        cfg.checkpointStore,
		Events:             cfg.eventStore,
		Namespaces:         namespaces,
		Stacks:             cfg.stackStore,
		Blobs:              cfg.blobStore,
		Refusals:           cfg.stackRefusals,
		Tokens:             checker,
		Now:                cfg.now,
		Logger:             cfg.logger,
		MaxCheckpointBytes: cfg.maxCheckpointBytes,
		Journal:            journal,
		Replayer:           cliVersionReplayer{inner: pulumijournal.NewReplayer(clockOf(cfg), "")},
		ManualLocks:        locks,
		JobWrites:          jobStackWrites{claims: newJobClaimSubjects(cfg.jobStore, nil).withClock(cfg.now)},
		BlobGuard:          cfg.blobGuard,
		OnDeleteWait:       blobDeleteWait(cfg.observed),
		Sealer:             sealer,
	}
	updates, err := stack.NewUpdates(config)
	if err != nil {
		return nil, nil, fmt.Errorf("update service: %w", err)
	}

	return updates, &config, nil
}

// checkTLSAndAllowlist validates the TLS pair, the IP allowlist switch and the
// installation kind of cfg. It keeps checkSettings under the complexity
// limit.
func checkTLSAndAllowlist(cfg *settings) error {
	if (cfg.tlsCertFile == "") != (cfg.tlsKeyFile == "") {
		missing := "WithTLS certificate file"
		if cfg.tlsCertFile != "" {
			missing = "WithTLS key file"
		}

		return fmt.Errorf("%w: %s", ErrMissingOption, missing)
	}

	allow := cfg.ipAllowlists
	if allow != nil && allow.lock != nil && allow.store == nil {
		return fmt.Errorf(
			"%w: the lists need a store: pass WithIPAllowlistStore",
			ErrMissingOption,
		)
	}

	// A lock to on with no settings store has no switch to read: the lists
	// would stay off with no word. The start refuses it.
	if allow != nil && allow.lock != nil && *allow.lock && cfg.settingsConfig.store == nil {
		return fmt.Errorf("%w: the lock of the IP allowlists needs the settings: pass WithSettings", ErrMissingOption)
	}

	return checkKindSettings(cfg)
}

// newServices builds the domain services from validated settings. It reads
// no database. Run runs the start-up checks (such as secret.CheckWrapper)
// with its own context.
//
// The authorizer is the wrapped authorizer of the one chain (newAuthPorts).
// The manual lock service gets it, so its lock, unlock and manage checks pass
// the IP allowlist gate and the namespace service rule too.
func newServices(cfg *settings, tokens *accesstoken.Service, authz identity.Authorizer) (services, error) {
	namespaces, err := namespace.NewService(
		namespace.Config{Store: cfg.namespaceStore, Now: cfg.now, Installation: cfg.installation},
	)
	if err != nil {
		return services{}, fmt.Errorf("namespace service: %w", err)
	}

	if refusalsErr := attachStackRefusals(cfg); refusalsErr != nil {
		return services{}, refusalsErr
	}

	journal, err := journalWriter(cfg)
	if err != nil {
		return services{}, fmt.Errorf("journal writer: %w", err)
	}

	manual, err := newManualLockService(cfg.namespaceStore, cfg.jobStore, cfg.now, authz)
	if err != nil {
		return services{}, err
	}

	updates, writer, err := newUpdateService(cfg, namespaces, journal, tokens, manual)
	if err != nil {
		return services{}, err
	}

	var stackLocks stack.ManualLocks
	if manual != nil {
		stackLocks = manual
	}

	stacks, err := stack.NewService(stack.Config{
		Store: cfg.stackStore, Namespaces: namespaces, Now: cfg.now, State: updates, Retention: cfg.softDeleteRetention,
		ManualLocks: stackLocks,
	})
	if err != nil {
		return services{}, fmt.Errorf("stack service: %w", err)
	}

	secrets, err := secret.NewService(secret.Config{
		Keys:          cfg.secretKeys,
		Wrapper:       cfg.secretWrapper,
		Namespaces:    namespaces,
		Now:           cfg.now,
		MaxBatchBytes: cfg.maxSecretBatchBytes,
	})
	if err != nil {
		return services{}, fmt.Errorf("secret service: %w", err)
	}

	workspaces, states, err := newWorkspaceService(cfg, namespaces, secrets, manual)
	if err != nil {
		return services{}, err
	}

	return services{
		holdRelease: holdReleaseInputsOf(cfg, authz, states, writer),
		forgeSvc:    nil,
		manualLocks: manual,
		namespaces:  namespaces,
		stacks:      stacks,
		updates:     updates,
		secrets:     secrets,
		workspaces:  workspaces,
		jobReads:    nil, changeOrders: nil, changeOrderExpirer: nil,
		tokens: nil, tempAdmins: nil, deleted: nil, claimSweeper: nil, access: nil, collections: nil,
		grantExpiry: nil, historyExpiry: nil, placements: nil, gates: nil,
		stateWrite: stateWriteGates{svc: nil, guard: nil}, issuer: nil,
	}, nil
}

// newSessionPolicyService returns the session policy service over the
// namespace store, or nil when the store keeps no session policy. Both SQL
// adapters keep it.
func newSessionPolicyService(cfg *settings) (*session.Policies, error) {
	store, ok := cfg.namespaceStore.(session.PolicyStore)
	if !ok {
		return nil, nil //nolint:nilnil // A store without a session policy is a valid setup: the routes stay unmounted.
	}

	svc, err := session.NewPolicies(session.PolicyConfig{Store: store, Now: cfg.now})
	if err != nil {
		return nil, fmt.Errorf("session policy service: %w", err)
	}

	return svc, nil
}

// Handler returns the server's root HTTP handler, for embedding in your own server.
// Handler serves requests only. It runs no start-up step: an SDK user who
// serves Handler without Run must call Start first. Until Start has
// succeeded, every route answers 503 in the error shape of its adapter,
// except GET /health/live, which answers 204. GET /health/ready answers 503
// in this time. A forgotten Start so fails at the first request, and not
// open. A response writer that wraps the one of the server needs an Unwrap
// method: an unlocked state write that meets the gates is refused when the
// handler cannot set a read deadline. A backup that a request starts waits for a worker. An SDK user who
// serves Handler without Run must call Work on the service that Backups
// returns, or no instance runs the backup. The same user must call WatchSignIns,
// or no failed passkey sign-in of a break-glass account raises an alert, and a
// break-glass sign-in has no queue of its own. Only Run ends the waiting polls of
// the runners at a stop: http.Server.Shutdown of your own server can wait up to
// 50 seconds for each of them.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// WatchSignIns does the work of the passkey sign-ins that is outside of the
// requests, until ctx is done. It loads the passkeys of the break-glass accounts,
// now and each minute, so that a flood does not hold their sign-ins. It also writes
// the counts of the failed sign-ins of these accounts, which raise the alert. After
// ctx is done it writes the counts that wait, in 10 seconds at most, and returns.
// Run calls it. An SDK user who serves Handler without Run calls it after Start in
// a goroutine, and ends ctx after the HTTP server stopped.
func (s *Server) WatchSignIns(ctx context.Context) {
	if s.passkeys == nil {
		return
	}

	var hints sync.WaitGroup

	hints.Go(func() { s.passkeys.RunGlassHints(ctx) })
	s.passkeys.RunGlassFailures(ctx)
	hints.Wait()
	s.passkeys.CountGlassFailures(context.WithoutCancel(ctx))
}

// Workspaces returns the workspace service the server was wired with.
func (s *Server) Workspaces() *workspace.Service {
	return s.workspaces
}

// Backups returns the backup service the server was wired with, or nil when
// no backup target is configured.
func (s *Server) Backups() *backup.Service {
	return s.backups
}

// Restores returns the restore service the server was wired with, or nil
// when no backup target is configured.
func (s *Server) Restores() *backup.RestoreService {
	return s.restores
}

// Metrics returns the request, build, process, runtime and readiness
// metrics the middleware records. The metrics route of issue #165 reads
// through it.
func (s *Server) Metrics() *metrics.ServerMetrics {
	return s.observed
}

// Run serves HTTP until ctx is done, then shuts down gracefully. With
// WithTLS it serves HTTPS; without it, it warns when the listen address is
// not loopback and serves plain HTTP anyway. With WithListener it serves on
// the passed listener, which wins over WithListenAddr. Without it, Run binds
// WithListenAddr itself. Either way it logs the bound address in the
// listening line, so a server on :0 reports the port it holds. Run first
// loads the certificate of WithTLS. It then runs the start-up check that
// refuses a key-encryption key that opens less than every wrapped key in the
// database, so a program that embeds the server cannot start with the wrong
// key. It then marks every running backup and every running restore failed:
// the server stopped during them.
// These are the steps of Start. Run calls Start, and does not repeat the steps
// when Start has succeeded before. When ctx
// is done before these start-up steps end, Run returns nil: the caller asked
// it to stop, and an error caused by that stop is not a failure.
func (s *Server) Run(ctx context.Context) error {
	// The row of this process goes at every return of Run, after the workers
	// stopped, also when a start-up step failed after it wrote the row.
	defer s.unregisterInstance(ctx)

	// The files of the certificate come before Start: Start records the signing
	// key and the tokens of this process, and a process that cannot serve must
	// not leave them in the record.
	tlsCfg, err := s.tlsConfig()
	if err != nil {
		return err
	}

	if startErr := s.Start(ctx); startErr != nil {
		return startUpResult(ctx, startErr)
	}

	ln, err := s.listen(ctx)
	if err != nil {
		return err
	}

	if s.durable == nil && s.components.Has(ComponentWorker) {
		// The first run of the inactivity disable ends before the hook and
		// before the server serves a request. A slow database delays the start
		// by firstSweepLimit at most: the hourly runs try again.
		firstCtx, stopFirst := context.WithTimeout(ctx, firstSweepLimit)
		s.sweepOnce(firstCtx)
		stopFirst()
	}

	if s.beforeServe != nil {
		if hookErr := s.beforeServe(ctx); hookErr != nil {
			return errors.Join(fmt.Errorf("before serve: %w", hookErr), closeListener(ln))
		}
	}

	srv := s.newHTTPServer(ln, tlsCfg)

	warnPlainHTTP(ctx, s.logger, srv.Addr, tlsCfg)

	// The chain check and the migration loop stop when Run returns, also
	// after a serve error, and Run returns only after they stopped.
	checkCtx, stopCheck := context.WithCancel(ctx)
	waitCheck := s.workerOnly(func() func() { return s.startAuditChain(checkCtx) })

	sweepCtx, stopSweeps := context.WithCancel(ctx)

	var sweeps sync.WaitGroup

	if err := s.startBackground(sweepCtx, &sweeps); err != nil {
		stopCheck()
		waitCheck()
		stopSweeps()

		return errors.Join(err, closeListener(ln))
	}

	endSignIns := s.startSignInWatch(ctx)

	// The shipper stops when Run returns, also after a serve error, and Run
	// returns only after it stopped.
	shipCtx, stopShipper := context.WithCancel(ctx)
	waitShipper := s.workerOnly(func() func() { return s.startAuditShipper(shipCtx) })

	// The backup worker releases its claim when Run returns, so another
	// instance, or this one after a restart, continues a backup in progress.
	backupCtx, stopBackups := context.WithCancel(ctx)
	waitBackups := s.workerOnly(func() func() { return s.startBackupWorker(backupCtx) })

	defer func() {
		endSignIns()
		s.flushDenialCounts(ctx)
		stopBackups()
		waitBackups()
		stopCheck()
		waitCheck()
		stopShipper()
		waitShipper()
		stopSweeps()
		sweeps.Wait()
	}()

	return s.serveUntilDone(ctx, srv, ln)
}

// startSignInWatch starts WatchSignIns. The server still answers sign-ins between the
// stop signal and the end of the HTTP server, so the end of ctx does not stop the
// work. The returned function stops it: Run calls it after the last answer, so the
// counts of these sign-ins are written too.
func (s *Server) startSignInWatch(ctx context.Context) func() {
	own, cancel := context.WithCancel(context.WithoutCancel(ctx))

	var watch sync.WaitGroup

	watch.Go(func() { s.WatchSignIns(own) })

	return func() {
		cancel()
		watch.Wait()
	}
}

// newHTTPServer returns the HTTP server that serves the handler on ln.
func (s *Server) newHTTPServer(ln net.Listener, tlsCfg *tls.Config) *http.Server {
	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		TLSConfig:         tlsCfg,
		// net/http can quote a peer in a line of this log, so a line becomes a
		// record of the server with no text of it.
		ErrorLog: log.New(defaultlog.NewWriter(s.logger, time.Now), "", 0),
	}

	if s.polls != nil {
		srv.RegisterOnShutdown(s.polls.stop)
	}

	return srv
}

// startBackupWorker claims and runs backup, restore and store check operations
// until ctx is done. The returned function waits until the workers stopped. Without a
// backup service there is nothing to run.
func (s *Server) startBackupWorker(ctx context.Context) func() {
	if s.backups == nil && s.storeChecks == nil {
		return func() {}
	}

	var wg sync.WaitGroup

	if s.backups != nil {
		wg.Go(func() { s.backups.Work(ctx) })
	}

	if s.restores != nil {
		wg.Go(func() { s.restores.Work(ctx) })
	}

	if s.storeChecks != nil {
		wg.Go(func() { s.storeChecks.Work(ctx) })
	}

	return wg.Wait
}

// flushDenialCounts writes the counts of refused requests that no entry carries
// yet. It uses a fresh context with a timeout, because
// ctx is done at shutdown.
func (s *Server) flushDenialCounts(ctx context.Context) {
	if s.flushDenials == nil {
		return
	}

	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
	defer cancel()

	s.flushDenials(flushCtx)
}

// denialFlusher returns the function that writes the counts that the shared
// limiter still holds. It uses the audit store of the namespace store, like the
// adapters.
func denialFlusher(
	cfg *settings, svc services, observed *metrics.ServerMetrics,
) (func(context.Context), error) {
	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	rec, err := refusal.New(nil, entries, svc.namespaces, cfg.logger, func() { observed.IncAuditAppendFailure() })
	if err != nil {
		return nil, fmt.Errorf("denial flusher: %w", err)
	}

	serverAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return nil, err
	}

	allowlist := allowlistAudit{store: serverAudit, limiter: cfg.allowlistLimiter, now: cfg.now, logger: cfg.logger}

	flush := joinFlushers(rec.WithLimiter(cfg.denialLimiter), allowlist)

	breakGlass := breakGlassLimitAudit{
		entries: serverAudit, limiter: cfg.breakGlassLimitLimiter, logger: cfg.logger, now: cfg.now,
		onAuditFailure: func() { observed.IncAuditAppendFailure() },
	}

	requests := breakGlassRequestAudit{
		entries: serverAudit, limiter: cfg.breakGlassRequestLimiter, logger: cfg.logger, now: cfg.now,
		onAuditFailure: func() { observed.IncAuditAppendFailure() },
	}

	tokens := tokenRefusalAudit{
		next: nil, store: serverAudit, queue: cfg.tokenRefusals, logger: cfg.logger, now: cfg.now,
		onFailure: func() { observed.IncAuditAppendFailure() },
	}

	return func(ctx context.Context) {
		flush(ctx)
		flushGiveBacks(ctx, cfg, serverAudit)
		breakGlass.flush(ctx)
		requests.flush(ctx)
		tokens.flush(ctx)
	}, nil
}

// flushGiveBacks writes the counts of the claim give-backs that no entry
// carries yet, in the installation scope.
func flushGiveBacks(ctx context.Context, cfg *settings, serverAudit audit.ServerStore) {
	if cfg.giveBackCounter == nil {
		return
	}

	job.FlushGiveBacks(ctx, serverAudit, cfg.giveBackCounter.Drain, cfg.now(), cfg.logger)
}

// denialFlush is met by the recorder of the shared limiter.
type denialFlush interface {
	Flush(ctx context.Context)
}

// joinFlushers returns the function that writes the counts of the shared
// limiter and then the counts of the allowlist gate.
func joinFlushers(shared denialFlush, allowlist allowlistAudit) func(context.Context) {
	return func(ctx context.Context) {
		shared.Flush(ctx)
		allowlist.flush(ctx)
	}
}

// flushTimeout bounds the write of the counts of refused requests at shutdown.
const flushTimeout = 5 * time.Second

// workerOnly runs start when the process runs the worker component, and
// answers the function that waits for what start began. Without the worker
// component it starts nothing and answers a function that returns at once.
func (s *Server) workerOnly(start func() func()) func() {
	if !s.components.Has(ComponentWorker) {
		return func() {}
	}

	return start()
}

// startBackground starts the job schedules and the runner for a process
// that runs the worker component. A process with only the api component
// claims nothing. It makes sure that the schedules exist in the store, so
// that a missing worker shows as a schedule that nobody claims.
func (s *Server) startBackground(ctx context.Context, sweeps *sync.WaitGroup) error {
	// Each replica reads the session key ring again, whatever its
	// components, because each one seals and opens.
	if s.sessionKeys != nil {
		sweeps.Go(func() {
			if err := s.sessionKeys.Run(ctx); err != nil {
				s.logger.ErrorContext(
					ctx,
					"the reload of the session key ring stopped",
					slog.String("error", err.Error()),
				)
			}
		})
	}

	if s.components.Has(ComponentAPI) {
		sweeps.Go(func() { s.bindWaitingProviders(ctx) })
	}

	if s.watch != nil {
		s.watch.begin(ctx)
	}

	if s.components.Has(ComponentWorker) {
		// The notification dispatcher stops with the sweeps, in the worker
		// component only.
		s.startNotifyDispatcher(ctx, sweeps)
		s.startSourceFetches(ctx, sweeps)

		return s.startSweeps(ctx, sweeps)
	}

	if s.durable == nil {
		return nil
	}

	for _, spec := range s.jobSchedules() {
		if err := durable.Ensure(ctx, s.durable, spec, s.durableOwner, s.logger); err != nil {
			return fmt.Errorf("start without the worker component: %w", err)
		}
	}

	return nil
}

// sweepEvery is the period of the inactivity disable. The inactivity period
// counts in days by default, so one run each hour is ample.
const sweepEvery = time.Hour

// firstSweepLimit bounds the run of the inactivity disable before the
// server serves.
const firstSweepLimit = time.Minute

// sweepInactive runs the inactivity disable once each inactivityEvery,
// until ctx is done. Run makes the first run before it serves.
func (s *Server) sweepInactive(ctx context.Context) {
	if s.tokens == nil {
		return
	}

	every := s.inactivityEvery
	if every <= 0 {
		every = sweepEvery
	}

	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sweepOnce(ctx)
		}
	}
}

// sweepOnce runs the inactivity disable once and the expiry of temporary
// administrators once, and counts each result. A failed run logs no error
// text, which may hold driver detail, and the next run tries again. A run
// that the server stops (ctx canceled) is not a failure. A run past its
// time limit is. While a change of the chain waits, the disable skips one
// run.
func (s *Server) sweepOnce(ctx context.Context) {
	if s.tokens != nil {
		s.sweepTokensOnce(ctx)
	}

	if s.tempAdmins != nil {
		s.sweepTempAdminsOnce(ctx)
	}
}

// sweepTokensOnce runs the inactivity disable once as the housekeeping
// principal of the token sweep, and counts the result. A revoked grant of the
// principal fails the run with a denied entry. While a change of the chain
// waits, it skips one run.
func (s *Server) sweepTokensOnce(ctx context.Context) {
	if s.chainChangeWaits(ctx) {
		return
	}

	sweeper, err := housekeepingPrincipalOf("token-sweep")
	if err != nil {
		s.observed.ObserveSweep(metrics.SweepFailure)
		s.logger.WarnContext(ctx, "inactivity disable failed: no housekeeping principal")

		return
	}

	res, err := s.tokens.SweepScheduled(ctx, sweeper)

	switch {
	case err != nil && !errors.Is(ctx.Err(), context.Canceled):
		s.observed.ObserveSweep(metrics.SweepFailure)
		s.logger.WarnContext(ctx, "inactivity disable failed")
	case err != nil:
	case len(res.Tokens) > 0 || len(res.Principals) > 0:
		s.observed.ObserveSweep(metrics.SweepSuccess)
		s.logger.InfoContext(ctx, "inactivity disable",
			slog.Int("tokens", len(res.Tokens)), slog.Int("principals", len(res.Principals)))
	default:
		s.observed.ObserveSweep(metrics.SweepSuccess)
	}
}

// sweepTempAdminsOnce disables the temporary administrators whose fixed
// time ended, as the housekeeping principal of their expiry, each with its
// expiry entry, and counts the result.
func (s *Server) sweepTempAdminsOnce(ctx context.Context) {
	done, err := s.tempAdmins.run(ctx)

	switch {
	case err != nil && !errors.Is(ctx.Err(), context.Canceled):
		s.observed.ObserveSweep(metrics.SweepFailure)
		s.logger.WarnContext(ctx, "temporary administrator expiry failed")
	case err != nil:
	case len(done) > 0:
		s.observed.ObserveSweep(metrics.SweepSuccess)
		s.logger.InfoContext(ctx, "temporary administrator expiry", slog.Int("principals", len(done)))
	default:
		s.observed.ObserveSweep(metrics.SweepSuccess)
	}
}

// startUpResult answers the result of Run when a start-up step fails with
// err: nil when ctx is done, because the caller asked Run to stop and an
// error caused by that stop is not a failure, else err.
func startUpResult(ctx context.Context, err error) error {
	select {
	case <-ctx.Done():
		return nil
	default:
		return err
	}
}

// tlsConfig loads the TLS configuration when a certificate is set, else
// returns nil without an error for plain HTTP.
func (s *Server) tlsConfig() (*tls.Config, error) {
	if s.tlsCertFile == "" {
		//nolint:nilnil // No certificate without an error means plain HTTP.
		return nil, nil
	}

	cert, err := tls.LoadX509KeyPair(s.tlsCertFile, s.tlsKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS certificate: %w", err)
	}

	minVersion := s.tlsPolicy.Listener()

	// The protocols are the ones that ServeTLS offers. The hook answers this
	// same configuration, not the clone that ServeTLS makes, so the list must
	// be set here: otherwise a client gets HTTP/1.1 and not HTTP/2.
	cfg := &tls.Config{
		// The main listener never requests a client certificate. The
		// handshake comes before routing, so a request here would apply to
		// each route: a browser would ask the person to select a
		// certificate, and every tool API connection would carry one.
		ClientAuth:   tls.NoClientCert,
		MinVersion:   minVersion,
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h2", "http/1.1"},
	}

	// The hook only logs. It answers the same configuration, so crypto/tls
	// fails a handshake that offers no allowed version. The server never
	// retries with another version by itself.
	cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		s.logRefusedVersion(hello, minVersion)

		return cfg, nil
	}

	return cfg, nil
}

// logRefusedVersion writes one warn line when the client offers no version that
// the listener allows. The line names the listener, the client, the highest
// version that the client offers and the setting that allows TLS 1.2.
func (s *Server) logRefusedVersion(hello *tls.ClientHelloInfo, minVersion uint16) {
	highest := highestVersion(hello.SupportedVersions)
	if highest >= minVersion {
		return
	}

	var listener, client string

	if hello.Conn != nil {
		listener = hello.Conn.LocalAddr().String()
		client = hello.Conn.RemoteAddr().String()
	}

	attrs := []any{
		slog.String("listener", listener),
		slog.String("client", client),
		slog.String("client_max_version", versionName(highest)),
		slog.String("setting", "--allow-tls12"),
	}

	if minVersion == tls.VersionTLS12 {
		s.logger.Warn("TLS handshake refused: the client offers no TLS 1.2 or TLS 1.3", attrs...)

		return
	}

	s.logger.Warn("TLS handshake refused: the client offers no TLS 1.3", attrs...)
}

// highestVersion answers the highest TLS version in versions, or 0 when there
// is none.
func highestVersion(versions []uint16) uint16 {
	var highest uint16

	for _, v := range versions {
		if v > highest {
			highest = v
		}
	}

	return highest
}

// versionName answers the name of a TLS version for the log, or "none" for 0.
func versionName(v uint16) string {
	switch v {
	case 0:
		return "none"
	case tls.VersionTLS10:
		return "TLS 1.0"
	case tls.VersionTLS11:
		return "TLS 1.1"
	case tls.VersionTLS12:
		return "TLS 1.2"
	case tls.VersionTLS13:
		return "TLS 1.3"
	default:
		return "unknown"
	}
}

// listen answers the listener Run serves on: the passed listener when
// WithListener is set, else a new binding of the listen address.
func (s *Server) listen(ctx context.Context) (net.Listener, error) {
	if s.listener != nil {
		return s.listener, nil
	}

	//nolint:exhaustruct_v5 // The server listens with defaults; only the network and address matter.
	lc := &net.ListenConfig{}

	ln, err := lc.Listen(ctx, "tcp", s.listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}

	return ln, nil
}

// warnPlainHTTP logs a warning when addr serves plain HTTP off loopback.
func warnPlainHTTP(ctx context.Context, logger *slog.Logger, addr string, tlsCfg *tls.Config) {
	if tlsCfg != nil || isLoopbackListenAddr(addr) {
		return
	}

	logger.WarnContext(ctx, "serving plain HTTP on a non-loopback address", slog.String("addr", addr))
}

// serveUntilDone serves srv on ln until ctx is done, then shuts down
// gracefully. It logs the bound address, so a server on :0 reports the
// port it holds.
func (s *Server) serveUntilDone(ctx context.Context, srv *http.Server, ln net.Listener) error {
	boundAddr := ln.Addr().String()
	serveErr := make(chan error, 1)

	go func() {
		s.logger.InfoContext(ctx, "listening", slog.String("addr", boundAddr))

		if srv.TLSConfig != nil {
			// ServeTLS, not Serve on a tls listener, so the server keeps
			// HTTP/2. The certificate is already in TLSConfig, so the file
			// arguments stay empty.
			serveErr <- srv.ServeTLS(ln, "", "")
		} else {
			serveErr <- srv.Serve(ln)
		}
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	if err := s.drain(ctx, serveErr); err != nil {
		return err
	}

	return shutdownServer(ctx, srv, serveErr)
}

// drain makes GET /health/ready answer 503, then keeps serving for
// s.drainPeriod, so a load balancer takes this instance out of its pool
// before the listener closes. It ends early with the serve error when the
// server stops serving during the drain.
func (s *Server) drain(ctx context.Context, serveErr <-chan error) error {
	if s.ready != nil {
		s.ready.drain()
	}

	s.logger.InfoContext(ctx, "draining: readiness answers 503", slog.Duration("period", s.drainPeriod))

	if s.drainPeriod <= 0 {
		return nil
	}

	timer := time.NewTimer(s.drainPeriod)
	defer timer.Stop()

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-timer.C:
		return nil
	}
}

// closeListener closes ln after a failed start and answers the close
// error, wrapped, or nil.
func closeListener(ln net.Listener) error {
	if err := ln.Close(); err != nil {
		return fmt.Errorf("close listener: %w", err)
	}

	return nil
}

// shutdownServer shuts down srv after ctx is done and reports the serve
// result: a clean close reads ErrServerClosed.
func shutdownServer(ctx context.Context, srv *http.Server, serveErr <-chan error) error {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}

	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// startUp runs the start-up steps of Run in order: the key check of ADR 23.
// It writes no backup row: a running backup is a durable operation, and the
// instance that holds its claim, or another one after the lease ends, owns
// the row. The store adapters already name the step in their error text, so
// startUp adds no second prefix.
func (s *Server) startUp(ctx context.Context) error {
	if err := s.claimInstallationKind(ctx); err != nil {
		return err
	}

	if err := s.registerInstance(ctx); err != nil {
		return err
	}

	s.warnDevPrincipals(ctx)

	if err := secret.CheckWrapper(ctx, s.secretKeys, s.secretWrapper); err != nil {
		return err
	}

	if keys, ok := s.secretKeys.(secret.InstallationKeyStore); ok {
		if err := secret.CheckInstallationWrapper(ctx, keys, s.secretWrapper); err != nil {
			return err
		}
	}

	return nil
}

// isLoopbackListenAddr reports whether addr binds only the loopback
// interface. An empty host binds every interface, so it is not loopback. A
// name that is not an IP address counts as loopback only for localhost.
func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}

	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}

	return ip.IsLoopback()
}

// pulumiDeps are the shared parts that the Pulumi CLI API takes besides the
// domain services: the base URL resolver, the body gate and the session
// policy service. The policy service is nil for a store with no sessions.
type pulumiDeps struct {
	base baseurl.Resolver
	gate *bodygate.Gate
	// console holds the session policy service, nil for a store with no
	// sessions, and the session key ring, nil for a store with no session
	// keys. The registry lookup signs the plugin download URLs with a purpose
	// key of the ring.
	console consoleParts
}

// newPulumiHandler builds the Pulumi CLI API from the domain services.
// observed counts failed audit appends: the decrypt audit routes still
// answer 204 when the append fails, so the counter is the alert for lost
// entries.
func newPulumiHandler(
	svc services, cfg *settings, observed *metrics.ServerMetrics, deps pulumiDeps,
) (http.Handler, error) {
	base, gate, policies := deps.base, deps.gate, deps.console.policies

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	// A nil *session.Policies must not become a non-nil interface.
	var sessionPolicy pulumi.SessionPolicy
	if policies != nil {
		sessionPolicy = policies
	}

	grants := grantHolders{access: svc.access}

	regSvc, err := newRegistryService(
		cfg,
		grants,
		deps.console.ring,
		func() { observed.IncAuditAppendFailure() },
	)
	if err != nil {
		return nil, err
	}

	// A nil *service.Service must not become a non-nil interface.
	var lookup pulumi.RegistryLookup
	if regSvc != nil {
		lookup = regSvc
	}

	handler, err := pulumi.NewHandlerWithDependents(pulumi.Config{
		Stacks:        svc.stacks,
		Updates:       svc.updates,
		Secrets:       svc.secrets,
		Namespaces:    svc.namespaces,
		Authenticator: cfg.authenticator,
		Authorizer:    cfg.authorizer,
		Sessions:      cfg.sessionCookies,
		SessionPolicy: sessionPolicy,
		AddressGate: allowlistAddressGate(
			cfg.ipAllowlists,
			ipAllowlistSwitch(cfg),
			ipAllowlistSwitchError(cfg),
		),
		Logger:               cfg.logger,
		BaseURL:              base,
		MaxBodyBytesInFlight: cfg.maxBodyBytesInFlight,
		Gate:                 gate,
		Audit:                entries,
		OnAuditFailure: func() {
			observed.IncAuditAppendFailure()
		},
		DenialLimiter:           cfg.denialLimiter,
		CheckpointDeltaCutoff:   cfg.checkpointDeltaCutoff,
		DisablePulumiJournaling: cfg.disablePulumiJournaling,
		StateGuard:              svc.stateWrite.guard,
		Placer:                  newStackPlacer(svc),
		Registry:                lookup,
	}, dependentSources(cfg, svc.collections))
	if err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}

	handler.SetFreshPolicy(freshPolicyOf(cfg))

	return handler, nil
}

// newAuditHandler builds the tool-neutral audit API from the namespace
// service and the audit store. The store comes from the namespace store:
// every SQL adapter serves all ports from one database connection. A custom
// store that keeps no audit entries fails here with a clear error.
func newAuditHandler(svc services, cfg *settings, onFailure func()) (http.Handler, error) {
	entries, ok := cfg.namespaceStore.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no audit entries: %w", ErrMissingOption)
	}

	// A store that keeps no EntryReader answers 501 on the read of one
	// entry; the SQL stores keep one.
	reader, ok := cfg.namespaceStore.(audit.EntryReader)
	if !ok {
		reader = nil
	}

	// A store that keeps no ObjectLister answers 501 on a list with objectID;
	// the SQL stores keep one.
	objects, ok := cfg.namespaceStore.(audit.ObjectLister)
	if !ok {
		objects = nil
	}

	handler, err := auditapi.NewHandler(auditapi.Config{
		AddressGate:   routeAddressGate(cfg),
		Namespaces:    svc.namespaces,
		Entries:       entries,
		EntryReader:   reader,
		ObjectLister:  objects,
		Authenticator: cfg.authenticator,
		Authorizer:    cfg.authorizer,
		Sessions:      cfg.sessionCookies,
		Logger:        cfg.logger,

		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
	})
	if err != nil {
		return nil, fmt.Errorf("audit api: %w", err)
	}

	return handler, nil
}

// newContextHandler builds the tool-neutral context API on the namespace store
// when that store also keeps context. A custom store without context gets no
// context API: its routes are not served and the rest of the API works as
// before.
func newContextHandler(svc services, cfg *settings, onFailure func()) (http.Handler, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	store, ok := cfg.namespaceStore.(objectcontext.Store)
	if !ok {
		return nil, nil //nolint:nilnil // No context API: the store keeps no context.
	}

	deleted, ok := cfg.inventoryReader.(inventory.DeletedReader)
	if !ok {
		return nil, fmt.Errorf("inventory reader reads no deleted units: %w", ErrMissingOption)
	}

	writer, err := objectcontext.NewWriter(objectcontext.WriterConfig{
		Store:      store,
		Namespaces: cfg.namespaceStore,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("context writer: %w", err)
	}

	handler, err := contextapi.NewHandler(contextapi.Config{
		AddressGate:   routeAddressGate(cfg),
		Namespaces:    svc.namespaces,
		Units:         cfg.inventoryReader,
		Deleted:       deleted,
		Collections:   svc.collections,
		Drift:         cfg.driftStore,
		Entries:       store,
		Writer:        writer,
		Authenticator: cfg.authenticator,
		Authorizer:    cfg.authorizer,
		Sessions:      cfg.sessionCookies,
		Logger:        cfg.logger,

		Audit:          neutralAudit,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
	})
	if err != nil {
		return nil, fmt.Errorf("context api: %w", err)
	}

	return handler, nil
}

// writeOnceFamilies are the directories, inside the scope of one namespace
// ("namespaces/<namespace ID>/"), of the blob key families that the cache
// keeps: a key in them never holds other bytes, also after a delete. OpenTofu
// state versions have such keys. Pulumi checkpoints and journal batches do
// not: a retry or a restore can write a deleted key again. The list never
// holds the namespace directory itself, which would cache them too.
//
//nolint:gochecknoglobals // A fixed list; Go has no constant slices.
var writeOnceFamilies = []string{"tofu"}

// writeOnceKey reports whether key is in a write-once family of a namespace:
// "namespaces/<namespace ID>/<family>/...", with a valid namespace ID. The
// match is on whole segments, so a family name that only starts the same
// ("tofu-x") or a key of no namespace does not match.
func writeOnceKey(key blob.Key) bool {
	parts := strings.SplitN(key.String(), "/", writeOnceKeyParts)
	if len(parts) != writeOnceKeyParts || parts[0] != "namespaces" || parts[3] == "" {
		return false
	}

	if _, err := namespace.ParseID(parts[1]); err != nil {
		return false
	}

	return slices.Contains(writeOnceFamilies, parts[2])
}

// writeOnceKeyParts is the number of parts that writeOnceKey reads: "namespaces",
// the namespace ID, the family, and the rest of the key.
const writeOnceKeyParts = 4

// wrapBlobCache sets the blob store of the workspace service: the in-process
// cache over the blob store when WithBlobCache sets a size, else the blob
// store itself. Backups, restores, Pulumi updates and audit checkpoints read
// the blob store without the cache.
func wrapBlobCache(cfg *settings) error {
	cfg.workspaceBlobs = cfg.blobStore

	switch {
	case cfg.blobCacheBytes < 0:
		return fmt.Errorf("%w: WithBlobCache needs 0 or more bytes, got %d", ErrInvalidOption, cfg.blobCacheBytes)
	case cfg.blobCacheBytes == 0:
		return nil
	default:
	}

	cached, err := blobcache.New(cfg.blobStore, blobcache.Config{
		MaxBytes:       cfg.blobCacheBytes,
		MaxObjectBytes: 0,
		Cacheable:      writeOnceKey,
	})
	if err != nil {
		return fmt.Errorf("blob cache: %w", err)
	}

	cfg.workspaceBlobs = cached

	return nil
}

// checkRetention refuses a soft-delete retention below
// MinSoftDeleteRetention. Zero means the domain default.
func checkRetention(d time.Duration) error {
	if d != 0 && d < MinSoftDeleteRetention {
		return fmt.Errorf("%w: WithSoftDeleteRetention needs at least %s, got %s",
			ErrInvalidOption, MinSoftDeleteRetention, d)
	}

	return nil
}

// newInventoryHandler builds the tool-neutral inventory API from the
// namespace service, the inventory reader and the restore and purge of each
// tool (ADR 47). Every SQL adapter also reads the deleted units through the
// inventory reader. A custom reader that keeps no deleted units fails here
// with a clear error.
func newInventoryHandler(svc services, cfg *settings, onFailure func()) (*inventoryapi.Handler, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	deleted, ok := cfg.inventoryReader.(inventory.DeletedReader)
	if !ok {
		return nil, fmt.Errorf("inventory reader reads no deleted units: %w", ErrMissingOption)
	}

	// A reader with no change log still serves the live list; only a request
	// with the at value fails.
	history := historyOf(cfg.inventoryReader)

	lifecycles, err := lifecyclesByTool(svc, cfg)
	if err != nil {
		return nil, err
	}

	// The move check is the escalation check of the access service. A store
	// with no roles and grants gives no checker, so a move is refused there.
	grants, err := newAccessService(cfg)
	if err != nil {
		return nil, err
	}

	var moves inventoryapi.MoveChecker
	if grants != nil {
		moves = grants
	}

	views, err := newViewsConfig(cfg)
	if err != nil {
		return nil, err
	}

	outputSharing, outputs, err := newOutputSharingParts(cfg, svc)
	if err != nil {
		return nil, err
	}

	handler, err := inventoryapi.NewHandlerWithDependents(inventoryapi.Config{
		AddressGate:   routeAddressGate(cfg),
		Views:         views,
		OutputSharing: outputSharing,
		Outputs:       outputs,
		Namespaces:    svc.namespaces,
		Units:         cfg.inventoryReader,
		Deleted:       deleted,
		History:       history,
		Lifecycles:    lifecycles,
		ReadScope:     newDeletedReadScope(cfg.authorizer, svc.collections, deleted),
		Collections:   svc.collections,
		Placements:    svc.placements,
		Locks:         svc.manualLocks,
		Records:       cfg.idempotencyStore,
		Moves:         moves,
		Authenticator: cfg.authenticator,
		Authorizer:    cfg.authorizer,
		Sessions:      cfg.sessionCookies,
		PublicURL:     strings.TrimSpace(cfg.publicURL),
		Logger:        cfg.logger,
		Now:           cfg.now,

		Audit:          neutralAudit,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		StateGuard:     svc.stateWrite.guard,
	}, dependentSources(cfg, svc.collections))
	if err != nil {
		return nil, fmt.Errorf("inventory api: %w", err)
	}

	return handler, nil
}

// historyOf returns the change log reader of r, or nil when r keeps none.
func historyOf(r inventory.Reader) inventory.HistoryReader { //nolint:ireturn // The optional port of the reader.
	if history, ok := r.(inventory.HistoryReader); ok {
		return history
	}

	return nil
}

// lifecyclesByTool returns unitLifecycles by the name of the tool.
func lifecyclesByTool(svc services, cfg *settings) (map[string]inventory.Lifecycle, error) {
	stacks, workspaces, err := unitLifecycles(svc, cfg)
	if err != nil {
		return nil, err
	}

	return map[string]inventory.Lifecycle{pulumiTool: stacks, opentofuTool: workspaces}, nil
}

// unitLifecycles returns the restore and purge of each tool. The
// inventory API and the retention sweep share them.
func unitLifecycles(svc services, cfg *settings) (pulumiLifecycle, opentofuLifecycle, error) {
	blobs := blobPurger{logger: cfg.logger}

	fileSets, err := newFileSetPurger(cfg)
	if err != nil {
		return pulumiLifecycle{}, opentofuLifecycle{}, err
	}

	return pulumiLifecycle{stacks: svc.stacks, updates: svc.updates, fileSets: fileSets, blobs: blobs},
		opentofuLifecycle{workspaces: svc.workspaces, fileSets: fileSets, blobs: blobs}, nil
}

// installationDeps carries the services of the installation API.
type installationDeps struct {
	services services
	backups  *backup.Service
	maint    *maintenance.Service
	observed *metrics.ServerMetrics
	chain    *auditChain
	// policies is the session policy service, nil for a store with no
	// session policy. signIn is the console sign-in, nil with no provider.
	policies *session.Policies
	signIn   *serverapi.SignIn
	// sessionKeys is the session key ring, or nil.
	sessionKeys *sessionkeysvc.Ring
}

// newInstallationAPI builds the restore service, the store check service, the
// parts of the installation API that need the principals, and the
// tool-neutral installation API, in this order. It is assembly: it calls the
// constructors of the backup area and of the installation area.
func newInstallationAPI(cfg *settings, deps installationDeps) (installationParts, error) {
	none := installationParts{handler: nil, restores: nil, storeChecks: nil, webhook: nil, passkeys: nil}

	restores, err := newRestoreService(restoreInputs{
		settings: cfg.backup, store: cfg.namespaceStore, blobs: cfg.blobStore, watch: cfg.watch,
		backups: deps.backups, maint: deps.maint, chain: deps.chain, key: cfg.secretWrapper,
		installation: cfg.installation.String(), owner: cfg.instanceID, lease: cfg.operationLease,
		now: cfg.now, logger: cfg.logger, accessSetting: restoreAccessSettingReader(cfg),
		accessSettingStatic: restoreAccessSettingStaticReader(cfg),
		signInPath:          signInPathOf(cfg),
	})
	if err != nil {
		return none, err
	}

	bindAuditChain(deps.chain, deps.maint, restores, cfg)

	checks, _, err := newStoreCheckService(cfg, deps.maint)
	if err != nil {
		return none, err
	}

	principals, err := newPrincipalService(cfg, deps.services.access)
	if err != nil {
		return none, err
	}

	svc, err := newInstallationServices(cfg, deps, principals)
	if err != nil {
		return none, err
	}

	reach, err := reachConfig(cfg)
	if err != nil {
		return none, err
	}

	serverAPI, err := newServerHandler(&serverHandlerInputs{
		proxies:       cfg.proxies,
		lockStatic:    ipAllowlistStatic(cfg),
		authenticator: cfg.authenticator, authorizer: cfg.authorizer, addressGate: routeAddressGate(cfg),
		store: cfg.namespaceStore, namespaces: deps.services.namespaces, access: deps.services.access,
		reach:  reach,
		tokens: deps.services.tokens, deleted: deps.services.deleted, stateWrite: deps.services.stateWrite.effective(),
		cursors: cfg.secretWrapper, fresh: freshPolicyOf(cfg),
		backups: deps.backups, restores: restores, checks: checks, maintenance: deps.maint,
		observed: deps.observed, chain: deps.chain, policies: deps.policies, signIn: deps.signIn,
		consoleSignIn: cfg.consoleSignIn,
		sessionKeys:   deps.sessionKeys,
		principals:    principals, gates: svc.gates, proxyRules: svc.proxyRules, forgeService: svc.gitHost.service,
		agent:       svc.agent,
		idempotency: svc.gitHost.idem, extras: svc.extras,
		shipper: cfg.auditShipper, workers: cfg.watch, instances: cfg.instanceStore,
		agreement:        agreementRecord(cfg),
		installationKind: cfg.installationKind, denialLimiter: cfg.denialLimiter,
		version: cfg.version, logger: cfg.logger, now: cfg.now,
	})
	if err != nil {
		return none, err
	}

	// Each API shares this check of the session, so one rule covers the reveal of
	// a secret on each of them and the access token service.
	if cfg.sessionCookies != nil {
		cfg.sessionCookies.SetStepRule(serverAPI.StepRule)
	}

	return installationParts{
		handler: serverAPI, restores: restores, storeChecks: checks, webhook: svc.gitHost.webhook,
		passkeys: svc.extras.passkeys,
	}, nil
}

// installationParts holds what newInstallationAPI builds: the installation API
// and the services that the server runs in its worker.
type installationParts struct {
	handler     *serverapi.Handler
	restores    *backup.RestoreService
	storeChecks *storecheck.Service
	passkeys    *mfasvc.Service
	// webhook takes the deliveries of the Git host webhook, or is nil when no
	// Git host store is set.
	webhook http.Handler
}

// forgeLinkStore is what a SQL store gives for the links from Git host accounts
// to principals.
type forgeLinkStore interface {
	ForgeLinks() forgelink.Store
}

// newForgeLinkService builds the service of the Git host account links from the
// namespace store, or returns nil when the store keeps no links or no
// principals. Both SQL adapters keep both. A nil service makes the routes
// answer 501.
func newForgeLinkService(st namespace.Store, now func() time.Time) *forgelinksvc.Service {
	store, ok := st.(forgeLinkStore)
	if !ok {
		return nil
	}

	people, ok := st.(forgelink.People)
	if !ok {
		return nil
	}

	return forgelinksvc.NewService(store.ForgeLinks(), people, now, nil)
}

// sweepAuditLog is the audit log of the installation of a housekeeping
// service. A named type keeps housekeepingSweepOf from returning an interface.
type sweepAuditLog struct{ audit.ServerStore }

// housekeepingSweepOf returns the principal of the housekeeping purpose name
// and the audit log of the installation that receives the entry of a denied
// run of the purpose. The caller adds the authorizer chain of the server. It
// answers ErrMissingOption when the purpose is not in the closed list or the
// namespace store keeps no audit log of the installation: no sweep runs
// without its principal and its audit log.
func housekeepingSweepOf(cfg *settings, name string) (identity.Principal, sweepAuditLog, error) {
	var (
		none      sweepAuditLog
		noPrincip identity.Principal
	)

	purposePrincipal, err := housekeepingPrincipalOf(name)
	if err != nil {
		return noPrincip, none, err
	}

	entries, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return noPrincip, none, err
	}

	return purposePrincipal, sweepAuditLog{ServerStore: entries}, nil
}

// housekeepingPrincipalOf returns the principal of the housekeeping purpose
// name. It answers ErrMissingOption when the purpose is not in the closed
// list: no sweep runs without its principal.
func housekeepingPrincipalOf(name string) (identity.Principal, error) {
	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		var none identity.Principal

		return none, fmt.Errorf("housekeeping purpose %s: %w", name, ErrMissingOption)
	}

	return principal.Housekeeping(purpose), nil
}

// auditStoreOf returns the audit store of the namespace store. It answers
// ErrMissingOption when the store keeps none, so that no adapter and no
// recorder runs without an audit store. Every refusal and every override
// writes an entry, so the server does not start without this store.
//
//nolint:ireturn // The two SQL adapters share no concrete store type, so the caller keeps the port.
func auditStoreOf(cfg *settings) (audit.Store, error) {
	entries, ok := cfg.namespaceStore.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("%w: WithNamespaceStore store must also implement audit.Store, "+
			"for the entries of refusals and overrides", ErrMissingOption)
	}

	return entries, nil
}

// serverAuditOf returns the audit store of the scope @server. It answers
// ErrMissingOption when the namespace store keeps none. Both SQL adapters keep
// it.
//
//nolint:ireturn // The two SQL adapters share no concrete store type, so the caller keeps the port.
func serverAuditOf(store namespace.Store) (audit.ServerStore, error) {
	entries, ok := store.(audit.ServerStore)
	if !ok {
		return nil, fmt.Errorf("%w: WithNamespaceStore store must also implement audit.ServerStore, "+
			"for the entries of the installation scope", ErrMissingOption)
	}

	return entries, nil
}

// adminSubjects is met by an authenticator that signs in bootstrap
// administrators with no grant, as identity.StaticTokens does.
type adminSubjects interface {
	AdminSubjects() []string
}

// adminSubjectsOf returns the subjects of the bootstrap administrators of
// authn, or none when authn does not name them.
func adminSubjectsOf(authn identity.Authenticator) []string {
	if a, ok := authn.(adminSubjects); ok {
		return a.AdminSubjects()
	}

	return nil
}

// newPrincipalService builds the principal and group service (ADR 52) from
// the namespace store, or returns nil when the store keeps no principals.
// Every SQL adapter serves all ports from one database connection, so the
// namespace store is the principal store too. The access service, when the
// store keeps grants, guards the membership changes and the deletes: each
// one gives or takes the grants of a principal or a group.
func newPrincipalService(cfg *settings, grants *access.Service) (*principal.Service, error) {
	store, ok := cfg.namespaceStore.(principal.Store)
	if !ok {
		return nil, nil //nolint:nilnil // No principal store is a valid setup: the routes answer 501.
	}

	// Without grants, only an administrator changes who holds them (none do).
	var guard principal.Guard = principal.AdminOnlyGuard{}

	var tokens principal.Tokens

	var reach principal.GroupReach

	if grants != nil {
		guard = grants
		tokens = grants
		reach = grants
	}

	// Both SQL adapters keep the temporary administrators, so a sign-in
	// through an identity provider cannot name one.
	var temps principal.TempAdmins
	if records, ok := cfg.namespaceStore.(principal.TempAdmins); ok {
		temps = records
	}

	svc, err := principal.NewService(principal.Config{
		TempAdmins: temps,
		Store:      store, Guard: guard, GroupReach: reach, Namespaces: cfg.namespaceStore,
		Tokens: tokens, Now: nil, NewID: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("principal service: %w", err)
	}

	if grants != nil {
		svc = svc.WithInstallationReach(grants.Authorizer())
	} else if installationReach, ok := cfg.authorizer.(principal.InstallationReach); ok {
		svc = svc.WithInstallationReach(installationReach)
	} else {
		svc = svc.WithInstallationReach(noInstallationReach{})
	}

	// Without grants there is no reach to compare, so the service has no trust
	// port and refuses each trust change.
	if grants != nil {
		fresh, err := tokenFreshGuardOf(cfg)
		if err != nil {
			return nil, fmt.Errorf("group trust freshness: %w", err)
		}

		svc = svc.WithGroupTrust(grants, fresh)
	}

	if settingsSvc := newSettingService(cfg, cfg.namespaceStore); settingsSvc != nil {
		svc = svc.WithBreakGlassTestPeriod(breakGlassTestPeriodOf(settingsSvc))
	}

	return svc, nil
}

// noInstallationReach is the reach port of a principal service that has no
// access service and no authorizer that reads the reach. It cannot read the
// setting, so each namespace check fails and denies.
type noInstallationReach struct{}

// GrantsReachNamespaces always returns an error, so the service denies.
func (noInstallationReach) GrantsReachNamespaces(context.Context) (bool, error) {
	return false, fmt.Errorf("installation reach: %w", principal.ErrMissingDependency)
}

// withRequestCache gives each request its own access cache, so the
// decisions of one request read the subjects of the caller and the custom
// roles once (access.WithRequestCache). The cache ends with the request. It
// wraps the request log, which reads the route pattern from the request
// that the mux serves, so it must see that same request.
func withRequestCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(access.WithRequestCache(r.Context())))
	})
}

// withMisuseReporter puts the reporter of the server on the context of each
// request. A handler that reads a name that the API description does not hold
// logs the error through it, so the error goes to the logger of this server,
// also when one process runs more than one server.
func withMisuseReporter(rep *apidesc.Reporter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(apidesc.WithReporter(r.Context(), rep)))
	})
}

// accessStores is a namespace store that also keeps roles, grants and
// principals. Both SQL adapters are one.
type accessStores interface {
	access.Store
	access.Callers
	access.Units
	principal.Store
}

// setDefaultAuthorizer sets the default authorizer of the store when no
// option sets one.
func setDefaultAuthorizer(cfg *settings) error {
	if cfg.authorizer != nil {
		return nil
	}

	authz, err := defaultAuthorizer(cfg)
	if err != nil {
		return err
	}

	cfg.authorizer = authz

	return nil
}

// defaultAuthorizer returns an access.Authorizer over the store when it
// keeps roles, grants and principals, else identity.AdminOnly. The
// bootstrap admin tokens are administrators, so they hold every action
// under both.
//
//nolint:ireturn // Two policies with no shared concrete type: the caller keeps the port.
func defaultAuthorizer(cfg *settings) (identity.Authorizer, error) {
	stores, ok := cfg.namespaceStore.(accessStores)
	if !ok {
		return identity.AdminOnly{}, nil
	}

	collections, err := unitCollections(cfg)
	if err != nil {
		return nil, err
	}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: stores, Callers: stores, Collections: collections, Units: stores, Principals: stores,
	})
	if err != nil {
		return nil, fmt.Errorf("authorizer: %w", err)
	}

	return withSettingsPort(authorizerWithProfiles(authz, cfg), cfg), nil
}

// withSettingsPort gives authz the settings service when the server keeps
// settings. The service is passed only when it is not nil, so that a nil
// service does not become a non-nil port. Without a service, authz keeps the
// default of the setting.
func withSettingsPort(authz *access.Authorizer, cfg *settings) *access.Authorizer {
	svc := newSettingService(cfg, cfg.namespaceStore)
	if svc == nil {
		return authz
	}

	return authz.WithSettingsPort(svc)
}

// newCollectionService builds the collection service on the namespace store
// when that store also holds collections (ADR 51). A custom store without
// collections gets no collection service, so its collection routes are not
// served and the rest of the API works as before.
func newCollectionService(cfg *settings) (*collection.Service, error) {
	store, ok := cfg.namespaceStore.(collection.Store)
	if !ok {
		return nil, nil //nolint:nilnil // No collection service: the store holds no collections.
	}

	svc, err := collection.NewService(collection.Config{
		Store:      store,
		Namespaces: cfg.namespaceStore,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("collection service: %w", err)
	}

	return svc, nil
}

// addCollectionServices sets the collection service, the gate service and the
// placement rule service. A custom store without placement rules gets no
// placement service, so its placement routes are not served and the rest of the
// API works as before.
func (s *services) addCollectionServices(cfg *settings, gates stateWriteGates) error {
	var err error

	s.collections, err = newCollectionService(cfg)
	if err != nil {
		return err
	}

	s.stateWrite = gates

	s.gates = s.stateWrite.svc

	if store, ok := cfg.namespaceStore.(collection.PlacementStore); ok {
		s.placements, err = newPlacementService(cfg, store)
	}

	return err
}

// newPlacementService builds the placement rule service on the namespace store
// and its placement port.
func newPlacementService(cfg *settings, store collection.PlacementStore) (*collection.PlacementService, error) {
	svc, err := collection.NewPlacementService(collection.PlacementConfig{
		Store:      store,
		Namespaces: cfg.namespaceStore,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("placement service: %w", err)
	}

	return svc, nil
}

// unitCollections returns the collection port of the authorizer: the
// collection service when the store holds collections, else nil. The
// service is returned as an interface only when it is not nil, so that a
// nil service does not become a non-nil port.
//
//nolint:ireturn // The port of the authorizer: the caller keeps it as the interface.
func unitCollections(cfg *settings) (access.UnitCollections, error) {
	svc, err := newCollectionService(cfg)
	if err != nil {
		return nil, err
	}

	if svc == nil {
		return nil, nil //nolint:nilnil // No collections: a grant on a collection is refused as not found.
	}

	return svc, nil
}

// newAccessService builds the role and grant service (ADR 52) from the
// namespace store, or returns nil when the store keeps no roles and grants.
// The service checks escalation with the grant model, so it uses the
// configured authorizer when that is an access.Authorizer, and its own one
// otherwise. It reads the cap of the export of a collection from the settings
// service when the server keeps one.
func newAccessService(cfg *settings) (*access.Service, error) {
	stores, ok := cfg.namespaceStore.(accessStores)
	if !ok {
		return nil, nil //nolint:nilnil // No access store is a valid setup: the routes answer 501.
	}

	authz, isAccess := cfg.authorizer.(*access.Authorizer)
	if !isAccess {
		collections, collErr := unitCollections(cfg)
		if collErr != nil {
			return nil, collErr
		}

		var err error

		authz, err = access.NewAuthorizer(access.AuthorizerConfig{
			Now:   nil,
			Store: stores, Callers: stores, Collections: collections, Units: stores, Principals: stores,
		})
		if err != nil {
			return nil, fmt.Errorf("access authorizer: %w", err)
		}

		authz = withSettingsPort(authorizerWithProfiles(authz, cfg), cfg)
	}

	reach, reachErr := reachConfig(cfg)
	if reachErr != nil {
		return nil, fmt.Errorf("access service: %w", reachErr)
	}

	var limits access.LimitGroups

	if reader := accessLimitGroups(cfg, stores); reader != nil {
		limits = reader
	}

	svcCfg := access.ServiceConfig{
		Store: stores, Directory: stores, Namespaces: cfg.namespaceStore, Authorizer: authz,
		Reach: reach, Now: nil, NewID: nil,
		BootstrapAdmins: adminSubjectsOf(cfg.authenticator), Settings: nil, LimitGroups: limits,
	}

	settingSvc := newSettingService(cfg, cfg.namespaceStore)
	if settingSvc == nil {
		return nil, fmt.Errorf("access service: %w: settings", access.ErrMissingDependency)
	}

	svcCfg.Settings = settingSvc

	svc, err := access.NewService(svcCfg)
	if err != nil {
		return nil, fmt.Errorf("access service: %w", err)
	}

	// Nil for the service that newIdentityServices makes before the limits
	// exist: limitIdentityServices gives it the limits.
	if cfg.accessLimits.svc != nil {
		svc.SetAccessLimits(cfg.accessLimits.svc)
	}

	fresh, err := tokenFreshGuardOf(cfg)
	if err != nil {
		return nil, fmt.Errorf("access service freshness: %w", err)
	}

	return svc.WithTrustDecisions(fresh), nil
}

// newIdentityServices builds the role and grant service and the access
// token service. The token service takes the authorizer of the role and
// grant service for principal:manage-tokens. Either is nil when the store
// keeps none.
func newIdentityServices(cfg *settings) (*access.Service, *accesstoken.Service, error) {
	grants, err := newAccessService(cfg)
	if err != nil {
		return nil, nil, err
	}

	tokens, err := newTokenService(cfg, grants)
	if err != nil {
		return nil, nil, err
	}

	return grants, tokens, nil
}

// newTokenService builds the access token service (ADR 53) from the
// namespace store, or returns nil when the store keeps no access tokens or
// no principals. Every SQL adapter keeps both. The escalation check of a
// personal token for another person is the grants of grants, and the
// authorizer of grants decides principal:manage-tokens for a service
// token. With nil grants, a store that keeps none, only an administrator
// passes either. The reach config decides the reach rule of a token change:
// a store that keeps no grants refuses each such change of a caller that is
// not an administrator.
func newTokenService(cfg *settings, grants *access.Service) (*accesstoken.Service, error) {
	store, ok := cfg.namespaceStore.(accesstoken.Store)
	if !ok {
		return nil, nil //nolint:nilnil // No token store is a valid setup: the routes answer 501.
	}

	principals, ok := cfg.namespaceStore.(accesstoken.PrincipalReader)
	if !ok {
		return nil, nil //nolint:nilnil // Tokens need principals; without them the routes answer 501.
	}

	// A refused token change is recorded in the server scope, so a store
	// without that port cannot back the token service.
	serverAudit, ok := cfg.namespaceStore.(audit.ServerStore)
	if !ok {
		return nil, errTokenAuditStore
	}

	var (
		authz  identity.Authorizer
		makers accesstoken.MakerChecker
	)

	if grants != nil {
		authz = grants.Authorizer()
		makers = grants
	}

	reach, err := reachConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("access token reach: %w", err)
	}

	freshness, err := tokenFreshGuardOf(cfg)
	if err != nil {
		return nil, fmt.Errorf("access token freshness: %w", err)
	}

	svc, err := accesstoken.NewService(accesstoken.Config{
		Makers: makers,
		Store:  store, Principals: principals, Audit: serverAudit, Guard: freshness, Authorizer: authz, Reach: reach,
		Logger: cfg.logger, Now: cfg.now, NewID: nil, TempAdmins: tempReaderOf(cfg.namespaceStore),
	})
	if err != nil {
		return nil, fmt.Errorf("access token service: %w", err)
	}

	return svc, nil
}

// errTokenFreshStep is the refusal of the fresh step check of the access token
// service: the request has no console session with a sign-in inside the token
// freshness window.
var errTokenFreshStep = fmt.Errorf("%w: %s", identity.ErrDenied, sessionauth.FreshStepRequiredMessage)

// errTokenAuditStore is the refusal of a store that keeps no server audit
// entries: a refused token change has nowhere to be recorded.
var errTokenAuditStore = errors.New("access token audit: the store has no server audit entries")

// tokenFreshCheck returns the check of the fresh step guard of the access
// token service. It returns nil only when the context carries a console
// session whose sign-in is inside the token freshness window of the session
// policy. A request with no console session, for example one with an access
// token, a sign-in after now, and a window of 0 are refused. cookies gives the
// session check of the server, which holds the rule of built-in MFA, or nil for
// a server with no console sign-in.
//
// Defense in depth: the token handler runs its own check of the request
// session first. This check stays so that a new caller of the service cannot
// skip the step, and it does not rely on the handler.
func tokenFreshCheck(
	policies *session.Policies, cookies func() *sessionauth.Checker, now func() time.Time, logger *slog.Logger,
) func(ctx context.Context, subject string) error {
	if now == nil {
		now = time.Now
	}

	return func(ctx context.Context, _ string) error {
		in, ok := sessionauth.SignInFrom(ctx)
		if !ok || !sessionauth.FromSession(ctx) {
			return errTokenFreshStep
		}

		window := freshnessWindowOf(ctx, policies, logger)

		// While built-in MFA is on, its rule decides, and not the age of the
		// sign-in alone. An error of the rule refuses the step.
		if checker := cookies(); checker != nil {
			if err := checker.CheckSignIn(ctx, in, window); err != nil {
				return fmt.Errorf("%w: %w", errTokenFreshStep, err)
			}

			return nil
		}

		if !sessionauth.Fresh(now(), in.At, window) {
			return errTokenFreshStep
		}

		return nil
	}
}

// tempReaderOf returns the temporary administrator reader of the namespace
// store, or nil when the store keeps none. Both SQL adapters keep them.
//
//nolint:ireturn // The two SQL adapters share no concrete store type, so the caller keeps the port.
func tempReaderOf(store namespace.Store) tempadmin.Reader {
	records, ok := store.(tempadmin.Reader)
	if !ok {
		return nil
	}

	return records
}

// requestIDHeader carries the request ID in each response. The server mints
// a new ID for each request and ignores any ID the client sends.
const requestIDHeader = requestid.Header

// unmatchedRoute is the route label for a request that matches no pattern.
// It holds no path, so it cannot leak a capability token.
const unmatchedRoute = "unmatched"

// RequestID returns the request ID in ctx, or "" when ctx holds none. The
// middleware sets it for each request, so handlers and later issues can log
// it without reading headers.
func RequestID(ctx context.Context) string {
	return requestid.FromContext(ctx)
}

// newRequestID mints one request ID: 128 bits from crypto/rand as hex. It
// falls back to the time when the reader fails, so it never returns "".
func newRequestID() string {
	return requestid.New()
}

// statusWriter records the status and the body size of one response.
type statusWriter struct {
	http.ResponseWriter

	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)

	return n, err //nolint:wrapcheck // Transparent wrapper: callers must see the original error.
}

// debugRoute reports whether pattern logs at debug. Probes and the metrics
// route log at debug. Every other request logs at info.
func debugRoute(pattern string) bool {
	name := pattern
	if _, rest, ok := strings.Cut(pattern, " "); ok {
		name = rest
	}

	switch name {
	case liveProbePath, "/health/ready", "/health/ready/{component}", metricsPath:
		return true
	default:
		return false
	}
}

// warnTokenExpiry sets accesstoken.ExpiryHeader on the answer when the
// stored access token of caller expires within the warning period (ADR 53,
// decision 11). A bootstrap admin token has no expiry and gets no header.
func warnTokenExpiry(w http.ResponseWriter, caller identity.Principal, now time.Time) {
	if caller.TokenID == "" || accesstoken.WarningFor(caller.TokenExpiresAt, now) == accesstoken.WarningNone {
		return
	}

	w.Header().Set(accesstoken.ExpiryHeader, caller.TokenExpiresAt.UTC().Format(time.RFC3339))
}

// unknownGateSource names the shared budget of requests with no client
// address: the authentication gate counts their failures together.
const unknownGateSource = "unknown"

// gateSource returns the source text that the authentication gate counts
// the failures of addr for: the address in text, or unknownGateSource when
// the address is unknown. The gate maps an IPv6 address to its /64 itself.
func gateSource(addr netip.Addr) string {
	if !addr.IsValid() {
		return unknownGateSource
	}

	return addr.String()
}

// callerForRequest returns the signed-in principal, or an error when the
// request carries no valid access token. Lease and upload requests carry no
// access token, so they log with no subject.
func (c requestCaller) callerForRequest(ctx context.Context, r *http.Request) (identity.Principal, error) {
	var none identity.Principal

	header := r.Header.Get("Authorization")

	var raw string

	switch {
	case strings.HasPrefix(header, "token "):
		raw = strings.TrimPrefix(header, "token ")
	case strings.HasPrefix(header, "Bearer "):
		raw = strings.TrimPrefix(header, "Bearer ")
	case header != "" && c.acceptsBasic != nil && c.acceptsBasic(r):
		_, raw, _ = r.BasicAuth()
	default:
		return none, identity.ErrUnauthenticated
	}
	if raw == "" {
		return none, identity.ErrUnauthenticated
	}

	caller, err := c.authn.AuthenticateToken(ctx, raw)
	if err != nil || caller.Subject == "" {
		return none, err
	}

	// The gate answers the adapter from memory, so this is the one lookup of the
	// token. The second lookup goes around that memory.
	recheck.Add(ctx, recheck.Check{
		Repeat: func() error { return c.sameCaller(ctx, raw, caller) },
		Denied: nil,
		Caller: caller,
		Action: accesstoken.ActionAuthenticate,
		Object: audit.ServerScope.String(),
		Reason: "",
	})

	return caller, nil
}

// sameCaller looks the token raw up again and refuses it when it is not valid any
// more, or when it does not give the same rights as first. The authorizations of
// the request use first, so an administrator who lost that right must sign in
// again.
func (c requestCaller) sameCaller(ctx context.Context, raw string, first identity.Principal) error {
	now, err := c.authn.AuthenticateToken(withoutRefusalEntry(authgate.WithoutRequest(ctx)), raw)
	if err != nil {
		// A nil checker decides and writes no entry.
		var none *allowChecker
		if none.tokenDenial(ctx, netip.Addr{}, err).Denied {
			return fmt.Errorf("look up the token again: %w: %w", errAddressRefused, err)
		}

		return fmt.Errorf("look up the token again: %w", err)
	}

	if !sameRights(first, now) {
		return errRightsChanged
	}

	return nil
}

// withRequestLog resolves the client address, mints a request ID, stores
// both in the context, records the request in the metrics registry, and
// writes one log line for each request. The line holds the method, the
// route, the status, the duration, the size, the ID, the adapter, the client
// address when known and, for a signed-in request, the subject. It holds
// nothing else, in particular no header value.
//
// Go's ServeMux stores the matched pattern in Request.Pattern. The root mux
// matches a prefix such as /api/ and forwards the request to an adapter
// mux. The adapter mux overwrites Pattern with its own method and path
// pattern. The middleware reads Pattern after the next handler returns, so
// it sees the inner pattern. When nothing matches, Pattern stays empty and
// the line uses unmatched. The line names the pattern only, never the path,
// so a capability token in the path cannot leak into the log. The metrics
// use the same pattern and adapter, so no label holds a path value.
// requestAddr resolves the client address of each request and rate-limits
// the missing-header warning.
type requestAddr struct {
	resolver *clientip.Resolver
	warns    *warnLimiter
	// untrusted keeps the last request with a forwarding header from a peer
	// that is not a trusted proxy. Nil keeps none.
	untrusted *clientip.ForwardWatch
}

// warn reports a request whose forwarding header does not fit the trusted
// proxies: a trusted proxy that sent none, or another peer that sent one.
func (a requestAddr) warn(ctx context.Context, r *http.Request, resolved netip.Addr, logger *slog.Logger) {
	if a.warns != nil {
		a.warns.warnMissingHeader(ctx, r, resolved, a.resolver, logger)
	}

	a.noteUntrustedForwarder(ctx, r, logger)
}

func adapterLabelForPattern(labels map[string]string, pattern string) string {
	if label, ok := labels[pattern]; ok {
		return label
	}

	return metrics.AdapterServer
}

// requestMetrics holds what the request middleware needs to record metrics:
// the recorder, which may be nil, the root mux and the adapter label of each
// registered pattern.
type requestMetrics struct {
	observed *metrics.ServerMetrics
	root     *rootMux
	labels   map[string]string
}

// startAdapter answers the adapter label of the route that the root mux
// matches for r, before any handler runs.
func (m requestMetrics) startAdapter(r *http.Request) string {
	_, pattern := m.root.mux.Handler(r)

	return adapterLabelForPattern(m.labels, pattern)
}

func withRequestLog(
	next http.Handler,
	addr requestAddr,
	logger *slog.Logger,
	callers requestCaller,
	metered requestMetrics,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		// A direct assignment keeps the header name of ADR 32. The key is already
		// in canonical form, so http.Header reads it with Get.
		w.Header()[requestIDHeader] = []string{id}

		ctx := requestid.WithContext(r.Context(), id)
		// Each step below can panic, for example the authenticator.
		defer func() { stopPanic(ctx, logger, recover()) }()

		resolved := addr.resolver.Resolve(r)
		ctx = clientip.WithAddr(ctx, resolved)

		addr.warn(ctx, r, resolved, logger)

		ctx = withSignInState(ctx, resolved)
		r, watch := callers.watchBody(r.WithContext(ctx), logger)

		wrapped := &statusWriter{ResponseWriter: w, status: http.StatusOK, bytes: 0}
		admitted := callers.admit(wrapped, r, resolved, logger)
		// The IP allowlist gate of the object checks of this request uses the
		// switch value that admit read.
		r = admitted.withSwitch(r)

		// The root mux pattern is known before the handler runs. The label is
		// taken once here and used for the gauge, the counter and the log, so
		// one request has one label, also when the adapter finds no route.
		adapter := metered.startAdapter(r)
		r = callers.jobRoutes.marked.mark(r)
		if metered.observed != nil {
			metered.observed.IncInFlight(adapter)
			defer metered.observed.DecInFlight(adapter)
		}

		start := time.Now()

		if !admitted.refused && !callers.jobRoutes.refuses(wrapped, r, admitted.caller) {
			watch.Serve(wrapped, r, next)
		}

		elapsed := time.Since(start)
		route := logRoute(r)

		if metered.observed != nil {
			metered.observed.ObserveRequest(adapter, route, r.Method, wrapped.status, elapsed)
		}

		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("route", route),
			slog.Int64("status", int64(wrapped.status)),
			slog.Int64("duration_ms", elapsed.Milliseconds()),
			slog.Int64("bytes", wrapped.bytes),
			slog.String("request_id", id),
			slog.String("adapter", adapter),
		}

		attrs = appendClientIP(attrs, resolved)
		attrs = admitted.appendSubject(attrs)

		level := slog.LevelInfo
		if debugRoute(r.Pattern) {
			level = slog.LevelDebug
		}

		logger.LogAttrs(ctx, level, "request", attrs...)
	})
}

// withSignInState returns ctx with the state that the authentications of one request
// from addr share.
func withSignInState(ctx context.Context, addr netip.Addr) context.Context {
	ctx = authgate.WithRequest(ctx, gateSource(addr))
	// The gate answers the adapter from memory, so the check of the durable
	// claim must have its place before the first authentication.
	ctx = jobattempt.WithRequest(jobclaim.WithRequest(ctx))

	// The request log and the adapter resolve the token separately. The scope
	// keeps one sign-in entry of a temporary administrator for the request.
	return tempadmin.WithSignInScope(ctx)
}

// stopPanic logs v, the recovered value of a panic of the request of ctx, with the
// stack and the type of the value: the log of net/http shows no text, and the value
// can hold a part of the request. Then it stops the request as net/http does after a
// panic. It does nothing for nil. As in net/http, only http.ErrAbortHandler itself
// has no record: an error that wraps it has one.
func stopPanic(ctx context.Context, logger *slog.Logger, v any) {
	if v == nil {
		return
	}

	if v != any(http.ErrAbortHandler) {
		logger.ErrorContext(ctx, "a request handler panicked",
			slog.String("request_id", requestid.FromContext(ctx)),
			slog.String("type", fmt.Sprintf("%T", v)), slog.String("stack", string(debug.Stack())))
	}

	panic(http.ErrAbortHandler)
}

// logRoute answers the route label of the request log line: the matched
// pattern, or unmatched when nothing matched or the adapter found no route.
// A root prefix without a method means the adapter found no route, so it
// logs as unmatched and the line never names a bare prefix.
func logRoute(r *http.Request) string {
	route := r.Pattern
	if route == "" || !strings.Contains(route, " ") {
		return unmatchedRoute
	}

	return route
}

// appendClientIP adds the client address to attrs when it is known. It adds
// the resolved address only, never a header value.
func appendClientIP(attrs []slog.Attr, addr netip.Addr) []slog.Attr {
	if !addr.IsValid() {
		return attrs
	}

	return append(attrs, slog.String("client_ip", addr.String()))
}

// v1Prefix is the prefix of the tool-neutral REST API.
const v1Prefix = "/api/dustpan/v1/"

// patternLister is a handler that lists the ServeMux patterns it serves.
type patternLister interface {
	RegisteredPatterns() []string
}

// rootMux is the root http.ServeMux. It records every pattern that is
// registered on it, so that a test can classify each route the root mux
// serves, not only the routes of the adapters. Register every route through
// Handle, HandleFunc or handleMounted: the mux field is private to this type.
type rootMux struct {
	mux *http.ServeMux
	// patterns holds the patterns that code registered directly.
	patterns []string
	// mounted holds the paths that mountV1 registered from the patterns of an
	// adapter. The adapter patterns already cover them.
	mounted []string
	// labels holds the adapter label of each pattern that code registered
	// directly. The label is the adapter that serves the pattern.
	labels labelSet
}

// newRootMux returns a rootMux ready to register routes.
func newRootMux() *rootMux {
	return &rootMux{
		mux: http.NewServeMux(), patterns: nil, mounted: nil,
		labels: labelSet{label: map[string]string{}, owner: map[string]string{}, err: nil},
	}
}

// Handle registers handler for pattern with the adapter label of the
// handler, and records the pattern and its label.
func (m *rootMux) Handle(pattern, label string, handler http.Handler) {
	m.record(pattern, label)
	m.mux.Handle(pattern, handler)
}

// HandleFunc registers handler for pattern with an adapter label, and
// records the pattern and its label.
func (m *rootMux) HandleFunc(pattern, label string, handler func(http.ResponseWriter, *http.Request)) {
	m.record(pattern, label)
	m.mux.HandleFunc(pattern, handler)
}

// ServeHTTP implements http.Handler.
func (m *rootMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mux.ServeHTTP(w, r)
}

// handleMounted registers handler for the path of a route that an adapter
// lists, and records the path apart from the direct patterns.
func (m *rootMux) handleMounted(path string, handler http.Handler) {
	m.mounted = append(m.mounted, path)
	m.mux.Handle(path, handler)
}

// record keeps pattern and its label. A pattern with two labels leaves the
// first error in labels.err, which buildMux returns.
func (m *rootMux) record(pattern, label string) {
	m.patterns = append(m.patterns, pattern)

	if err := m.labels.add(pattern, label, "root mux"); err != nil && m.labels.err == nil {
		m.labels.err = err
	}
}

// v1NotFound answers 404 for a path under v1Prefix that no handler serves, in
// the error shape of the tool-neutral API.
func v1NotFound(w http.ResponseWriter, _ *http.Request) {
	writeRouteError(
		w, http.StatusNotFound, "not found: no route at this path", routeAnswer(errcode.ServerRouteNotFound),
	)
}

// mountV1 registers each path of h under v1Prefix on mux, with wrap around
// h. A path serves every method that h registers for it, and h answers the
// methods it does not serve, with the 405 of the tool-neutral API. A nil h or
// a handler that lists no patterns registers nothing.
//
// The pattern check sees only the patterns that the handlers list and the
// patterns of the root mux. A route that a wrapper (the wrap argument or a
// middleware before the mux) answers by itself is outside what the check sees.
func mountV1(mux *rootMux, h http.Handler, wrap func(http.Handler) http.Handler) {
	lister, ok := h.(patternLister)
	if !ok {
		return
	}

	wrapped := wrap(withJSONMethodNotAllowed(h))
	seen := map[string]struct{}{}

	for _, pattern := range lister.RegisteredPatterns() {
		_, path, found := strings.Cut(pattern, " ")
		if !found || !strings.HasPrefix(path, v1Prefix) {
			continue
		}

		if _, dup := seen[path]; dup {
			continue
		}

		seen[path] = struct{}{}

		mux.handleMounted(path, wrapped)
	}
}

const backendMount = "/tofu/state/"

// Match both routers. The root may omit the API component. The backend
// knows which methods and escaped paths reach its authentication check.
func backendBasicAuth(root *rootMux, backend http.Handler) func(*http.Request) bool {
	h, ok := backend.(*tofuhttp.Handler)
	if !ok {
		return nil
	}
	return func(r *http.Request) bool {
		_, pattern := root.mux.Handler(r)
		return pattern == backendMount && h.AcceptsBasic(r)
	}
}

// mountOpenTofuAPI mounts the TFE-compatible API and the OpenTofu http
// backend. Both are refused in maintenance mode like the other tool adapters.
func mountOpenTofuAPI(mux *rootMux, a *adapters, cfg *settings) {
	mux.Handle(
		"/api/v2/", metrics.AdapterOpenTofu,
		withCORS(withMaintenance(a.tfe, a.maintenance, shapeTFE, cfg.logger), cfg.allowedOrigins),
	)
	// The OpenTofu http backend answers tool calls under its own
	// prefix.
	mux.Handle(
		backendMount, metrics.AdapterOpenTofu,
		withMaintenance(a.tofuHTTP, a.maintenance, shapeHTTPBackend, cfg.logger),
	)
}

// mountAPI mounts the handlers of the api component on mux: the tool APIs,
// the installation API, the runner protocol, service discovery and the
// console files.
func mountAPI(mux *rootMux, a *adapters, cfg *settings) error {
	// /api/inventory/, /api/v2/ and /api/server/ are more specific than
	// /api/, so the inventory restore, purge and move routes, the OpenTofu
	// routes and the installation routes reach their own adapters while every
	// other /api/ route reaches Pulumi. In maintenance mode the tool adapters answer 503
	// with Retry-After; the installation API stays available, so the
	// maintenance routes that end the restore keep serving.
	mux.Handle(
		"/api/inventory/", metrics.AdapterInventory,
		withCORS(
			withMaintenance(withJSONMethodNotAllowed(a.inventory), a.maintenance, shapeInventory, cfg.logger),
			cfg.allowedOrigins,
		),
	)
	// The audit API is read-only, so it stays available in maintenance mode
	// like the installation API: an operator reads the log while the
	// installation is down for a restore.
	mux.Handle("/api/audit/", metrics.AdapterServer, withCORS(withJSONMethodNotAllowed(a.audit), cfg.allowedOrigins))
	// The runner protocol is outside /api/. A runner sends no cookie and no
	// Origin header, so it passes no CORS gate. The management API of the
	// runners is more specific than /api/, so it reaches its own adapter.
	if a.runners != nil {
		mux.Handle(
			"/runner/v1/", metrics.AdapterServer,
			withMaintenance(a.runners, a.maintenance, shapeRunner, cfg.logger),
		)
		// The management routes are under v1Prefix. Only the reducing routes
		// and the lists of pools, runners and join tokens pass in maintenance
		// mode.
		mountV1(mux, a.runnerPools, func(h http.Handler) http.Handler {
			return withCORS(withRunnerMaintenance(h, a.maintenance, shapeInventory, cfg.logger), cfg.allowedOrigins)
		})
	}
	// The adapters below answer in the shape of the inventory API, with CORS
	// and the maintenance gate.
	wrapV1 := func(h http.Handler) http.Handler {
		return withCORS(withMaintenance(h, a.maintenance, shapeInventory, cfg.logger), cfg.allowedOrigins)
	}
	// The paths of the inventory and the context API under /api/dustpan/v1/
	// reach their own handlers by exact path, so another area can take the
	// rest of the prefix. The tool adapters are refused in maintenance mode.
	for _, h := range []http.Handler{
		a.inventory, a.context, a.decisionRecords, a.profiles, a.issuer, a.sinks, a.registry, a.jobs, a.triggers,
		a.unitSettings, a.drift, a.changeOrders, a.sourceFilter, a.trustRules, a.selfService, a.state,
	} {
		mountV1(mux, h, wrapV1)
	}
	// The capabilities document and the dev sign-in belong to the
	// installation API, so they stay available in maintenance mode like the
	// rest of it.
	mountV1(mux, a.server, func(h http.Handler) http.Handler {
		return withCORS(h, cfg.allowedOrigins)
	})
	// A path under the prefix that no handler serves answers 404 in the shape
	// of the tool-neutral API. Without this row, the console files or the
	// Pulumi adapter would answer for it.
	mux.Handle(v1Prefix, metrics.AdapterServer, withCORS(http.HandlerFunc(v1NotFound), cfg.allowedOrigins))
	mountOpenTofuAPI(mux, a, cfg)
	mux.Handle("/api/server/", metrics.AdapterServer, withCORS(withJSONMethodNotAllowed(a.server), cfg.allowedOrigins))
	mountAgentAPI(mux, a, cfg)
	mux.Handle(
		"/api/", metrics.AdapterPulumi,
		withCORS(withMaintenance(a.pulumi, a.maintenance, shapePulumi, cfg.logger), cfg.allowedOrigins),
	)
	// Service discovery lives outside /api/v2/, so the root mux serves it
	// through the TFE adapter. It stays available in maintenance mode: the
	// CLI reads only the service addresses from it, and OpenTofu shows only
	// the discovery status, never the refusal body. The lock, state and
	// version endpoints under /api/v2/ pass the maintenance gate, so the
	// CLI still meets the 503 refusal that names maintenance.
	mux.Handle("GET /.well-known/terraform.json", metrics.AdapterOpenTofu, a.tfe)
	// The protocol routes of the OIDC issuers live outside the versioned API:
	// their path is part of the issuer URL that clouds hold. They answer public
	// data only, and they stay available in maintenance mode like the
	// discovery document of the TFE adapter.
	if a.issuer != nil {
		mux.Handle("/oidc/", metrics.AdapterServer, withJSONMethodNotAllowed(a.issuer))
	}
	// The deliveries of the webhook of a Git host live outside the versioned
	// API: the operator writes the path in the settings of the GitHub App. The
	// route needs no sign-in, because the signature is its credential. Unlike
	// the issuer routes, it writes (the receipt and the audit entries), so it
	// is refused in maintenance mode like the tool adapters. A refused delivery
	// answers 503, and the sender can deliver it again later. Any other method
	// and any other path under the prefix answer the same for every hook ID.
	if a.gitHostWebhook != nil {
		mux.Handle(
			githubwebhook.Prefix, metrics.AdapterServer,
			withMaintenance(withJSONMethodNotAllowed(a.gitHostWebhook), a.maintenance, shapeWebhook, cfg.logger),
		)
	}
	mountTofuRegistry(mux, a, cfg)

	if cfg.consoleDir != "" {
		headers := cfg.consoleHeaders.resolve(cfg.allowedOrigins)
		if cfg.tlsCertFile != "" {
			headers = append(headers, cfg.consoleHeaders.hsts()...)
		}

		console, err := consoleHandler(cfg.consoleDir, headers)
		if err != nil {
			return err
		}

		mux.Handle("/", metrics.AdapterServer, console)
	}

	return nil
}

// mountAgentAPI mounts the routes of the model connection. They live on the
// installation API, under their own prefix next to /api/server/, and they
// stay available in maintenance mode like the rest of it.
func mountAgentAPI(mux *rootMux, a *adapters, cfg *settings) {
	mux.Handle("/api/agent/", metrics.AdapterServer, withCORS(withJSONMethodNotAllowed(a.server), cfg.allowedOrigins))
}

// mountTofuRegistry mounts the OpenTofu registry protocol routes on mux.
func mountTofuRegistry(mux *rootMux, a *adapters, cfg *settings) {
	// The provider registry protocol of OpenTofu lives outside /api/, at the
	// path that service discovery names. The handler answers 404 for every path
	// of it when no registry is set. It is refused in maintenance mode like the
	// other tool routes.
	mux.Handle(
		"/v1/providers/", metrics.AdapterOpenTofu,
		withMaintenance(a.tfe, a.maintenance, shapeTFE, cfg.logger),
	)
	// The module registry protocol lives at the path that service discovery
	// names as modules.v1, and follows the same rules.
	mux.Handle(
		"/v1/modules/", metrics.AdapterOpenTofu,
		withMaintenance(a.tfe, a.maintenance, shapeTFE, cfg.logger),
	)
	// The provider network mirror of OpenTofu lives outside /api/, under its
	// own prefix. A person writes it in the network_mirror block of the CLI
	// configuration. It follows the same rules.
	mux.Handle(
		"/v1/mirror/", metrics.AdapterOpenTofu,
		withMaintenance(a.tfe, a.maintenance, shapeTFE, cfg.logger),
	)
}

// buildMux builds the root mux: the handlers of the api component, when the
// process runs it, and the probes and the metrics route.
func buildMux(a *adapters, cfg *settings) (*rootMux, error) {
	mux := newRootMux()
	// Defense in depth: gateComponents answers 404 for a process without the
	// api component, and this mount is a second layer that does not rely on
	// it. A process without the api component mounts no API handler, so the
	// mux holds only the probes and the metrics route, and a request that gets
	// past the gate, or a gate that a later change removes, still reaches
	// nothing.
	if cfg.components.Has(ComponentAPI) {
		if err := mountAPI(mux, a, cfg); err != nil {
			return nil, err
		}
	} else {
		mux.Handle("GET "+metricsPath, metrics.AdapterServer, withCORS(a.server, cfg.allowedOrigins))
	}

	// The probes have their own prefix, so that ingress controllers that serve
	// /healthz themselves cannot answer for this server (ADR 34). Liveness
	// checks nothing; readiness pings the store and the blob store. Both stay
	// public.
	mux.HandleFunc("GET /health/live", metrics.AdapterServer, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /health/ready", metrics.AdapterServer, a.ready)
	mux.HandleFunc("GET /health/ready/{component}", metrics.AdapterServer, a.ready.ServeOne)

	return mux, nil
}

// routeHandlers holds the handler that the server serves, and the same handler
// before the component gate. The tests send hostile requests to the second, to
// show that the mux of a process without the api component holds no API route
// whatever the gate does.
type routeHandlers struct {
	served  http.Handler
	ungated http.Handler
	// root is the root mux, which records its patterns.
	root *rootMux
}

// routes builds the handlers of the server.
func routes(a *adapters, cfg *settings, observed *metrics.ServerMetrics) (routeHandlers, error) {
	mux, err := buildMux(a, cfg)
	if err != nil {
		return routeHandlers{}, err
	}

	resolver, err := newClientIPResolver(cfg.proxies)
	if err != nil {
		return routeHandlers{}, err
	}

	addr := requestAddr{resolver: resolver, warns: newWarnLimiter(cfg.now), untrusted: cfg.proxies.untrusted}

	allow, err := newAllowlistRequestGate(cfg)
	if err != nil {
		return routeHandlers{}, err
	}

	// The removal of the forged trusted headers is in front of each route and of
	// the check of the query, so nothing after it reads one.
	gated := a.removeForged(withReadableQuery(withAuditChainGate(mux, a.chain, cfg.logger)))
	labels, err := a.adapterLabels(mux.labels)
	if err != nil {
		return routeHandlers{}, err
	}

	return routeHandlers{
		served: withMisuseReporter(apidesc.NewReporter(cfg.logger), withRequestCache(withRequestLog(
			gateComponents(gated, cfg.components), addr, cfg.logger,
			requestCaller{
				authn: cfg.authenticator, allow: allow, acceptsBasic: backendBasicAuth(mux, a.tofuHTTP),
				jobRoutes: a.jobRoutes,
				late:      newLateRefusalAudit(cfg),
			},
			requestMetrics{observed: observed, root: mux, labels: labels},
		))),
		ungated: gated,
		root:    mux,
	}, nil
}
