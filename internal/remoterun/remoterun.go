// Package remoterun holds the runs that the OpenTofu CLI starts on the server,
// and the configuration versions that these runs plan. Each run has a job, or a
// reason why it ended with no job.
package remoterun

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Prefixes of the IDs of a remote run.
const (
	// ConfigVersionPrefix starts the ID of each configuration version.
	ConfigVersionPrefix = "cv-"
	// IDPrefix starts the ID of each remote run.
	IDPrefix = "run-"

	runJobPrefix = "job-"
)

// Bounds of a remote run and its configuration version.
const (
	// UploadWindow is how long the upload capability of a configuration
	// version stays valid.
	UploadWindow = 15 * time.Minute
	// MaxPendingVersions is the most configuration versions of one
	// workspace that wait for an upload. One whose capability expired does not
	// count, so an upload that never came blocks nothing.
	MaxPendingVersions = 10
	// MaxMessageBytes is the longest message of a remote run.
	MaxMessageBytes = 4096

	maxRunIDBytes     = 64
	maxRunReasonBytes = 1024
	maxNameBytes      = 1024
	fileSetPrefix     = "sha256:"
)

// Errors of the port of remote runs.
var (
	// ErrVersionNotFound reports that a configuration version does not
	// exist.
	ErrVersionNotFound = errors.New("configuration version not found")
	// ErrVersionNotReady reports a run of a configuration version that
	// has no accepted upload.
	ErrVersionNotReady = errors.New("configuration version has no accepted upload")
	// ErrVersionExists reports that the ID of a new configuration version is in
	// use.
	ErrVersionExists = errors.New("configuration version exists")
	// ErrUploadDenied reports an upload capability that is unknown or
	// expired, or that already took other content.
	ErrUploadDenied = errors.New("configuration upload not allowed")
	// ErrTooManyVersions reports a workspace with the most configuration
	// versions that wait for an upload.
	ErrTooManyVersions = errors.New("too many configuration versions wait for an upload")
	// ErrNotFound reports that a remote run does not exist.
	ErrNotFound = errors.New("remote run not found")
	// ErrExists reports that the ID of a new remote run is in use.
	ErrExists = errors.New("remote run exists")
	// ErrHasJob reports the end of a run whose job exists. Such a run ends
	// with its job.
	ErrHasJob = errors.New("remote run has a job")
	// ErrInvalid reports a record of a remote run, of its
	// configuration version or of its end that is not valid.
	ErrInvalid = errors.New("invalid remote run")
)

// ConfigVersionID is the stable ID of a configuration version.
type ConfigVersionID string

// ConfigStatus is the state of a configuration version.
type ConfigStatus string

// The states of a configuration version. Only a pending one changes.
const (
	// ConfigPending waits for its upload.
	ConfigPending ConfigStatus = "pending"
	// ConfigUploaded has a file set.
	ConfigUploaded ConfigStatus = "uploaded"
	// ConfigErrored had an upload that the server refused.
	ConfigErrored ConfigStatus = "errored"
)

// ConfigVersion is one upload of the configuration of a workspace, for the
// runs of the CLI.
type ConfigVersion struct {
	CreatedAt time.Time
	// UploadExpiresAt is the end of the upload capability.
	UploadExpiresAt time.Time
	// UploadedAt is the time of the upload, or zero while the version waits.
	UploadedAt time.Time
	// Upload is the digest of the capability that may upload the content.
	Upload token.Digest
	// BodyMAC names the uploaded bytes, or is zero while the version waits. A
	// repeated upload of the same bytes changes nothing. Its key is the
	// capability, which the server does not store. So this value does not tell
	// whether a guess of the content is right. FileSet can: it is a hash with no
	// key of the paths, modes, sizes and hashes of the files.
	BodyMAC   BodyMAC
	ID        ConfigVersionID
	Workspace workspace.ID
	// CreatedBy is the subject of the principal that made the version.
	CreatedBy string
	Status    ConfigStatus
	// FileSet is the digest of the file set of an uploaded version.
	FileSet string
	// Reason says why the server refused the upload of an errored version.
	Reason string
	// Speculative reports that a run of the version can only plan.
	Speculative bool
}

