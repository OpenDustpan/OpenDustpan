// Package unitsettings holds the settings of each unit: the code location, the
// executor, the runner pool, the write-back options and the custom steps that
// the job planner reads at the start of a job.
//
// One settings record belongs to one unit, by its stable unit ID. A namespace
// has defaults for the runner pool and the apply timing. The default Git host connection
// belongs to the forge connections of the namespace. There is no merge by
// field across levels: a field of the record is set, or the next level gives
// it (Resolve). Each answer shows the effective value of each field and the
// level that gave it.
//
// This package holds the types, the checks, the effective value and the Store
// port. The SQL adapters live in pkg/store. The HTTP routes live in the
// inventory API.
package unitsettings

import (
	"errors"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Limits of the settings. They bound the stored record.
const (
	// MaxFiles is the largest number of write-back files in one record.
	MaxFiles = 16
	// MaxFileLen is the largest length of the path of a write-back file, in
	// bytes.
	MaxFileLen = 255
	// MaxBodyBytes is the largest request body of a write, in bytes.
	MaxBodyBytes = 256 << 10
)

// AuditActions of the writes of this package. The entry of a write holds one
// change for each changed field.
const (
	// AuditActionChanged is the action of a change of the settings of a unit.
	AuditActionChanged = "unit-settings-changed"
	// AuditActionReset is the action of the removal of the settings of a unit.
	AuditActionReset = "unit-settings-reset"
	// AuditActionDefaultsChanged is the action of a change of the unit
	// defaults of a namespace.
	AuditActionDefaultsChanged = "unit-defaults-changed"
	// AuditActionCollectionDefaultsChanged is the action of a change of the
	// unit defaults of a collection.
	AuditActionCollectionDefaultsChanged = "collection-unit-defaults-changed"
)

var (
	// ErrInvalid reports settings, a unit or defaults that fail validation.
	ErrInvalid = errors.New("unit settings are not valid")
	// ErrNotFound reports that a unit has no settings record. A unit with no
	// record is a valid unit: its fields come from the next level.
	ErrNotFound = errors.New("unit settings not found")
	// ErrUnknownUnit reports a unit that does not exist in its namespace, or
	// whose stable unit ID and name point to different units.
	ErrUnknownUnit = errors.New("unit not found")
	// ErrUnknownCollection reports a collection that does not exist in its
	// namespace, or whose stable ID and name point to different collections.
	ErrUnknownCollection = errors.New("collection not found")
	// ErrConflict reports that the stored version is not the version that
	// the caller read. A writer that gets it reads the record again.
	ErrConflict = errors.New("unit settings changed since the version that was read")
)

// Settings is the settings record of one unit. An empty field means that the
// field is not set at this level. Resolve gives the effective value.
type Settings struct {
	// Unit is the unit reference with its stable unit ID set
	// (identity.Object.WithUnitID). A rename of the unit keeps the record.
	Unit identity.Object `json:"-"`
	// Executor is empty, runner or write-back.
	Executor job.ExecutorKind `json:"executor,omitempty"`
	// Pool is the ID of the runner pool for jobs, or empty.
	Pool string `json:"pool,omitempty"`
	// CodeLocation is the one code location of the unit.
	CodeLocation CodeLocation `json:"codeLocation"`
	// WriteBack holds the options of the write-back executor.
	WriteBack WriteBack `json:"writeBack"`
	// ReviewRequests holds the settings of pull request automation.
	ReviewRequests ReviewRequests `json:"reviewRequests"`
	// ApplyTiming is empty, post-merge or pre-merge. The namespace can forbid a
	// value that differs from its own (CheckOverride).
	ApplyTiming ApplyTiming `json:"applyTiming,omitempty"`
	// Execution selects what gives the steps and the time limits of the jobs of
	// the unit.
	Execution Execution `json:"execution,omitzero"`
	// Steps are the custom steps of the unit. No step means the default steps
	// of the tool. The server marks the steps with job.MarkCustomSteps at
	// the start of a job, so ChangesResources is false here.
	Steps []job.Step `json:"-"`
	// Approved is the code location that the unit may give its profiles to. A
	// store sets it from Approval, and a value in a write has no effect.
	Approved ApprovedLocation `json:"-"`
	// Approval sets Approved in a write. Nil keeps the stored value. A read
	// returns nil.
	Approval *Approval `json:"-"`
	// Version counts the writes of the record, from 1. It is 0 for a unit
	// with no record. A write carries the version that the caller read.
	Version int64 `json:"-"`
	// UpdatedAt is the time of the last write, or the zero time for a unit
	// with no record.
	UpdatedAt time.Time `json:"-"`
}

// CodeLocation is the place in a Git host where the code of a unit lives. A
// unit has one code location. A module of another repository is a module
// source of the code, which the git credential mode of the runner pool
// serves.
type CodeLocation struct {
	// Connection is the ID of the Git host connection, or empty for the
	// default connection of the namespace.
	Connection string `json:"connection,omitempty"`
	// Repository is the repository, such as acme/infra, or an https URL.
	Repository string `json:"repository,omitempty"`
	// Ref is the branch that the unit deploys from. It is the default branch
	// of a review request.
	Ref string `json:"ref,omitempty"`
	// Directory is the working directory: a clean relative path, or empty
	// for the root of the repository. A write accepts RootDirectory for the
	// root too, and stores it as empty (see CanonicalDirectory).
	Directory string `json:"directory,omitempty"`
}

// CanonicalDirectory returns the stored form of the directory dir: empty for
// RootDirectory, and dir for every other value. The root has one stored form,
// so a record that names the root and a record that names no directory are
// equal, and the effective value of both is RootDirectory with the built-in
// origin. A GET answer shows RootDirectory, so a client can send it back.
func CanonicalDirectory(dir string) string {
	if dir == RootDirectory {
		return ""
	}

	return dir
}

// Canonical returns a copy of s in its stored form: the directory is
// CanonicalDirectory of the directory of s, and the default source is empty.
func (s *Settings) Canonical() Settings {
	c := *s
	c.CodeLocation.Directory = CanonicalDirectory(s.CodeLocation.Directory)

	if c.Execution.Source == job.SourceDefault {
		c.Execution.Source = ""
	}

	return c
}

// WriteBack holds the options of the write-back executor.
type WriteBack struct {
	// Delivery is empty, review-request or direct-push.
	Delivery job.Delivery `json:"delivery,omitempty"`
	// Files are the config files of the unit that a write-back can edit,
	// relative to the directory of the code location. No file means the
	// default file of the tool. The step planner of the tool checks each file
	// again with its Editable rule.
	Files []string `json:"files,omitempty"`
}

// ReviewRequests holds the settings of pull request automation.
type ReviewRequests struct {
	// Enabled turns the automation on. It is off by default.
	Enabled bool `json:"enabled,omitempty"`
}

// Execution is the selector of the execution settings: where the steps and the
// time limits of the jobs of a unit come from. It holds no step and no revision.
type Execution struct {
	// Source is empty for the default of the tool, or job.SourceProfile. A write
	// accepts job.SourceDefault for the default too, and stores it as empty.
	Source job.ExecutionSource `json:"source,omitempty"`
	// Profile is the stable ID of the profile whose execution block the jobs
	// use. It is set for job.SourceProfile only. Each start reads the newest
	// revision of the profile.
	Profile string `json:"profile,omitempty"`
}

// NamespaceDefaults are the defaults above the unit: the runner pool and the apply
// timing. The default Git host connection belongs to the forge connections.
type NamespaceDefaults struct {
	// Namespace is the namespace that the defaults belong to. It is set on
	// the defaults that a store returns, and a write names it here.
	Namespace namespace.Name
	// Pool is the ID of the default runner pool for jobs, or empty.
	Pool string
	// ApplyTiming is the apply timing of the units, or empty.
	ApplyTiming ApplyTiming
	// ForbidTimingOverride makes ApplyTiming the timing of each unit, whatever the
	// record of the unit holds. It needs an ApplyTiming.
	ForbidTimingOverride bool
	// Version counts the writes of the defaults, from 1. It is 0 for a
	// namespace that never set them.
	Version int64
	// UpdatedAt is the time of the last write, or the zero time.
	UpdatedAt time.Time
}
