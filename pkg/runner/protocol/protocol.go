// Package protocol holds the messages of the runner protocol: the paths
// under /runner/v1, the headers, the JSON bodies and the error codes. The
// HTTP adapter of the server, the runner and the launcher share these
// types, so the three agree on one shape.
//
// The protocol is HTTP and JSON over HTTPS. The runner and the launcher
// open every connection. The server never connects to them. A runner
// long-polls for work. Inside one path version, a new release adds fields
// and never removes or renames one. A reader ignores fields that it does
// not know.
package protocol

import (
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// Prefix is the path of every request of the runner protocol.
const Prefix = "/runner/v1"

// Paths of the runner: requests with the proof of the runner key.
const (
	// PathJoin registers a runner key with a join token (JoinRequest,
	// JoinResponse). It is the one request with no proof of an existing
	// key: the join token and the signature of the new key authenticate
	// it.
	PathJoin = Prefix + "/join"
	// PathRotate replaces the key of the runner (RotateRequest).
	PathRotate = Prefix + "/rotate"
	// PathHeartbeat records that the runner lives and gets the cancels of
	// its claims (Heartbeat, HeartbeatResponse).
	PathHeartbeat = Prefix + "/heartbeat"
	// PathPoll long-polls for one phase or sweep of the pool of the runner
	// (PollRequest, Work). The answer is 200 with work, or 204 after
	// PollRequest.Wait with none.
	PathPoll = Prefix + "/poll"
	// PathClaimHandoff asks for the handoff token of a claim of the runner
	// (HandoffResponse). Path parameter: {operation}.
	PathClaimHandoff = Prefix + "/claims/{operation}/handoff"
	// PathClaimRenew renews a claim that has no job session yet
	// (RenewResponse), through runner.SessionStore.RunnerRenew: the answer
	// has SessionOpen once a session exists, and the code ErrorClaimLost
	// after runner.MaxSessionWait with no session.
	PathClaimRenew = Prefix + "/claims/{operation}/renew"
	// PathClaimRelease gives back a claim whose launcher never opened a
	// session, for example after an image pull error (ReleaseRequest).
	PathClaimRelease = Prefix + "/claims/{operation}/release"
	// PathClaimProxyHandoff asks for the handoff token of the proxy session
	// of a claim of the runner (HandoffResponse). Path parameter:
	// {operation}. The token opens only a proxy session.
	PathClaimProxyHandoff = Prefix + "/claims/{operation}/proxy-handoff"
)

// Paths of the job proxy: requests with the proof of the proxy session key.
// A launcher session never passes them, and a proxy session never passes a
// path of the launcher.
const (
	// PathProxySession exchanges a proxy handoff token for a proxy session
	// (SessionRequest, ProxySessionResponse). The handoff token and the
	// signature of the new key authenticate it, as for PathSession.
	PathProxySession = Prefix + "/proxy/session"
	// PathProxyUpstreamCredential gets the credential of the upstream proxy
	// of the pool (UpstreamCredentialResponse). It has no body. Each call is
	// one reveal in the audit log.
	PathProxyUpstreamCredential = Prefix + "/proxy/session/upstream-credential"
	// PathProxyRecords stores one batch of the records of the job proxy
	// (ProxyRecordsRequest), at most MaxProxyRecordsBody bytes. Path parameter:
	// {seq}, the number of the batch from 0. A retry with the same number and
	// the same records changes nothing.
	PathProxyRecords = Prefix + "/proxy/session/records/{seq}"
)

// Paths of the launcher: requests with the proof of the session key.
const (
	// PathSession exchanges a handoff token for a job session
	// (SessionRequest, SessionResponse). The handoff token and the
	// signature of the new key authenticate it. Its proof is signed by the
	// new key, with the hex SHA-256 of the handoff token as the subject, so
	// the server can keep its nonce (NoncePaths).
	PathSession = Prefix + "/session"
	// PathSessionRenew renews the claim of the session and gets a cancel
	// (RenewResponse).
	PathSessionRenew = Prefix + "/session/renew"
	// PathSessionSource streams the source snapshot of the job: the raw
	// git pack, with the headers HeaderCommit and HeaderPackSHA256. The
	// answer is 409 with ErrorSourceNotReady and a Retry-After while the
	// server still gets the pack from the forge, and 409 with
	// ErrorSourceFailed when the pack never comes.
	PathSessionSource = Prefix + "/session/source"
	// PathSessionSourceObject streams one large file object of the
	// snapshot (Git LFS). Path parameter: {oid}.
	PathSessionSourceObject = Prefix + "/session/source/objects/{oid}"
	// PathSessionFilesManifest streams the plain manifest of the file set of
	// the job. The request names no file set and no job: the server reads both
	// from the claim. This is so for the next two paths too.
	PathSessionFilesManifest = Prefix + "/session/files/manifest"
	// PathSessionFilesTar streams the plain tar file of the file set.
	PathSessionFilesTar = Prefix + "/session/files/tar"
	// PathSessionVariables gets the run variables of the job (RunVariables).
	PathSessionVariables = Prefix + "/session/variables"
	// PathSessionPlanPart streams the part plan-apply of the plan that an
	// apply phase applies. Path parameter: {part}.
	PathSessionPlanPart = Prefix + "/session/plan/parts/{part}"
	// PathSessionCredentials gets the credentials of one step of the role
	// tool, or of a sweep (CredentialsRequest, CredentialsResponse).
	PathSessionCredentials = Prefix + "/session/credentials"
	// PathSessionStepBegin records the begin of a step. Path parameter:
	// {step}. For a step that changes resources, the launcher waits for
	// its answer before it starts the process.
	PathSessionStepBegin = Prefix + "/session/steps/{step}/begin"
	// PathSessionStepEnd records the end of a step (StepEnd).
	PathSessionStepEnd = Prefix + "/session/steps/{step}/end"
	// PathSessionLog stores one chunk of the log of a step, at most
	// MaxSessionLogChunk bytes, with the header HeaderContentSHA256. Path
	// parameters: {step} and {seq}. A retry with the same seq and hash
	// changes nothing.
	PathSessionLog = Prefix + "/session/steps/{step}/logs/{seq}"
	// PathSessionPlanUpload stages one part of the plan of a plan phase.
	// Path parameter: {part}. The server writes it to a blob of the
	// session, and the commit stores the plan.
	PathSessionPlanUpload = Prefix + "/session/plan/uploads/{part}"
	// PathSessionPlanCommit stores the staged parts as the plan of the
	// phase, in one call (PlanCommit).
	PathSessionPlanCommit = Prefix + "/session/plan/commit"
	// PathSessionSweepReport streams the report of a sweep, as JSON Lines,
	// under the claim, with the header HeaderContentSHA256. The upload ends
	// the claim (runner.SweepClaimer.Report). Only the session key of the
	// claim can upload it.
	PathSessionSweepReport = Prefix + "/session/sweep-report"
	// PathSessionUnstoredState uploads the recovery file of a changing step.
	PathSessionUnstoredState = Prefix + "/session/unstored-state/{step}"
	// PathSessionFinish ends the phase with its outcome (Finish).
	PathSessionFinish = Prefix + "/session/finish"
)

// Headers of the protocol.
const (
	// HeaderRelease carries the release of the sender on every request and
	// of the server on every answer, as major.minor.patch.
	HeaderRelease = "Dustpan-Release"
	// HeaderProof carries the proof of possession of a request:
	// "v1 sub=<runner or session ID> t=<Unix ms> n=<nonce hex>
	// sig=<signature base64url>", with single spaces.
	HeaderProof = "Dustpan-Proof"
	// HeaderContentSHA256 carries the hex SHA-256 of the body of an upload.
	// The proof signs its value as the hash of the body
	// (runner.Signed.BodySHA256). The server checks the proof first,
	// streams the body, and then compares the hash
	// (runner.CheckContentHash).
	HeaderContentSHA256 = "Dustpan-Content-SHA256"
	// HeaderCommit carries the commit of a source snapshot.
	HeaderCommit = "Dustpan-Commit"
	// HeaderPackSHA256 carries the hex SHA-256 of the pack of a source
	// snapshot.
	HeaderPackSHA256 = "Dustpan-Pack-SHA256"
)

// Long polls and limits.
const (
	// MaxPollWait is the longest wait of a long poll. It stays below the
	// idle timeouts of common proxies and load balancers.
	MaxPollWait = 50 * time.Second
	// MaxBody is the largest JSON body of a request or an answer. The
	// streams of a source, a plan part, a log chunk and a sweep report have
	// their own limits.
	MaxBody = 4 << 20
)

// Caps of the uploads of one session. A request above a cap fails with
// ErrorInvalid and changes nothing.
const (
	// MaxSessionLogChunk is the largest log chunk that the server takes on the
	// session path, in bytes.
	MaxSessionLogChunk = 64 << 10
	// MaxLogChunksPerStep and MaxLogBytesPerStep bound the log of one step.
	MaxLogChunksPerStep = 20_000
	MaxLogBytesPerStep  = 256 << 20
	// MaxLogChunksPerPhase and MaxLogBytesPerPhase bound the logs of all
	// the steps of one phase or sweep.
	MaxLogChunksPerPhase = 100_000
	MaxLogBytesPerPhase  = 1 << 30
	// MaxProxyRecords is the largest number of records in one batch of the job
	// proxy, and MaxProxyRecordsBody the largest body of a batch, in bytes.
	MaxProxyRecords     = 1000
	MaxProxyRecordsBody = 1 << 20
	// MaxProxyRecordBatches and MaxProxyRecordBytes bound the proxy log of one
	// claim. At one batch each second, the first one is more than 13 hours,
	// which is longer than the lifetime of the CA of a job proxy. A step that opens
	// connections to the server all the time gets to it in more than 3 hours.
	MaxProxyRecordBatches = 50_000
	MaxProxyRecordBytes   = 256 << 20
	// MaxPlanParts bounds the parts of a plan that a session stages. The
	// server deletes the staged parts of a session that ends with no
	// commit.
	MaxPlanParts = 8
)

// NoncePaths are the paths whose requests are not safe to repeat. The
// server keeps the nonce of each proof on them until
// runner.NonceExpiry, and refuses a second proof with the same nonce with
// ErrorBadProof (runner.SessionStore.UseNonce).
//
//nolint:gochecknoglobals // A fixed list, read only.
var NoncePaths = []string{
	PathRotate, PathPoll, PathClaimHandoff, PathSession, PathClaimProxyHandoff, PathProxySession,
}

// NeedsNonce reports whether the server keeps the nonce of a proof on the
// path pattern p, one of the Path constants.
func NeedsNonce(p string) bool {
	return slices.Contains(NoncePaths, p)
}

// Error is the body of every answer with a status of 400 or above.
type Error struct {
	// Code is one of the Error constants.
	Code string `json:"code"`
	// Message says what failed, in plain words, with no secret.
	Message string `json:"message"`
	// Supported is the range of releases that the server accepts, for
	// example "1.6.x to 1.8.x", with ErrorVersionUnsupported only.
	Supported string `json:"supported,omitempty"`
}

// maxSupported is the largest size of a range of releases that a client
// shows, in bytes.
const maxSupported = 32

// supportedRange is the exact form of a range of releases that the server
// writes, for example "1.6.x to 1.8.x".
var supportedRange = regexp.MustCompile(
	`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.x to (0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.x$`,
)

// rangeParts is the length of a match of supportedRange: the whole text and
// its four numbers.
const rangeParts = 5

// SupportedRange returns the range of releases that the server accepts, in a
// form that a client can put into a log or an error. It returns "" for a code
// other than ErrorVersionUnsupported, and for a value of Supported that does
// not have the exact form of a range or has more than 32 bytes: a server or a
// proxy can send any text in the field. The limit stays with the pattern,
// because the pattern accepts a number of any length. It also returns "" for
// a range that no server writes: one with two major releases, or one whose
// first release is after its last.
func (e *Error) SupportedRange() string {
	if e.Code != ErrorVersionUnsupported || len(e.Supported) > maxSupported {
		return ""
	}

	m := supportedRange.FindStringSubmatch(e.Supported)
	if len(m) != rangeParts || m[1] != m[3] || numberAfter(m[2], m[4]) {
		return ""
	}

	return e.Supported
}

// numberAfter reports whether the number a is larger than b. Both are decimal
// digits with no leading zero, of any length.
func numberAfter(a, b string) bool {
	if len(a) != len(b) {
		return len(a) > len(b)
	}

	return a > b
}

// The codes of Error, and the HTTP status of each.
const (
	ErrorInvalid            = "invalid"             // 400
	ErrorRequestAfterEnd    = "request-after-end"   // 400: send the records before that request in a smaller batch
	ErrorBadProof           = "bad-proof"           // 401
	ErrorKeyExpired         = "key-expired"         // 401: join again
	ErrorRetired            = "retired"             // 403
	ErrorGrantLost          = "grant-lost"          // 403: the starter of the job lost its grant
	ErrorProfileRefused     = "profile-refused"     // 403: a rule stops the profiles of the job
	ErrorTokenUsed          = "token-used"          // 401
	ErrorTokenExpired       = "token-expired"       // 401
	ErrorNotFound           = "not-found"           // 404
	ErrorClaimLost          = "claim-lost"          // 409: stop the work
	ErrorCanceled           = "canceled"            // 409: stop the step with the grace period
	ErrorConflict           = "conflict"            // 409
	ErrorSourceNotReady     = "source-not-ready"    // 409 with Retry-After
	ErrorSourceFailed       = "source-failed"       // 409: the code of the job never comes, and the message says why
	ErrorPlanStale          = "plan-stale"          // 409: the phase failed
	ErrorVersionUnsupported = "version-unsupported" // 426
	ErrorVersionAhead       = "version-ahead"       // 426: retry with backoff
	ErrorRateLimited        = "rate-limited"        // 429 with Retry-After
	ErrorUnavailable        = "unavailable"         // 503 with Retry-After
	ErrorTooLarge           = "too-large"           // 413: the recovery file is above the state upload limit
)

// The codes of Error of the paths of the job proxy, and the HTTP status of
// each.
const (
	ErrorWrongSessionKind   = "wrong-session-kind"   // 403: a session of the other kind
	ErrorIsolationRefused   = "isolation-refused"    // 403: the isolation cannot keep the proxy rules
	ErrorRulesNotRenderable = "rules-not-renderable" // 422: the proxy does not start
	ErrorNoUpstream         = "no-upstream"          // 404: the pool has no upstream credential
)

// The codes of Error of the apply claim routes, and the HTTP status of
// each.
const (
	ErrorClaimOverlap         = "claim-overlap"          // 409: the claim shares an address with an accepted claim
	ErrorClaimClosureUnproven = "claim.closure-unproven" // 409: the claim holds a replace action
	ErrorClaimStaleBase       = "claim-stale-base"       // 422: a later version touched the claim after its base
	ErrorClaimEmptySet        = "claim-empty-set"        // 422: the claim holds no resource address
	ErrorClaimBadBase         = "claim-bad-base"         // 422: the claim names an unknown base version
	ErrorClaimLocked          = "claim-locked"           // 422: the workspace of the claim is locked
	ErrorClaimEnded           = "claim-ended"            // 409: the claim ended; register a new claim
	ErrorClaimRequired        = "claim-required"         // 409: the job has no accepted claim
	ErrorUnprocessable        = "unprocessable"          // 422: the request is well formed but cannot run
	ErrorForbidden            = "forbidden"              // 403: the caller lacks the action on the object
	ErrorGone                 = "gone"                   // 410: the object is deleted
)

// JoinRequest registers a runner. The token is the secret of the join
// token. Proof is the signature of runner.JoinChallenge by the new key.
type JoinRequest struct {
	Token     string            `json:"token"`
	Pool      string            `json:"pool"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Isolation string            `json:"isolation"`
	Labels    map[string]string `json:"labels,omitempty"`
	PublicKey []byte            `json:"publicKey"`
	Proof     []byte            `json:"proof"`
}

// JoinResponse is the answer to a join.
type JoinResponse struct {
	Runner      string    `json:"runner"`
	Pool        string    `json:"pool"`
	Namespace   string    `json:"namespace"`
	KeyExpires  time.Time `json:"keyExpires"`
	Lease       Duration  `json:"lease"`
	Concurrency int       `json:"concurrency"`
}

// RotateRequest replaces the key of a runner. NextProof is the signature
// of runner.RotateChallenge by the new key. The proof header carries the
// signature of the old key.
type RotateRequest struct {
	PublicKey []byte `json:"publicKey"`
	NextProof []byte `json:"nextProof"`
}

// Heartbeat reports the state of a runner every runner.HeartbeatEvery.
type Heartbeat struct {
	// Claims are the operations of the claims that the runner holds.
	Claims []string `json:"claims"`
	// Free is the number of claims that the runner can take now.
	Free int `json:"free"`
}

// HeartbeatResponse tells the runner what to do.
type HeartbeatResponse struct {
	// Cancel lists the claims of Heartbeat.Claims whose work a cancel
	// stops. The runner interrupts their launchers that have no session
	// yet. A launcher with a session sees the cancel itself.
	Cancel []string `json:"cancel,omitempty"`
	// Lost lists the claims of Heartbeat.Claims that are no longer live.
	// The runner ends their launchers and deletes their Jobs or sandboxes.
	Lost []string `json:"lost,omitempty"`
	// RotateKey is true when the key is older than runner.RotateKeyAfter.
	RotateKey bool `json:"rotateKey,omitempty"`
	// Draining is true when an administrator drains the runner.
	Draining bool `json:"draining,omitempty"`
}

// PollRequest asks for work. The server takes the durable kinds from the
// pool of the runner, never from the request.
type PollRequest struct {
	// Wait is the longest wait for work, at most MaxPollWait.
	Wait Duration `json:"wait"`
	// AssignmentVersion is the highest assignment version that the
	// launcher of the runner reads.
	AssignmentVersion int `json:"assignmentVersion"`
}

// Work is one claimed phase or sweep. It holds no secret.
type Work struct {
	Operation string    `json:"operation"`
	Token     int64     `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	Lease     Duration  `json:"lease"`
	// Job and Phase name a phase, Sweep names a sweep.
	Job   string `json:"job,omitempty"`
	Phase int    `json:"phase,omitempty"`
	Sweep string `json:"sweep,omitempty"`
	// Image is the image of the steps, from the settings of the unit or of
	// the sweep target, or empty for the default image of the runner.
	Image string `json:"image,omitempty"`
	// ServiceAccount is the Kubernetes service account of the unit, or
	// empty for the default of the coordinator. It is always empty for a
	// sweep: the coordinator of a pool for sweeps uses its own read-only
	// service account.
	ServiceAccount string   `json:"serviceAccount,omitempty"`
	Deadline       Duration `json:"deadline"`
	Grace          Duration `json:"grace"`
	// PodCheck is the effective pod check of the pool: "designed" or
	// "strict". The coordinator passes it to the check of the admitted pod
	// of an operation. That check counts an empty or unknown value as
	// "strict".
	PodCheck string `json:"podCheck"`
}

// HandoffResponse holds the handoff token of a claim. The runner gives it to
// the launcher through its handoff and keeps no copy.
type HandoffResponse struct {
	HandoffToken string    `json:"handoffToken"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// RenewResponse is the answer to a renewal of a claim.
type RenewResponse struct {
	ExpiresAt time.Time `json:"expiresAt"`
	// Lease is the lease that the renewal started. It is absent when the
	// server did not renew the claim.
	Lease Duration `json:"lease,omitempty"`
	// Canceled is true when a cancel stops the work. The launcher sends
	// SIGINT to the step, waits for its grace period, sends SIGKILL, and
	// finishes the phase.
	Canceled bool `json:"canceled,omitempty"`
	// SessionOpen is true on a renewal by the runner of a claim whose
	// launcher opened its job session. The claim is live, and the server
	// did not renew it. The runner stops its renewals of the claim and
	// leaves the Job or the sandbox alone. It is never the code
	// ErrorClaimLost.
	SessionOpen bool `json:"sessionOpen,omitempty"`
}

// The reasons of a release that count as a refusal of the phase: the third one
// fails the phase. Any other reason is for people, and does not count.
const (
	// ReleaseReasonStepUserRefused is a claim whose step user the coordinator
	// refused. It has no exit code.
	ReleaseReasonStepUserRefused = "step-user-refused"
	// ReleaseReasonLauncherExit is a claim whose launcher ended with an exit
	// code that asks for a release (64, 65, 66 or 67). It needs ExitCode.
	ReleaseReasonLauncherExit = "launcher-exit"
	// ReleaseReasonOperationPodRefused is a claim whose pod of an operation the
	// coordinator refused, before the create or before the handoff. It needs
	// Refusal, and has no exit code.
	ReleaseReasonOperationPodRefused = "operation-pod-refused"
	// ReleaseReasonImagePullFailed is a claim whose image the coordinator could
	// not get. It has no exit code.
	ReleaseReasonImagePullFailed = "image-pull-failed"
	// ReleaseReasonSandboxStartFailed is a claim whose sandbox did not start, so no
	// launcher ran. It has no exit code.
	ReleaseReasonSandboxStartFailed = "sandbox-start-failed"
	// ReleaseReasonWorkRefused is a claim whose work the coordinator does not
	// accept, for example an image that its host does not permit. It has no exit
	// code.
	ReleaseReasonWorkRefused = "work-refused"
)

// ReleaseRequest gives back a claim. Reason is for people, except the
// values above. ExitCode is the exit code of the launcher, and only
// ReleaseReasonLauncherExit takes it. Refusal is the refusal code of the pod
// of an operation, and only ReleaseReasonOperationPodRefused takes it.
type ReleaseRequest struct {
	Reason   string `json:"reason"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Refusal  string `json:"refusal,omitempty"`
}

// SessionRequest exchanges a handoff token for a job session. Proof is the
// signature of runner.SessionChallenge by the new key.
type SessionRequest struct {
	HandoffToken string `json:"handoffToken"`
	PublicKey    []byte `json:"publicKey"`
	Proof        []byte `json:"proof"`
	// Release is the release of the launcher.
	Release string `json:"release"`
	// StepUser is the user of the steps, as {"uid": <n>, "gid": <n>}, or absent
	// when the steps run as the user of the launcher. The server reads it with
	// a strict tokenizer, so the field is raw here.
	StepUser json.RawMessage `json:"stepUser,omitempty"`
}

// SessionResponse holds the job session and the assignment.
type SessionResponse struct {
	Session   string    `json:"session"`
	ExpiresAt time.Time `json:"expiresAt"`
	Lease     Duration  `json:"lease"`
	// AssignmentVersion is the version of Assignment.
	AssignmentVersion int        `json:"assignmentVersion"`
	Assignment        Assignment `json:"assignment"`
}

// Assignment is what the launcher runs. It holds no secret.
type Assignment struct {
	Namespace string `json:"namespace"`
	// Unit is the unit reference of a phase, as a string, or empty for a
	// sweep.
	Unit  string `json:"unit,omitempty"`
	Tool  string `json:"tool,omitempty"`
	Job   string `json:"job,omitempty"`
	Phase string `json:"phase,omitempty"`
	Sweep string `json:"sweep,omitempty"`
	// ServerURL is the URL that a tool uses for its state.
	ServerURL string `json:"serverURL"`
	// Source names the snapshot of the code, or nil for a sweep.
	Source *Source `json:"source,omitempty"`
	// FileSet names the uploaded files of the job, or is nil. An assignment has
	// a Source or a FileSet, never both.
	FileSet *FileSet `json:"fileSet,omitempty"`
	// Variables is true when the job has run variables. Only a plan phase has
	// them. The values are secret, so they are not here: the launcher gets them
	// at PathSessionVariables.
	Variables bool   `json:"variables,omitempty"`
	Steps     []Step `json:"steps"`
	// TimeLimit is the longest time for all steps of the phase, or zero for no
	// limit. The launcher stops the running step at the limit and starts no
	// other step.
	TimeLimit Duration `json:"timeLimit,omitempty"`
	// Plan is the plan of an apply phase, with the hashes of its parts.
	Plan *Plan `json:"plan,omitempty"`
	// GitCredentials is the git credential mode of the pool, and Helper
	// the helper of the mode custom.
	GitCredentials string `json:"gitCredentials"`
	GitHelper      string `json:"gitHelper,omitempty"`
	// Profile is a profile that the server cannot deliver. A server of this
	// release leaves it empty, and a launcher refuses each tool step when it is
	// set.
	Profile string `json:"profile,omitempty"`
	// Profiles are the profiles that the server opens for each tool step, in
	// their order.
	Profiles []AssignmentProfile `json:"profiles,omitempty"`
}

// AssignmentProfile names one revision of a profile that a job fixed.
type AssignmentProfile struct {
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

// FileSet names one uploaded file set. The SHA-256 of the tar file is in the
// manifest, which the launcher compares with Digest first.
type FileSet struct {
	// Digest is "sha256:" and the hex SHA-256 of the manifest.
	Digest string `json:"digest"`
	// ManifestSize and TarSize are the sizes in bytes of the plain content.
	ManifestSize int64 `json:"manifestSize"`
	TarSize      int64 `json:"tarSize"`
	// Limits are the effective limits of the pool.
	Limits FileSetLimits `json:"limits"`
}

// FileSetLimits are the limits of a file set for the jobs of one pool.
type FileSetLimits struct {
	// Manifest is the most bytes of a manifest, Tar of the tar file, Content of
	// all files together and File of one file.
	Manifest int64 `json:"manifest"`
	Tar      int64 `json:"tar"`
	Content  int64 `json:"content"`
	File     int64 `json:"file"`
	// Entries is the most entries of a file set.
	Entries int `json:"entries"`
}

// RunVariables is the answer of PathSessionVariables. The values are secret:
// the launcher masks them in the log.
type RunVariables struct {
	Variables []RunVariable `json:"variables"`
}

// RunVariable is one variable of a run.
type RunVariable struct {
	Name string `json:"name"`
	// Value is the HCL expression as the CLI sent it. It is secret.
	Value string `json:"value"`
}

// Source names one source snapshot.
type Source struct {
	Commit string `json:"commit"`
	// ObjectFormat is "sha1" or "sha256", as the repository uses.
	ObjectFormat string `json:"objectFormat"`
	PackSHA256   string `json:"packSha256"`
	PackSize     int64  `json:"packSize"`
	// Directory is the directory of the code location in the checkout.
	Directory string `json:"directory"`
	// Submodules are the submodules that the policy allowed, each with its
	// own pack.
	Submodules []Submodule `json:"submodules,omitempty"`
	// LargeFiles are the Git LFS objects that the policy allowed.
	LargeFiles []LargeFile `json:"largeFiles,omitempty"`
}

// Submodule is one allowed submodule of a snapshot.
type Submodule struct {
	Path       string `json:"path"`
	Commit     string `json:"commit"`
	PackSHA256 string `json:"packSha256"`
	PackSize   int64  `json:"packSize"`
}

// LargeFile is one Git LFS object of a snapshot.
type LargeFile struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

// Step is one step of the assignment, as package job defines it.
type Step struct {
	Name             string            `json:"name"`
	Role             string            `json:"role"`
	Args             []string          `json:"args"`
	Env              map[string]string `json:"env,omitempty"`
	Dir              string            `json:"dir,omitempty"`
	Timeout          Duration          `json:"timeout"`
	AllowFailure     bool              `json:"allowFailure,omitempty"`
	ChangesResources bool              `json:"changesResources,omitempty"`
	// CountResources is true for the step after which the launcher counts the
	// resources that a destroy left in the state. See Finish.ResourcesLeft.
	CountResources bool     `json:"countResources,omitempty"`
	Outputs        []Output `json:"outputs,omitempty"`
	// TakesValues is true when the launcher gives the step the file of
	// CredentialsResponse.Values with the flag -var-file.
	TakesValues bool `json:"takesValues,omitempty"`
}

// Output is one file that a step leaves.
type Output struct {
	StandardOutput bool   `json:"standardOutput,omitempty"`
	Kind           string `json:"kind"`
	// Path is the file of the output, or empty when Args names a program.
	Path string `json:"path,omitempty"`
	// Args is the argument list of the program that writes the output to its
	// standard output, or empty when Path names a file.
	Args []string `json:"args,omitempty"`
	// Needed is true when a later phase of the job reads the output.
	Needed bool `json:"needed,omitempty"`
}

// Plan is the plan that an apply phase applies.
type Plan struct {
	ID    string     `json:"id"`
	Parts []PlanPart `json:"parts"`
	// ApplyPath is the path of the part plan-apply, relative to the directory
	// of the code location. The step of the plan phase wrote the plan there,
	// and the launcher writes it there for the steps of the apply phase. It is
	// empty when the plan phase declares no such output, or more than one. A
	// launcher refuses a plan with no path.
	ApplyPath string `json:"applyPath,omitempty"`
}

// PlanPart is one part of a plan, with the hash of its plain text.
type PlanPart struct {
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// CredentialsRequest asks for the credentials of one step.
type CredentialsRequest struct {
	Step string `json:"step"`
}

// CredentialsResponse holds the credentials of one step. The launcher
// writes Files to the memory-backed volume with mode 0600, and gives Token
// to the tool through the credentials helper or the credentials file of
// the tool. It never puts a value in a variable.
type CredentialsResponse struct {
	// Token is the job token of the phase, for the state of the unit, or
	// empty for a sweep.
	Token     string    `json:"token,omitempty"`
	ExpiresAt time.Time `json:"expiresAt"`
	// Files are the credential files of the profile, by their name in the
	// profile. Each value is masked in the log.
	Files []CredentialFile `json:"files,omitempty"`
	// Git is the git credential of the step, or nil. The server sets it only
	// for a pool with the git credential mode forge.
	Git *GitCredential `json:"git,omitempty"`
	// Variables are the environment variables of the profiles. None holds a
	// secret.
	Variables []CredentialVariable `json:"variables,omitempty"`
	// Values are the values of the profiles for the variables of OpenTofu, as one
	// JSON object. They can hold secrets. The launcher writes them to a file.
	Values json.RawMessage `json:"values,omitempty"`
	// Secrets are the texts of the profiles that the log must hide. The launcher
	// adds each to its masker before it writes a file.
	Secrets [][]byte `json:"secrets,omitempty"`
	// Profiles are the revisions that the server opened for this answer. The
	// launcher refuses an answer that does not name those of the assignment, so a
	// step never runs without the values of its profiles.
	Profiles []AssignmentProfile `json:"profiles,omitempty"`
	// Withheld names each export of the profiles that the step does not get, because
	// it needs a secret of the other phase. The launcher writes each name to the log.
	Withheld []string `json:"withheld,omitempty"`
}

// CredentialVariable is one environment variable of a profile.
type CredentialVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// GitCredential is the git credential of one step. The server gives it only
// in the git credential mode forge. Token reads only the repository of the
// code location of the job, and it expires at ExpiresAt, at most one hour
// after the server made it. The launcher gives Username and Token to git
// only for Host and Repository, and only over HTTPS.
type GitCredential struct {
	// Host is the host of the git address of the repository, with its port
	// when the address has one.
	Host string `json:"host"`
	// Repository is the path of the git address of the repository on Host,
	// with no slash at its start and no ".git" at its end, for example
	// "acme/infra". The launcher refuses a git request for another path.
	Repository string `json:"repository"`
	// Username is the user name that the Git host expects with Token.
	Username string `json:"username"`
	// Token is the secret. The launcher masks it in the log.
	Token string `json:"token"`
	// ExpiresAt is the time after which the Git host refuses Token.
	ExpiresAt time.Time `json:"expiresAt"`
}

// CredentialFile is one credential file of a profile. PathVariable is the
// variable that names the file for the tool, for example
// AWS_SHARED_CREDENTIALS_FILE. The launcher sets it to the path of the
// file. The variable holds a path, never a credential.
type CredentialFile struct {
	Name         string `json:"name"`
	Content      []byte `json:"content"`
	PathVariable string `json:"pathVariable,omitempty"`
}

// ProxySessionResponse holds the proxy session and the proxy assignment.
type ProxySessionResponse struct {
	Session    string          `json:"session"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	Lease      Duration        `json:"lease"`
	Assignment ProxyAssignment `json:"assignment"`
}

// ProxyAssignment is what the job proxy of a phase applies. It holds no
// secret: the upstream credential has its own path.
type ProxyAssignment struct {
	Namespace string `json:"namespace"`
	// Unit is the unit reference of the phase.
	Unit string `json:"unit"`
	// Operation is the operation of the job: plan, apply, destroy or refresh.
	Operation string `json:"operation"`
	// Rules are the rendered proxy rules of the namespace, then of the unit.
	Rules []ProxyRule `json:"rules"`
	// RulesDigest is "sha256:" and the hex SHA-256 of the rendered rules.
	RulesDigest string `json:"rulesDigest"`
	// ServerHost is the host of the server, for the tunnel to the server. It has a
	// port, as in "dustpan.example.com:8443", when that is not 443.
	ServerHost string `json:"serverHost"`
	// AllowedRanges are the private ranges of the pool that the proxy may
	// open.
	AllowedRanges []string `json:"allowedRanges"`
	// UpstreamURL is the upstream proxy of the pool, or empty for none.
	UpstreamURL string `json:"upstreamURL"`
}

// ProxyRule is one rendered proxy rule with the scope that holds it.
type ProxyRule struct {
	// Scope is "namespace" or "unit".
	Scope             string   `json:"scope"`
	ID                string   `json:"id"`
	Operations        []string `json:"operations"`
	Host              string   `json:"host"`
	Port              int      `json:"port"`
	Mode              string   `json:"mode"`
	Methods           []string `json:"methods"`
	Paths             []string `json:"paths"`
	Credential        string   `json:"credential,omitempty"`
	ClientCertificate string   `json:"clientCertificate,omitempty"`
	ServerTrust       string   `json:"serverTrust"`
}

// ProxyRecordsRequest is one batch of the records of the job proxy: 1 to
// MaxProxyRecords records, in the order in which the job proxy made them. The
// server refuses the whole batch when one record is not valid.
//
// With Last, the request is the end mark of the log: it has no records, and its number
// is the number of the batches before it. No batch comes after it. The server takes the
// last batches and the end mark for 30 seconds after the end of the phase.
type ProxyRecordsRequest struct {
	Records []ProxyRecord     `json:"records"`
	Last    *ProxyRecordsLast `json:"last,omitempty"`
}

// ProxyRecordsLast is the end mark of the records of a job proxy.
type ProxyRecordsLast struct {
	// Missing is the number of the records that the job proxy could not send. The
	// server refuses an end mark without it.
	Missing *int64 `json:"missing"`
}

// ProxyRecord is one part of the record of one request. It has no field for a
// header, a body, a query, a credential or the text of an error.
type ProxyRecord struct {
	// ID counts the requests of one job proxy from 1. The start and the end of
	// a request have the same ID.
	ID int64 `json:"id"`
	// Part is "start" or "end" for an allowed request, and "refused" for a
	// refused one.
	Part      string    `json:"part"`
	Time      time.Time `json:"time"`
	Operation string    `json:"operation"`
	// Mode is the mode of the proxy rule, or empty when no proxy rule names
	// the host.
	Mode   string `json:"mode"`
	Method string `json:"method"`
	Host   string `json:"host"`
	// Path is the canonical path, or empty.
	Path string `json:"path"`
	// Rule is the ID of the proxy rule, or empty.
	Rule string `json:"rule"`
	// Reason is one of the fixed reasons of the job proxy, or empty.
	Reason string `json:"reason"`
	Status int    `json:"status"`
	Bytes  int64  `json:"bytes"`
}

// UpstreamCredentialResponse holds the credential of the upstream proxy of
// the pool. The job proxy keeps it in memory only.
type UpstreamCredentialResponse struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// StepEnd records the end of a step.
type StepEnd struct {
	ExitCode   int       `json:"exitCode"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	// LogChunks is the number of chunks of the log, and LogSHA256 the hex
	// SHA-256 of the whole log.
	LogChunks int    `json:"logChunks"`
	LogSHA256 string `json:"logSha256"`
	// CleanupMode is how the launcher ends the processes that the step left.
	// The server refuses an empty or unknown value.
	CleanupMode CleanupMode `json:"cleanupMode"`
	// SweepFailure is the reason of a failed sweep or a refused start, or
	// empty when the sweep succeeded.
	SweepFailure SweepFailure `json:"sweepFailure,omitempty"`
	// RunAs is the user and the group that the step ran as, as
	// {"uid": <n>, "gid": <n>}, or absent. The server reads it with a strict
	// tokenizer, so the field is raw here.
	RunAs json.RawMessage `json:"runAs,omitempty"`
	// HelperDenials counts the requests that the helper socket of the step
	// refused, one entry for each reason with a count above 0.
	HelperDenials []HelperDenial `json:"helperDenials,omitempty"`
	// GitRefusals are the git requests of the step that the launcher refused
	// for their repository, at most MaxGitRefusals entries. The server writes
	// one audit entry for each.
	GitRefusals []GitRefusal `json:"gitRefusals,omitempty"`
}

// GitRefusedReason is why the launcher gave no git credential to a git
// request for the host of the credential.
type GitRefusedReason string

// The reasons of a refused git request.
const (
	// GitRefusedNoPath is a request that names no repository: git sends the
	// path only with the setting credential.useHttpPath.
	GitRefusedNoPath GitRefusedReason = "git-no-path"
	// GitRefusedPath is a request whose path is not a repository path.
	GitRefusedPath GitRefusedReason = "git-path-invalid"
	// GitRefusedRepository is a request for a repository that is not the
	// repository of the credential.
	GitRefusedRepository GitRefusedReason = "git-other-repository"
	// GitRefusedMore counts the refusals that have no entry of their own,
	// because the step end holds MaxGitRefusals entries.
	GitRefusedMore GitRefusedReason = "git-more-refusals"
)

// GitRefusedReasons returns each reason of a refused git request, in a fixed
// order.
func GitRefusedReasons() []GitRefusedReason {
	return []GitRefusedReason{GitRefusedNoPath, GitRefusedPath, GitRefusedRepository, GitRefusedMore}
}

// Limits of the refused git requests of one step end.
const (
	// MaxGitRepository is the longest repository path of a git request or of a
	// git credential, in bytes. The launcher and the server have this one limit.
	MaxGitRepository = 1 << 10
	// MaxGitRefusals is the most entries of GitRefusals. The last one has the
	// reason GitRefusedMore when the step made more different refusals.
	MaxGitRefusals = 16
	// MaxGitRefusalCount is the largest count of one entry.
	MaxGitRefusalCount = 1<<31 - 1
)

// GitRefusal is the refused git requests of a step with one reason and one
// repository.
type GitRefusal struct {
	Reason GitRefusedReason `json:"reason"`
	// Repository is the repository that git asked for. Only the reason
	// GitRefusedRepository has it.
	Repository string `json:"repository,omitempty"`
	// Count is the number of requests, 1 or more.
	Count int64 `json:"count"`
}

// HelperDeniedReason is why the helper socket of a step refused a connection,
// or why the helper of an operation refused a file of the shared volume.
type HelperDeniedReason string

// The reasons of a refused helper connection.
const (
	// HelperDeniedPeer is a peer whose user ID is not the step user.
	HelperDeniedPeer HelperDeniedReason = "peer"
	// HelperDeniedPeerCred is a failed read of the peer credentials.
	HelperDeniedPeerCred HelperDeniedReason = "peercred"
	// HelperDeniedRequest is a request that failed a boundary check, or an
	// answer that could not be written.
	HelperDeniedRequest HelperDeniedReason = "request"
	// HelperDeniedLimit is a connection above the limit of open connections.
	HelperDeniedLimit HelperDeniedReason = "limit"
	// HelperDeniedDeadline is a connection with no full line before the read
	// deadline.
	HelperDeniedDeadline HelperDeniedReason = "deadline"
	// HelperDeniedKey is a peer of the handoff socket of an operation with a
	// key that is not the key of the claim.
	HelperDeniedKey HelperDeniedReason = "key"
	// HelperDeniedStep is a request for credentials on the handoff socket
	// while no step of the role tool runs, or after the supervisor reported a
	// secrets volume that is not in memory.
	HelperDeniedStep HelperDeniedReason = "step"
	// HelperDeniedSharedName is a read of the shared checkout volume with a
	// name that is not local and clean.
	HelperDeniedSharedName HelperDeniedReason = "shared-name"
	// HelperDeniedSharedSymlink is a symbolic link on the shared volume.
	HelperDeniedSharedSymlink HelperDeniedReason = "shared-symlink"
	// HelperDeniedSharedNotRegular is a FIFO, a device, a socket or a
	// directory on the shared volume.
	HelperDeniedSharedNotRegular HelperDeniedReason = "shared-not-regular"
	// HelperDeniedSharedHardLink is a file with more than one hard link on the
	// shared volume.
	HelperDeniedSharedHardLink HelperDeniedReason = "shared-hard-link"
	// HelperDeniedSharedTooLarge is a file above 16 MiB on the shared volume.
	HelperDeniedSharedTooLarge HelperDeniedReason = "shared-too-large"
	// HelperDeniedSharedChanged is a file that another file replaced between
	// the check and the open.
	HelperDeniedSharedChanged HelperDeniedReason = "shared-changed"
	// HelperDeniedSharedMissing is a file that is not on the shared volume.
	HelperDeniedSharedMissing HelperDeniedReason = "shared-missing"
)

// HelperDeniedReasons returns each reason of a refused helper connection or
// read, in a fixed order.
func HelperDeniedReasons() []HelperDeniedReason {
	return []HelperDeniedReason{
		HelperDeniedPeer,
		HelperDeniedPeerCred,
		HelperDeniedRequest,
		HelperDeniedLimit,
		HelperDeniedDeadline,
		HelperDeniedKey,
		HelperDeniedStep,
		HelperDeniedSharedName,
		HelperDeniedSharedSymlink,
		HelperDeniedSharedNotRegular,
		HelperDeniedSharedHardLink,
		HelperDeniedSharedTooLarge,
		HelperDeniedSharedChanged,
		HelperDeniedSharedMissing,
	}
}

// MaxHelperDenialCount is the largest count of one reason in a step end.
const MaxHelperDenialCount = 1<<31 - 1

// HelperDenial is the count of the refused connections of one reason.
type HelperDenial struct {
	Reason HelperDeniedReason `json:"reason"`
	Count  int64              `json:"count"`
}

// CleanupMode is how the launcher ends the processes that a step leaves.
type CleanupMode string

// The cleanup modes of the launcher.
const (
	// CleanupPID1 is the mode of a launcher that is process 1 of its PID
	// namespace: it ends every other process of the namespace.
	CleanupPID1 CleanupMode = "pid1"
	// CleanupSubreaper is the mode of a launcher that is not process 1 and
	// is a child subreaper: it ends each process that a step leaves below it.
	CleanupSubreaper CleanupMode = "subreaper"
	// CleanupProcessGroup is the mode of a platform with no subreaper: only
	// the process group of the step ends.
	CleanupProcessGroup CleanupMode = "process-group"
)

// SweepFailure is the reason of a failed sweep or a refused start.
type SweepFailure string

// The reasons of a failed sweep.
const (
	// SweepFailureNone means that the sweep succeeded.
	SweepFailureNone SweepFailure = ""
	// SweepFailureSubreaper means that the launcher could not set the child
	// subreaper flag.
	SweepFailureSubreaper SweepFailure = "subreaper"
	// SweepFailureSurvivor means that a process stayed after the sweep.
	SweepFailureSurvivor SweepFailure = "survivor"
	// SweepFailureCapRounds means that the sweep stopped at its cap of rounds.
	SweepFailureCapRounds SweepFailure = "cap-rounds"
	// SweepFailureCapTime means that the sweep stopped at its cap of time.
	SweepFailureCapTime SweepFailure = "cap-time"
	// SweepFailureProc means that the scan of /proc cannot see every process.
	SweepFailureProc SweepFailure = "proc"
	// SweepFailureHelper means that the sweep helper or the step child of a
	// separate step user failed or did not end in its bound.
	SweepFailureHelper SweepFailure = "helper"
)

// PlanCommit stores the staged parts as the plan. A second commit with the
// same parts and hashes under the same claim changes nothing and answers
// 204. A commit with other parts after a commit fails with ErrorConflict.
type PlanCommit struct {
	Parts []PlanPart `json:"parts"`
}

// Finish ends the phase.
type Finish struct {
	Succeeded bool   `json:"succeeded"`
	Message   string `json:"message,omitempty"`
	// ResourcesLeft is the count of the managed resources that the launcher made in
	// the state after a destroy. It is absent when the launcher did not count, which
	// is different from the count 0.
	ResourcesLeft *ResourcesLeft `json:"resourcesLeft,omitempty"`
	// LeaseLost is true when the launcher counted the claim as lost before
	// this report and ended its steps. The claim can still be live on the
	// server, because the answer to a renewal can get lost. The last state
	// write of the step can be missing then. If a changing step began,
	// the server keeps the change hold on the unit even when this report
	// says the phase succeeded. A state lock that the step still holds stays.
	LeaseLost bool `json:"leaseLost,omitempty"`
	// UnstoredState is the recovery file fact of the changing step, or absent
	// when the launcher found no new file.
	UnstoredState *UnstoredState `json:"unstoredState,omitempty"`
}

// UnstoredState is what the launcher reports about the recovery file
// errored.tfstate of one changing step.
type UnstoredState struct {
	Step   string `json:"step"`
	Result string `json:"result"`
	Size   *int64 `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ResourcesLeft is a count of the managed resources in one state.
type ResourcesLeft struct {
	// Count is the number of the resources. The server refuses a report without it.
	Count *int64 `json:"count"`
	// State names the state that the launcher counted: the SHA-256 of its serial, a
	// slash and its lineage, in lower case hexadecimal.
	State string `json:"state"`
}

// Duration is a time.Duration that JSON carries as a whole number of
// milliseconds.
type Duration int64

// Std returns d as a time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d) * time.Millisecond
}

// FromStd returns d as a Duration, rounded down to the millisecond.
func FromStd(d time.Duration) Duration {
	return Duration(d / time.Millisecond)
}