// BodyMAC is the HMAC-SHA256 of the SHA-256 of the uploaded bytes.
type BodyMAC [sha256.Size]byte

// newBodyMAC returns the MAC of the bytes with the hash body, with the
// capability of the upload as the key.
func newBodyMAC(capability token.Token, body [sha256.Size]byte) BodyMAC {
	h := hmac.New(sha256.New, []byte(capability.Reveal()))
	h.Write(body[:])

	return BodyMAC(h.Sum(nil))
}

// equal compares in constant time.
func (m BodyMAC) equal(other BodyMAC) bool {
	return hmac.Equal(m[:], other[:])
}

// Upload is the result of the checks of one upload. It has a file set or
// a reason, and never both.
type Upload struct {
	At time.Time
	// Capability is the secret of the upload URL.
	Capability token.Token
	// Body is the SHA-256 of the uploaded bytes. No store keeps it.
	Body [sha256.Size]byte
	ID   ConfigVersionID
	// FileSet is the digest of the file set of an accepted upload.
	FileSet string
	// Reason says why the server refused the upload. It names no path and no
	// content of the upload.
	Reason string
}

// ID is the stable ID of a remote run. It is the ID of its job with
// another prefix, so a run and its job always name each other.
type ID string

// EndState is how a remote run ended that has no job.
type EndState string

// The ends of a remote run with no job. A run with a job has the state of the
// job and no end of its own.
const (
	NotEnded EndState = ""
	Errored  EndState = "errored"
	Canceled EndState = "canceled"
)

// Run is a run that the CLI started on the server.
type Run struct {
	CreatedAt time.Time
	EndedAt   time.Time
	ID        ID
	Workspace workspace.ID
	// Config is the configuration version of the run, of the same workspace.
	Config ConfigVersionID
	// CreatedBy is the subject of the principal that started the run.
	CreatedBy string
	Message   string
	End       EndState
	// Reason says why the run ended with no job.
	Reason string
}

// End ends a remote run that has no job.
type End struct {
	At     time.Time
	ID     ID
	End    EndState
	Reason string
}

// Page selects a part of the runs of a workspace.
type Page struct {
	Offset int
	Limit  int
}

// Store is the port of the remote runs and their configuration
// versions. Each adapter runs remoteruntest.RunStore.
//
// Every write returns an error that matches namespace.ErrFenced for a stale
// fence. A record of another namespace than the one of the fence reads as
// missing. A read by ID is not limited to a namespace: the caller authorizes
// the workspace of the record, and checks that the workspace is live. An ID that
// is not valid reads as missing.
//
// Every write returns namespace.ErrNotFound for a namespace that does not
// exist. Each time of a record is a whole count of milliseconds after 1970, so
// that a record is equal before and after its store. Another time is ErrInvalid.
type Store interface {
	// CreateConfigVersion stores a pending configuration version. It returns
	// workspace.ErrNotFound for a workspace that is not live in the namespace of the
	// fence, ErrInvalid for a record that ValidateNewConfigVersion
	// refuses, ErrVersionExists when the ID is in use, and ErrTooManyVersions
	// when MaxPendingVersions versions of the workspace wait at cv.CreatedAt.
	CreateConfigVersion(ctx context.Context, cv ConfigVersion, fence namespace.Fence) error
	// GetConfigVersion returns the configuration version id, or
	// ErrVersionNotFound.
	GetConfigVersion(ctx context.Context, id ConfigVersionID) (ConfigVersion, error)
	// FinishConfigUpload applies ConfigVersion.Finish in one transaction and
	// returns the stored version. Of two uploads at the same time, one takes
	// the version, and the other is compared with it. It returns
	// ErrVersionNotFound, and the errors of Finish. A route whose caller has
	// only the capability must answer ErrVersionNotFound and ErrUploadDenied in
	// the same way. If not, the answer tells which IDs exist.
	//
	// A restore of a backup ends each capability, so a capability that took a
	// content after the backup never takes a second one.
	FinishConfigUpload(ctx context.Context, u Upload, fence namespace.Fence) (ConfigVersion, error)
	// CreateRemoteRun stores a run before its job starts. It returns
	// ErrInvalid for a record that ValidateNewRun refuses,
	// ErrVersionNotFound when the version is not one of the workspace of
	// the run, ErrVersionNotReady when it has no accepted upload, and
	// ErrExists when the ID is in use.
	CreateRemoteRun(ctx context.Context, r Run, fence namespace.Fence) error
	// GetRemoteRun returns the run id, or ErrNotFound.
	GetRemoteRun(ctx context.Context, id ID) (Run, error)
	// ListRemoteRuns returns the runs of a workspace, newest first, and the
	// count of all its runs. A limit below 1 lists none.
	ListRemoteRuns(ctx context.Context, ws workspace.ID, page Page) ([]Run, int, error)
	// EndRemoteRun ends a run and writes the audit entry e, in one
	// transaction, and returns the stored run. The first end stays: a later one
	// changes nothing and writes no entry. It returns ErrNotFound, ErrInvalid
	// for an end that ValidateEnd refuses, and ErrHasJob when the job
	// ID.JobID exists.
	//
	// This check is one half of a pair. The transaction that inserts the job of
	// a run must hold the same lock and refuse a run that ended. If not, a run
	// can show an end while its job runs.
	EndRemoteRun(ctx context.Context, end End, e audit.Entry, fence namespace.Fence) (Run, error)
}

// IDOfJob returns the ID of the remote run of the job jobID.
func IDOfJob(jobID string) (ID, error) {
	if !validRunID(jobID, runJobPrefix) {
		return "", fmt.Errorf("%w: the ID of the job is not valid", ErrInvalid)
	}

	return ID(IDPrefix + strings.TrimPrefix(jobID, runJobPrefix)), nil
}

// JobID returns the ID of the job of the run, or an empty text for an ID that
// is not valid.
func (id ID) JobID() string {
	if !validRunID(string(id), IDPrefix) {
		return ""
	}

	return runJobPrefix + strings.TrimPrefix(string(id), IDPrefix)
}

// Valid reports whether id has the form of a configuration version ID.
func (id ConfigVersionID) Valid() bool { return validRunID(string(id), ConfigVersionPrefix) }

// Valid reports whether id has the form of a remote run ID.
func (id ID) Valid() bool { return validRunID(string(id), IDPrefix) }

// Finish returns the version after the upload u, and whether it changed. A
// version takes one content: the first upload whose checks ended decides, and
// the same bytes again change nothing. It returns ErrInvalid for an
// upload that has not exactly one of a file set and a reason, and
// ErrUploadDenied for a wrong or expired capability and for other bytes.
func (cv *ConfigVersion) Finish(u *Upload) (ConfigVersion, bool, error) {
	if err := validateConfigUpload(u); err != nil {
		return ConfigVersion{}, false, err
	}

	if u.ID != cv.ID || !cv.Upload.Matches(u.Capability) || !u.At.Before(cv.UploadExpiresAt) {
		return ConfigVersion{}, false, ErrUploadDenied
	}

	if cv.Status != ConfigPending {
		if !cv.BodyMAC.equal(newBodyMAC(u.Capability, u.Body)) {
			return ConfigVersion{}, false, fmt.Errorf("%w: it already has other content", ErrUploadDenied)
		}

		return *cv, false, nil
	}

	next := *cv
	next.Status, next.UploadedAt = ConfigUploaded, u.At.UTC()
	next.BodyMAC = newBodyMAC(u.Capability, u.Body)
	next.FileSet, next.Reason = u.FileSet, u.Reason

	if u.Reason != "" {
		next.Status = ConfigErrored
	}

	return next, true, nil
}

// ValidateNewConfigVersion checks a configuration version before a store makes
// it: it waits for an upload and has a capability with an end.
func ValidateNewConfigVersion(cv *ConfigVersion) error {
	switch {
	case !cv.ID.Valid():
		return fmt.Errorf("%w: the ID of the configuration version is not valid", ErrInvalid)
	case !validOrigin(cv.Workspace, cv.CreatedBy, cv.CreatedAt):
		return errRequired()
	case cv.Upload.IsZero() || !validTime(cv.UploadExpiresAt) || !cv.UploadExpiresAt.After(cv.CreatedAt):
		return fmt.Errorf("%w: a new configuration version has an upload capability with an end", ErrInvalid)
	case cv.UploadExpiresAt.Sub(cv.CreatedAt) > UploadWindow:
		return fmt.Errorf("%w: the upload capability is valid for more than %s", ErrInvalid, UploadWindow)
	case cv.hasUpload():
		return fmt.Errorf("%w: a new configuration version has no upload", ErrInvalid)
	default:
		return nil
	}
}

// ValidateNewRun checks a run before a store makes it.
func ValidateNewRun(r *Run) error {
	switch {
	case !r.ID.Valid() || !r.Config.Valid():
		return fmt.Errorf("%w: the ID of the run or of its configuration version is not valid", ErrInvalid)
	case !validOrigin(r.Workspace, r.CreatedBy, r.CreatedAt):
		return errRequired()
	case !validRunText(r.Message, MaxMessageBytes):
		return fmt.Errorf("%w: the message has more than %d bytes or is not text", ErrInvalid, MaxMessageBytes)
	case r.End != NotEnded || r.Reason != "" || !r.EndedAt.IsZero():
		return fmt.Errorf("%w: a new run has no end", ErrInvalid)
	default:
		return nil
	}
}

// ValidateEnd checks the end of a run: it is errored or canceled, with
// a reason and a time.
func ValidateEnd(end *End) error {
	switch {
	case !end.ID.Valid():
		return fmt.Errorf("%w: the ID of the run is not valid", ErrInvalid)
	case end.End != Errored && end.End != Canceled:
		return fmt.Errorf("%w: a run with no job ends errored or canceled", ErrInvalid)
	case !validTime(end.At) || end.Reason == "" || !validRunText(end.Reason, maxRunReasonBytes):
		return fmt.Errorf("%w: an end has a time and a reason of at most %d bytes", ErrInvalid, maxRunReasonBytes)
	default:
		return nil
	}
}

func errRequired() error {
	return fmt.Errorf("%w: a valid workspace, creator and time are required", ErrInvalid)
}

// validOrigin reports whether a new record names its workspace, its creator and
// its time, in a form that each database can store.
func validOrigin(ws workspace.ID, by string, at time.Time) bool {
	return ws != "" && validRunText(ws.String(), maxNameBytes) &&
		by != "" && validRunText(by, maxNameBytes) && validTime(at)
}

// validTime reports whether t is a whole count of milliseconds after 1970. The
// databases store milliseconds, and 0 means no time.
func validTime(t time.Time) bool {
	return t.UnixMilli() > 0 && t.Equal(time.UnixMilli(t.UnixMilli()))
}

// hasUpload reports whether a field of the result of an upload is set.
func (cv *ConfigVersion) hasUpload() bool {
	return cv.Status != ConfigPending || cv.FileSet != "" || cv.Reason != "" ||
		cv.BodyMAC != BodyMAC{} || !cv.UploadedAt.IsZero()
}

func validateConfigUpload(u *Upload) error {
	switch {
	case (u.FileSet == "") == (u.Reason == ""):
		return fmt.Errorf("%w: an upload has a file set or a reason, and never both", ErrInvalid)
	case u.FileSet != "" && !validFileSetDigest(u.FileSet):
		return fmt.Errorf("%w: the digest of the file set is not valid", ErrInvalid)
	case !validRunText(u.Reason, maxRunReasonBytes):
		return fmt.Errorf("%w: the reason has more than %d bytes or is not text", ErrInvalid, maxRunReasonBytes)
	case !validTime(u.At) || u.Body == [sha256.Size]byte{}:
		return fmt.Errorf("%w: an upload has a time and the hash of its bytes", ErrInvalid)
	default:
		return nil
	}
}

// validRunID reports whether id is prefix and then small letters and digits.
func validRunID(id, prefix string) bool {
	rest, ok := strings.CutPrefix(id, prefix)

	return ok && rest != "" && len(id) <= maxRunIDBytes && !strings.ContainsFunc(rest, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

func validFileSetDigest(digest string) bool {
	hash, ok := strings.CutPrefix(digest, fileSetPrefix)

	return ok && len(hash) == 2*sha256.Size && !strings.ContainsFunc(hash, func(r rune) bool {
		return (r < 'a' || r > 'f') && (r < '0' || r > '9')
	})
}

// validRunText reports whether s is at most limit bytes of UTF-8 with no NUL,
// which one of the databases refuses.
func validRunText(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
