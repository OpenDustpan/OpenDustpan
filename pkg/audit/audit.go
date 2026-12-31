// Package audit is the tool-neutral audit log of OpenDustpan (ADR 41
// decision 13): append-only entries that record one action each, with a hash
// chain over the entries of each namespace. A reader lists the entries of a
// namespace newest first and checks the chain of a namespace.
//
// An entry records who acted (subject, identity provider subject, access
// token ID), what happened (action, object, version, value path), when it
// happened (UTC, Unix milliseconds), where it came from (source IP, user
// agent, channel) and how it ended (outcome, request ID). Kind tells a reveal
// (a person asked to see a secret value) apart from a tool operation (a tool
// needed secrets for its own work), so a reader never confuses the two.
//
// The chain covers a change or a deletion of an entry: each entry holds the
// SHA-256 of its own fields and of the previous entry of its namespace. It
// does not stop a person who can write to the database and compute the chain
// again. An anchor outside the database, retention, export to a SIEM and the
// full catalog of events are RFC 22.
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Kind names the kind of access that an entry records. Only the values below
// exist, so a reader never confuses a tool that needed secrets with a person
// who asked to see one, or with a person who used an override.
type Kind string

// Kinds known to the audit log.
const (
	// KindToolOperation records that a tool needed secrets for its own work,
	// for example a plan, an apply, an update or a read of remote state.
	KindToolOperation Kind = "tool-operation"
	// KindReveal records that a person asked to see a secret value, through
	// the console, a CLI or the API.
	KindReveal Kind = "reveal"
	// KindOverride records that a person used an override of ADR 44: a forced
	// write, a write without the lock, or an unfenced force-unlock.
	KindOverride Kind = "override"
	// KindChange records an action that changes something, for example a
	// principal or a group of the installation, or a delete of a unit (ADR 60,
	// decision 4).
	KindChange Kind = "change"
	// KindReadAccess records a read of the access-review export of an object
	// (ADR 52, decision 13): who read the authorization map, of which
	// object, as a snapshot or a history.
	KindReadAccess Kind = "read-access"
	// KindSecurity records a refusal that shows a fault or an attack: the
	// server stopped an access that crossed a boundary, for example a read of
	// a blob key of another namespace.
	KindSecurity Kind = "security"
	// KindAccess records that the server gave a caller access to a secret
	// or a credential through a profile, for example an open of a profile,
	// and each token that the issuer of a namespace signed for it.
	KindAccess Kind = "access"
	// KindAuditRead records a read or an export of the audit log: who read
	// the entries of which scope, and for which range.
	KindAuditRead Kind = "audit-read"
)

// ServerScope is the scope of the entries of actions that are not in a
// namespace, for example a change of a principal or a group (ADR 60,
// decision 7). It has its own sequence and chain. Its wire form starts with
// '@', which namespace names never contain, so it never equals a namespace.
const ServerScope = namespace.Name("@server")

// Channel names where the request came from, as the client declares it.
type Channel string

// Channels known to the audit log.
const (
	// ChannelAPI is a request from a tool CLI or another API client.
	ChannelAPI Channel = "api"
	// ChannelConsole is a request from the web console.
	ChannelConsole Channel = "console"
	// ChannelStartup is an entry of the start of an instance: the entry with
	// its settings that it writes at each start, and the entry of a schedule
	// whose interval the start changed (see ScheduleIntervalEntry).
	ChannelStartup Channel = "startup"
	// ChannelConfigFile is the entry of a reload of the configuration file
	// that changed a setting (ADR 63 decision 9).
	ChannelConfigFile Channel = "config-file"
	// ChannelAgent is a request of the built-in agent run.
	ChannelAgent Channel = "agent"
	// ChannelMCP is a request of an outside agent through the MCP endpoint
	// of the server.
	ChannelMCP Channel = "mcp"
	// ChannelMCPProxy is a request of an outside agent through the stdio
	// proxy of the command-line client, which forwards to the MCP endpoint.
	ChannelMCPProxy Channel = "mcp-proxy"
)

// Outcome names how the recorded action ended.
type Outcome string

// Outcomes known to the audit log.
const (
	// OutcomeSuccess records an action that happened.
	OutcomeSuccess Outcome = "success"
	// OutcomeFailure records an action that failed.
	OutcomeFailure Outcome = "failure"
	// OutcomeDenied records an action that the server refused.
	OutcomeDenied Outcome = "denied"
)

// MaxUserAgentLen caps the user agent that an entry keeps, in bytes. The
// HTTP adapters read the user agent of a request only through the
// requestfacts package, which escapes it once and cuts
// it to this length.
const MaxUserAgentLen = 512

// The values of Entry.PrincipalKind. They equal the kinds of a principal
// record.
const (
	PrincipalKindPerson   = "person"
	PrincipalKindService  = "service"
	PrincipalKindWorkload = "workload"
	PrincipalKindAgent    = "agent"
)

// MaxJobIDLen caps the job ID of an entry, in bytes.
const MaxJobIDLen = 128

// MaxAgentFieldLen caps each agent field of an entry, in bytes. A longer
// field refuses the write.
const MaxAgentFieldLen = 256

// MaxReasonLen caps the reason of an entry, in Unicode code points.
const MaxReasonLen = 500

// MaxFieldLen caps each text field of an entry that has no smaller limit, in
// bytes. It equals MaxChangeValueLen. The server reads at most 64 KiB of
// request line and headers, so a value from there never reaches the limit and
// a caller cannot suppress the entry of a refused request with a long path.
// The recorder of refused requests also cuts the subject to 255 bytes and the
// object to 512 bytes before the append.
//
// The limit bounds one field and not the memory of an entry: the changes of
// one entry can hold MaxChanges values of MaxChangeValueLen bytes each.
const MaxFieldLen = 1 << 20

// DefaultPageSize is the page size of a list that names none.
const DefaultPageSize = 50

// MaxPageSize caps the page size of a list.
const MaxPageSize = 200

// MaxObjectIDLen caps the object ID that a list filters on, in bytes. No
// stable ID of an object is longer.
const MaxObjectIDLen = 128

// MaxEntryObjectIDLen caps the object ID of an entry, in bytes. It is larger
// than MaxObjectIDLen, because the entry of a refusal can hold an object ID
// that the server only cut to a length and did not check against the form of an ID.
// The cap keeps the object ID below the size limit of an index row, so a long
// value is a clear refusal and never a driver error.
const MaxEntryObjectIDLen = 512

// CheckPageSize bounds the memory of a chain check: Check reads the chain
// oldest first in pages of this many entries, so a namespace with a large
// log never grows the check without a bound. The walk still visits every
// entry, one page at a time.
const CheckPageSize = 100

// ErrInvalidOrigin reports an agent origin that fails validation: a text
// field over MaxAgentFieldLen bytes, outside valid UTF-8, with a hidden
// character, or a partial origin that names agent details without the run
// or the session that identifies the call.
var ErrInvalidOrigin = errors.New("invalid audit agent origin")

// Sentinel errors returned by this package and by Store implementations.
var (
	// ErrInvalidEntry reports an entry that fails validation.
	ErrInvalidEntry = errors.New("invalid audit entry")
	// ErrNotFound reports that a namespace in a fence does not exist.
	ErrNotFound = errors.New("audit namespace not found")
	// ErrEntryNotFound reports that a scope holds no entry at a sequence.
	ErrEntryNotFound = errors.New("audit entry not found")
	// ErrInvalidReason reports a reason that is longer than MaxReasonLen code
	// points, that is not valid UTF-8, or that holds a control character, a
	// format character or a line or paragraph separator.
	ErrInvalidReason = errors.New("invalid reason")
	// ErrInvalidPage reports a Page that Normalized refuses.
	ErrInvalidPage = errors.New("invalid audit page")
	// ErrInvalidFilter reports an object ID that CheckObjectID refuses.
	ErrInvalidFilter = errors.New("invalid audit filter")
)

// ValidateReason reports whether reason can be the reason of an entry. An
// empty reason is valid. It returns ErrInvalidReason for a reason with more
// than MaxReasonLen Unicode code points, for bytes that are not valid UTF-8,
// and for a control or format character or a line or paragraph separator,
// which includes a line break and the bidirectional overrides.
func ValidateReason(reason string) error {
	if !utf8.ValidString(reason) {
		return fmt.Errorf("%w: not valid UTF-8", ErrInvalidReason)
	}

	if utf8.RuneCountInString(reason) > MaxReasonLen {
		return fmt.Errorf("%w: longer than %d characters", ErrInvalidReason, MaxReasonLen)
	}

	if ident.HasHidden(reason) {
		return fmt.Errorf("%w: holds a hidden character", ErrInvalidReason)
	}

	return nil
}

// Origin names the agent that acted for the subject of an entry, if any:
// AgentRun is the run ID of a call of the built-in agent, AgentSession is
// the MCP session ID of a call of an outside agent or the run ID of a call
// of the built-in agent, Tool names the tool of the call, ArgsDigest is the
// SHA-256 of its arguments, BreakGlass is true for a break-glass
// credential, SecretStage names the closed secret stage of the call, and
// DelegationID names the delegation under which the agent acted, and is
// empty when the step had no delegation.
// The fields are unexported: NewOrigin builds an Origin and checks its
// invariants, so no caller can store a partial or hostile block. An entry
// holds at most one Origin, as a pointer, so an ordinary entry without
// agent data stays small: nil names no agent and the hash writes no block.
type Origin struct {
	run          string
	session      string
	tool         string
	argsDigest   string
	breakGlass   bool
	secretStage  string
	delegationID string
}

// OriginArgs holds the fields of NewOrigin: the run and session that
// identify the call, the tool, the arguments digest, the break-glass flag,
// the secret stage and the delegation under which the agent acted.
type OriginArgs struct {
	Run          string
	Session      string
	Tool         string
	ArgsDigest   string
	BreakGlass   bool
	SecretStage  string
	DelegationID string
}

// NewOrigin returns the agent origin of an entry from args. All seven fields
// empty (and BreakGlass false) answers a nil origin and a nil error: the
// entry carries no agent data. A break-glass credential without a run or a
// session answers an origin with only the flag set, for the entry of a
// person who acted under break-glass. Any other origin without the run and
// the session is partial and is refused: the tool, the digest, the stage
// and the delegation describe a call, and without its identity they name
// nothing. Each text field holds at most MaxAgentFieldLen bytes of valid
// UTF-8 with no hidden character, so a joined value can never mimic another
// field outside the length-prefixed hash.
func NewOrigin(args OriginArgs) (*Origin, error) {
	if args.Run == "" && args.Session == "" && args.Tool == "" &&
		args.ArgsDigest == "" && !args.BreakGlass && args.SecretStage == "" && args.DelegationID == "" {
		var none *Origin

		return none, nil
	}

	if args.Run == "" && args.Session == "" && !args.BreakGlass {
		return nil, fmt.Errorf("%w: the tool, the arguments digest, the secret stage and the delegation"+
			" need the agent run or the agent session", ErrInvalidOrigin)
	}

	if err := checkOriginFields(args); err != nil {
		return nil, err
	}

	return &Origin{
		run:          args.Run,
		session:      args.Session,
		tool:         args.Tool,
		argsDigest:   args.ArgsDigest,
		breakGlass:   args.BreakGlass,
		secretStage:  args.SecretStage,
		delegationID: args.DelegationID,
	}, nil
}

// checkOriginFields proves that each text field of an agent origin holds at
// most MaxAgentFieldLen bytes of valid UTF-8 with no hidden character, so a
// joined value can never mimic another field outside the length-prefixed
// hash.
func checkOriginFields(args OriginArgs) error {
	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "agent run", value: args.Run},
		{name: "agent session", value: args.Session},
		{name: "tool", value: args.Tool},
		{name: "arguments digest", value: args.ArgsDigest},
		{name: "secret stage", value: args.SecretStage},
		{name: "delegation ID", value: args.DelegationID},
	} {
		switch {
		case len(field.value) > MaxAgentFieldLen:
			return fmt.Errorf("%w: %s longer than %d bytes", ErrInvalidOrigin, field.name, MaxAgentFieldLen)
		case !utf8.ValidString(field.value):
			return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidOrigin, field.name)
		case ident.HasHidden(field.value):
			return fmt.Errorf("%w: %s holds a hidden character", ErrInvalidOrigin, field.name)
		}
	}

	return nil
}

// Run answers the run ID of a call of the built-in agent, and empty for a
// call of an outside agent, which names its MCP session instead.
func (o *Origin) Run() string {
	if o == nil {
		return ""
	}

	return o.run
}

// Session answers the MCP session ID of a call of an outside agent, or the
// run ID of a call of the built-in agent.
func (o *Origin) Session() string {
	if o == nil {
		return ""
	}

	return o.session
}

// Tool answers the tool of the call, and empty for a job entry of an
// agent, which records only the run and the session.
func (o *Origin) Tool() string {
	if o == nil {
		return ""
	}

	return o.tool
}

// ArgsDigest answers the SHA-256 of the arguments of the call, and empty
// for a job entry of an agent.
func (o *Origin) ArgsDigest() string {
	if o == nil {
		return ""
	}

	return o.argsDigest
}

// BreakGlass reports whether a break-glass credential acted.
func (o *Origin) BreakGlass() bool {
	return o != nil && o.breakGlass
}

// SecretStage answers the closed secret stage of the call, and empty for a
// job entry of an agent.
func (o *Origin) SecretStage() string {
	if o == nil {
		return ""
	}

	return o.secretStage
}

// DelegationID answers the stable ID of the delegation under which the
// agent acted, and empty when the step had no delegation.
func (o *Origin) DelegationID() string {
	if o == nil {
		return ""
	}

	return o.delegationID
}

// Entry is one append-only record of an action in a namespace. Namespace and
// Sequence order the entries of one namespace: the first entry of a
// namespace has sequence 1. Subject names the principal that acted.
// IDPSubject names the subject at the identity provider and stays empty
// until an identity provider exists. TokenID names the stored access token
// that acted (ADR 53), and stays empty for a bootstrap admin token. Action is the tool-neutral action, for
// example "unit:decrypt". Object is a unit reference
// ("<tool>:<namespace>/<name>") or a namespace. Version and ValuePath name
// the state version and the value path of a state read and stay empty
// otherwise. ValueCount holds the count of secret values of a decrypt call
// and stays nil for every other entry. Changes holds the keys of the entry
// with their old and new values, for example the settings of a
// ChannelStartup or ChannelConfigFile entry (ADR 63), and stays nil for an
// entry without them. At is the time of the action in UTC. SourceIP is the
// client address (internal/clientip): the TCP peer, or the address that a
// trusted proxy forwarded. UserAgent is the client user agent, capped at
// MaxUserAgentLen bytes. Channel is where the request came from.
// RequestID is the X-Request-Id of the request. ObjectID is the stable ID of
// the object of the entry, for example a unit, a claim or a grant, so the
// history of one object can be found across a rename or a reuse of its name.
// It has at most MaxEntryObjectIDLen bytes, and it is empty when the ID is not
// known. PrevHash holds the
// hash of the previous entry of the namespace and is empty for the first
// entry. Hash holds the SHA-256 of this entry (see ComputeHash).
// FenceVersion is the failover version of the namespace when the store
// appended the entry, and 0 in ServerScope. The store sets it in the
// transaction of the append, and the hash covers it, so a verifier can see
// where a forced failover forked the chain of a namespace. Reason is the
// free text that a person gave for the action, for example for a force-unlock,
// or the text that the server gives, for example the pack that made a gate,
// at most MaxReasonLen Unicode code points with no control characters; it
// stays empty when the action had none. PrincipalKind is the kind of the
// principal record that acted: "person", "service", "workload" or "agent",
// and empty when the server cannot name the kind. JobID is the job whose
// token acted, and empty for every other credential. Origin names the agent
// that acted for the subject, if any, and is nil for an ordinary entry. The
// hash covers it in the agent/1 block, which stays out of the hash for a nil
// Origin, so an entry from before the block keeps its hash.
type Entry struct {
	At            time.Time
	Namespace     namespace.Name
	Subject       string
	IDPSubject    string
	TokenID       string
	Action        string
	Object        string
	Version       string
	ValuePath     string
	ValueCount    *int64
	Changes       []Change
	SourceIP      string
	UserAgent     string
	Channel       Channel
	Kind          Kind
	Outcome       Outcome
	RequestID     string
	ObjectID      string
	PrevHash      string
	Hash          string
	Sequence      int64
	FenceVersion  int64
	PrincipalKind string
	JobID         string
	Reason        string
	Origin        *Origin

	label *subjectLabel
}

// subjectLabel is the short name and the namespace of a subject that is a
// service principal of a namespace. It is nil for each other subject.
type subjectLabel struct {
	name string
	home namespace.Name
}

// WithSubjectName returns e with the short name and the namespace of a subject
// that is a service principal of a namespace. The subject of such a principal
// holds only its ID. A store calls it in the transaction of the append with
// the values of the principal row, and for each entry that it reads. It
// ignores the values that a caller of the append set.
func (e Entry) WithSubjectName(name string, ns namespace.Name) Entry {
	e.label = nil
	if name != "" || ns != "" {
		e.label = &subjectLabel{name: name, home: ns}
	}

	return e
}

// SubjectName returns the short name that the subject had at the time of the
// action, or an empty text for a subject that is not a service principal of a
// namespace. It is a label for people: Subject is the reference.
func (e Entry) SubjectName() string {
	if e.label == nil {
		return ""
	}

	return e.label.name
}

// SubjectNamespace returns the namespace of SubjectName, by its name at the
// time of the action.
func (e Entry) SubjectNamespace() namespace.Name {
	if e.label == nil {
		return ""
	}

	return e.label.home
}

// AtMs returns the time of the entry in Unix milliseconds, as stored.
func (e Entry) AtMs() int64 {
	return e.At.UnixMilli()
}

// Validate reports whether the entry holds usable values. It does not check
// Sequence, PrevHash or Hash: the store assigns them on append.
func (e Entry) Validate() error {
	if err := e.validateLengths(); err != nil {
		return err
	}

	if err := e.validateWho(); err != nil {
		return err
	}

	if err := e.validateWhat(); err != nil {
		return err
	}

	return e.validateHow()
}

// HasAgentBlock reports whether the entry carries agent data: its Origin
// is not nil. Only then does the hash hold the agent/1 block.
func (e Entry) HasAgentBlock() bool {
	return e.Origin != nil
}

// validateLengths checks the byte limit of each text field that has no
// smaller limit of its own.
func (e Entry) validateLengths() error {
	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "namespace", value: e.Namespace.String()},
		{name: "subject", value: e.Subject},
		{name: "identity provider subject", value: e.IDPSubject},
		{name: "token ID", value: e.TokenID},
		{name: "action", value: e.Action},
		{name: "object", value: e.Object},
		{name: "object ID", value: e.ObjectID},
		{name: "version", value: e.Version},
		{name: "value path", value: e.ValuePath},
		{name: "source IP address", value: e.SourceIP},
		{name: "request ID", value: e.RequestID},
	} {
		if len(field.value) > MaxFieldLen {
			return fmt.Errorf("%w: %s longer than %d bytes", ErrInvalidEntry, field.name, MaxFieldLen)
		}
	}

	return nil
}

// validateWho checks the namespace, subject and time of the entry.
func (e Entry) validateWho() error {
	switch {
	case e.Namespace.String() == "":
		return fmt.Errorf("%w: missing namespace", ErrInvalidEntry)
	case e.Subject == "":
		return fmt.Errorf("%w: missing subject", ErrInvalidEntry)
	case e.At.IsZero():
		return fmt.Errorf("%w: missing time", ErrInvalidEntry)
	default:
		return nil
	}
}

// validateWhat checks the action, object, object ID and user agent of the entry.
func (e Entry) validateWhat() error {
	switch {
	case e.Action == "":
		return fmt.Errorf("%w: missing action", ErrInvalidEntry)
	case e.Object == "":
		return fmt.Errorf("%w: missing object", ErrInvalidEntry)
	case ident.HasHidden(e.Object):
		// Defense in depth: the adapters parse and clean the reference before
		// they build an entry. This check stays so that no caller can store a
		// reference that looks different from its bytes.
		return fmt.Errorf("%w: object holds a hidden character", ErrInvalidEntry)
	case ident.HasHidden(e.ObjectID):
		return fmt.Errorf("%w: object ID holds a hidden character", ErrInvalidEntry)
	case len(e.ObjectID) > MaxEntryObjectIDLen:
		return fmt.Errorf("%w: object ID longer than %d bytes", ErrInvalidEntry, MaxEntryObjectIDLen)
	case len(e.UserAgent) > MaxUserAgentLen:
		return fmt.Errorf("%w: user agent longer than %d bytes", ErrInvalidEntry, MaxUserAgentLen)
	case !utf8.ValidString(e.UserAgent) || ident.HasHidden(e.UserAgent):
		// Defense in depth: the adapters make the user agent in the
		// requestfacts package, which escapes these values. This check stays
		// so that a caller that skips that package cannot store a user agent
		// that looks different from its bytes. It does not rely on that
		// package.
		return fmt.Errorf("%w: user agent holds a hidden character or invalid UTF-8", ErrInvalidEntry)
	default:
		if err := ValidateReason(e.Reason); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidEntry, err)
		}

		return e.validatePrincipal()
	}
}

// validatePrincipal checks the principal kind and the job ID of the entry.
func (e Entry) validatePrincipal() error {
	switch e.PrincipalKind {
	case "", PrincipalKindPerson, PrincipalKindService, PrincipalKindWorkload, PrincipalKindAgent:
	default:
		return fmt.Errorf("%w: unknown principal kind %q", ErrInvalidEntry, e.PrincipalKind)
	}

	if len(e.JobID) > MaxJobIDLen {
		return fmt.Errorf("%w: job ID longer than %d bytes", ErrInvalidEntry, MaxJobIDLen)
	}

	return nil
}

// validateAgent checks the agent origin of the entry. NewOrigin checks the
// same invariants at construction; this check stays so that a new caller
// cannot skip it.
func (e Entry) validateAgent() error {
	if e.Origin == nil {
		return nil
	}

	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "agent run", value: e.Origin.run},
		{name: "agent session", value: e.Origin.session},
		{name: "tool", value: e.Origin.tool},
		{name: "arguments digest", value: e.Origin.argsDigest},
		{name: "secret stage", value: e.Origin.secretStage},
		{name: "delegation ID", value: e.Origin.delegationID},
	} {
		switch {
		case len(field.value) > MaxAgentFieldLen:
			return fmt.Errorf("%w: %s longer than %d bytes", ErrInvalidEntry, field.name, MaxAgentFieldLen)
		case !utf8.ValidString(field.value):
			return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidEntry, field.name)
		case ident.HasHidden(field.value):
			return fmt.Errorf("%w: %s holds a hidden character", ErrInvalidEntry, field.name)
		}
	}

	if e.Origin.run == "" && e.Origin.session == "" && !e.Origin.breakGlass {
		return fmt.Errorf("%w: the tool, the arguments digest, the secret stage and the delegation"+
			" need the agent run or the agent session", ErrInvalidEntry)
	}

	return nil
}

// knownKind reports whether k is one of the kinds of this package.
func knownKind(k Kind) bool {
	switch k {
	case KindToolOperation, KindReveal, KindOverride, KindChange, KindReadAccess, KindSecurity, KindAccess,
		KindAuditRead:
		return true
	default:
		return false
	}
}

// validateHow checks the channel, kind, outcome and changes of the entry.
func (e Entry) validateHow() error {
	if err := validateChanges(e.Changes); err != nil {
		return err
	}

	if err := validateStepChanges(e.Changes); err != nil {
		return err
	}

	switch {
	case !knownChannel(e.Channel):
		return fmt.Errorf("%w: unknown channel %q", ErrInvalidEntry, e.Channel)
	case !knownKind(e.Kind):
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidEntry, e.Kind)
	case e.Outcome != OutcomeSuccess && e.Outcome != OutcomeFailure && e.Outcome != OutcomeDenied:
		return fmt.Errorf("%w: unknown outcome %q", ErrInvalidEntry, e.Outcome)
	default:
		return e.validateAgent()
	}
}

// validateStepChanges checks the values after the general change checks.
func validateStepChanges(changes []Change) error {
	for _, c := range changes {
		switch c.Key {
		case "callReason":
			// Defense in depth: do not rely on the planned Toolset and
			// adapter checks. A caller can write directly to the store.
			if c.Old != nil || ValidateReason(c.New) != nil {
				return fmt.Errorf("%w: invalid callReason change", ErrInvalidEntry)
			}
		case "stepEntry":
			// Defense in depth: the planned reserved-key check and unique
			// index do not establish the canonical form of a sequence.
			seq, err := strconv.ParseInt(c.New, 10, 64)
			if c.Old != nil || err != nil || seq < 1 || strconv.FormatInt(seq, 10) != c.New {
				return fmt.Errorf("%w: invalid stepEntry change", ErrInvalidEntry)
			}
		default:
			continue
		}
	}

	return nil
}

// knownChannel reports whether c is one of the channels of this package.
func knownChannel(c Channel) bool {
	switch c {
	case ChannelAPI, ChannelConsole, ChannelStartup, ChannelConfigFile, ChannelAgent, ChannelMCP, ChannelMCPProxy:
		return true
	default:
		return false
	}
}

// NormalizeChannel maps a client-declared channel value to a Channel.
// Unknown values are ChannelAPI: a client that declares nothing usable is an
// API client.
func NormalizeChannel(raw string) Channel {
	if Channel(strings.ToLower(strings.TrimSpace(raw))) == ChannelConsole {
		return ChannelConsole
	}

	return ChannelAPI
}

// hashLengthEnd ends the decimal byte length of each field in the hash
// encoding. It is a fixed part of the documented encoding, not a magic
// number.
const hashLengthEnd = ':'

// hashNoCount stands for a value count that is not set. It cannot start a
// field, because every field starts with a decimal digit.
const hashNoCount = '-'

// agentBlockVersion names the version of the agent block in the hash. The
// block writes this text length-prefixed, then the seven fields in a fixed
// order, when the entry carries agent data.
const agentBlockVersion = "agent/1"

// ComputeHash returns the hex-encoded SHA-256 over the fixed encoding of the
// fields of e and prevHash. The encoding writes each field as its byte
// length in decimal, a colon, and its bytes, with nothing between fields,
// in this order: namespace, sequence, subject, identity provider subject,
// token ID, action, object, version, value path, time (Unix milliseconds),
// source IP, user agent, channel, kind, outcome, request ID, previous hash,
// value count, object ID, changes (the canonical JSON of EncodeChanges, empty
// when e has no changes), fence version, principal kind, subject name, subject
// namespace, job ID and reason.
// Numeric fields use decimal text. The reason stays last. No tag shipped an
// audit entry, so an entry from an earlier build does not keep its hash.
// A value count that is not set writes one "-" in place of the field, so no
// count and the count 0 ("1:0") differ. No field is optional: a field that e
// does not set writes "0:". The length prefix makes the encoding injective:
// two different lists of field values never give the same bytes, whatever
// bytes a field holds. The hash takes no key: any installation can compute
// it again from the stored fields. When the entry carries agent data (see
// HasAgentBlock), the encoding appends the agent block: the length-prefixed
// text agent/1, then agent run, agent session, tool, arguments digest,
// break-glass as "true" or "false", secret stage and delegation ID, each
// length-prefixed,
// with an empty value when it is not set. Inside the block no field is
// optional. An entry with no agent data hashes exactly as before the block
// existed.
func ComputeHash(e Entry, prevHash string) string {
	return hashWithChanges(e, prevHash, EncodeChanges(e.Changes))
}

// ComputeStoredHash answers the hash of a stored entry: the encoding of
// ComputeHash with changesText, the changes text as the store holds it,
// in place of the encoding of e.Changes. The chain check uses it, so a
// changed text breaks the hash, also when it decodes to the same changes or
// does not decode at all.
func ComputeStoredHash(e Entry, prevHash, changesText string) string {
	return hashWithChanges(e, prevHash, changesText)
}

// hashWithChanges answers the hash of e and prevHash with changesText as
// the value of the field changes.
func hashWithChanges(e Entry, prevHash, changesText string) string {
	var sb strings.Builder

	write := func(s string) {
		sb.WriteString(strconv.Itoa(len(s)))
		sb.WriteByte(hashLengthEnd)
		sb.WriteString(s)
	}

	write(e.Namespace.String())
	write(strconv.FormatInt(e.Sequence, 10))
	write(e.Subject)
	write(e.IDPSubject)
	write(e.TokenID)
	write(e.Action)
	write(e.Object)
	write(e.Version)
	write(e.ValuePath)
	write(strconv.FormatInt(e.AtMs(), 10))
	write(e.SourceIP)
	write(e.UserAgent)
	write(string(e.Channel))
	write(string(e.Kind))
	write(string(e.Outcome))
	write(e.RequestID)
	write(prevHash)

	if e.ValueCount == nil {
		sb.WriteByte(hashNoCount)
	} else {
		write(strconv.FormatInt(*e.ValueCount, 10))
	}

	write(e.ObjectID)
	write(changesText)
	write(strconv.FormatInt(e.FenceVersion, 10))
	write(e.PrincipalKind)
	write(e.SubjectName())
	write(e.SubjectNamespace().String())
	write(e.JobID)
	write(e.Reason)

	if e.HasAgentBlock() {
		write(agentBlockVersion)
		write(e.Origin.run)
		write(e.Origin.session)
		write(e.Origin.tool)
		write(e.Origin.argsDigest)
		write(strconv.FormatBool(e.Origin.breakGlass))
		write(e.Origin.secretStage)
		write(e.Origin.delegationID)
	}

	sum := sha256.Sum256([]byte(sb.String()))

	return hex.EncodeToString(sum[:])
}

// Page selects one page of a list, newest first. Before is the sequence that
// the page starts below, and 0 starts at the newest entry. Size is the
// number of entries, and 0 reads DefaultPageSize.
type Page struct {
	Size   int
	Before int64
}

// Normalized returns the page with the default size, or ErrInvalidPage for
// a negative Before, a negative Size or a Size above MaxPageSize.
func (p Page) Normalized() (Page, error) {
	// Defense in depth: the HTTP handler validates the size and the token
	// too; this check stays so that a new caller of the port cannot skip it.
	if p.Before < 0 {
		return Page{}, fmt.Errorf("%w: before is below 0", ErrInvalidPage)
	}

	if p.Size < 0 || p.Size > MaxPageSize {
		return Page{}, fmt.Errorf("%w: size is not from 0 to %d", ErrInvalidPage, MaxPageSize)
	}

	out := p
	if out.Size == 0 {
		out.Size = DefaultPageSize
	}

	return out, nil
}

// CheckObjectID returns nil when id has the form of a stable object ID: 1 to
// MaxObjectIDLen ASCII letters, digits, '-', '_' and '.', and not '-' or '.'
// first. Else it returns ErrInvalidFilter. It does not tell whether the
// object exists.
func CheckObjectID(id string) error {
	if err := ident.Check(id, MaxObjectIDLen); err != nil {
		return fmt.Errorf("%w: objectID %w", ErrInvalidFilter, err)
	}

	return nil
}

// Listing is one page of an audit list: the entries newest first, and More,
// true when entries exist below the last one.
type Listing struct {
	Entries []Entry
	More    bool
}

// CheckResult reports the chain check of a namespace. Valid is true when
// every chained entry matches its stored hash and links to its
// predecessor. When Valid is false, BadSequence holds the sequence of the
// first entry that does not match: a changed field, a broken link or a gap
// after a deleted entry. Checked counts the entries the check read.
// Unchained counts the entries without a hash: the chain was off when they
// were appended. The check cannot prove such an entry
// unchanged.
type CheckResult struct {
	Checked     int64
	BadSequence int64
	Unchained   int64
	Valid       bool
}

// Store is the persistence port for audit entries. Append reads the last
// hash of the namespace and writes the entry in one transaction with the
// fence check, so the appends of one namespace form one sequence. List
// answers one page newest first. Check walks the chain oldest first and
// reports the first entry that does not match. No port updates or deletes
// an entry.
type Store interface {
	// Append writes e in the namespace of fence and returns the stored
	// entry with its sequence, previous hash and hash. It returns
	// ErrInvalidEntry if e fails validation, has a reserved stepEntry change
	// or names another namespace,
	// namespace.ErrNotFound if the fence names a missing namespace, and
	// namespace.ErrFenced if the fence carries a stale failover version.
	Append(ctx context.Context, fence namespace.Fence, e Entry) (Entry, error)
	// List answers one page of the entries of ns, newest first. A
	// namespace with no entries reads as an empty listing. ns can be
	// ServerScope. It returns ErrInvalidPage for a page that Normalized
	// refuses.
	List(ctx context.Context, ns namespace.Name, page Page) (Listing, error)
	// Check walks the chain of ns oldest first in pages of CheckPageSize
	// entries and reports the first entry that does not match. A namespace
	// with no entries checks as valid. ns can be ServerScope.
	Check(ctx context.Context, ns namespace.Name) (CheckResult, error)
}

// EntryReader reads one entry of a scope without a count and an offset, for
// the check of signed checkpoints and for the audit API route that reads one
// entry by its scope and sequence. The SQL stores implement it next to
// Store.
type EntryReader interface {
	// EntryAt answers the entry of scope ns at sequence seq. It returns
	// ErrEntryNotFound when ns holds no entry at seq. ns can be ServerScope.
	EntryAt(ctx context.Context, ns namespace.Name, seq int64) (Entry, error)
	// LastEntry answers the entry with the highest sequence of scope, and
	// false when the scope holds none. It is the same method as
	// ChainStore.LastEntry.
	LastEntry(ctx context.Context, scope namespace.Name) (Entry, bool, error)
}

// ObjectLister reads the entries of one object of a scope. It is a port of its
// own, so a store that cannot find the entries of one object still meets
// Store. The SQL stores implement it next to Store.
type ObjectLister interface {
	// ListObject answers one page of the entries of ns whose ObjectID is
	// objectID, newest first. An object with no entries reads as an empty
	// listing. ns can be ServerScope. It returns ErrInvalidPage for a page
	// that Normalized refuses, and ErrInvalidFilter for an objectID that
	// CheckObjectID refuses.
	ListObject(ctx context.Context, ns namespace.Name, objectID string, page Page) (Listing, error)
}

// ServerStore appends the entries of ServerScope. It is a port of its own,
// so a store that keeps only namespace entries still meets Store. List and
// Check of Store read the scope.
type ServerStore interface {
	// AppendServer writes e in ServerScope and returns the stored entry with
	// its sequence, previous hash and hash. The scope has no fence: it
	// describes the installation. The appends of the scope form one
	// sequence, also when they run at the same time. It returns
	// ErrInvalidEntry if e fails validation, has a reserved stepEntry change
	// or names another scope.
	AppendServer(ctx context.Context, e Entry) (Entry, error)
}

// MaxBatchEntries is the largest number of entries that one MultiAppender
// call accepts. The store holds the lock of the scope (the namespace row, the
// server lock or the write lock of the database) while it writes the whole
// batch, so a small limit keeps that lock short. The only caller writes two
// entries: a tool entry and its reveal entry. 16 leaves room for later
// callers and still bounds the lock time.
const MaxBatchEntries = 16

// MultiAppender writes entries in input order in one transaction. It returns
// the stored entries with consecutive sequence numbers in one scope. On any
// error it writes and returns no entries. An invalid entry, a reserved
// stepEntry change, a different scope, an empty batch or a batch of more than
// MaxBatchEntries entries gives ErrInvalidEntry.
type MultiAppender interface {
	// AppendAll checks fence in the transaction. A missing namespace gives
	// namespace.ErrNotFound and a stale version gives namespace.ErrFenced.
	AppendAll(ctx context.Context, fence namespace.Fence, entries []Entry) ([]Entry, error)
	// AppendServerAll writes only entries of ServerScope.
	AppendServerAll(ctx context.Context, entries []Entry) ([]Entry, error)
}

// Conditional is the entry and the decision for a conditional append: the
// append writes Entry only when Differs returns true for the newest entry of
// the same action in the same scope.
type Conditional struct {
	Entry   Entry
	Differs func(newest Entry, found bool) bool
}

// ConditionalAppender appends an entry only when the newest entry of the same
// action in the same scope differs. It reads and appends in one transaction
// under the audit lock of the scope.
//
// AppendIfNewestDiffers reads the newest entry in the scope of fence whose
// action is e.Action, calls differs with that entry and whether it was found,
// and appends e only when differs returns true. It returns the stored entry
// and true when it appended, or a zero Entry and false when it did not. It
// returns ErrInvalidEntry if e fails validation, differs is nil, or e names
// another namespace than fence, namespace.ErrNotFound if the fence names a
// missing namespace, and namespace.ErrFenced if the fence carries a stale
// failover version.
type ConditionalAppender interface {
	AppendIfNewestDiffers(
		ctx context.Context,
		fence namespace.Fence,
		e Entry,
		differs func(newest Entry, found bool) bool,
	) (Entry, bool, error)
}

// NamespaceRecorder writes a namespace and its audit entry in one transaction,
// in the audit scope of the namespace. A failed append rolls the write back.
// The port is in pkg/audit, not pkg/namespace, because pkg/audit imports
// pkg/namespace and the other direction is an import cycle.
type NamespaceRecorder interface {
	// CreateNamespaceRecording persists ns and appends rec in the audit scope
	// of the new namespace in the same transaction. It returns
	// namespace.ErrAlreadyExists when the name is taken. A failed conditional
	// append rolls the whole transaction back.
	CreateNamespaceRecording(ctx context.Context, ns namespace.Namespace, rec Conditional) error
	// SetOverridesRecording replaces the override switches of the namespace
	// called name with ov and appends e in the same transaction. The store adds
	// OverrideChanges to the changes of e, with the old values that it reads in
	// that transaction. A write that changes no switch appends no entry. It
	// returns ErrInvalidEntry if e fails validation or names another namespace
	// than fence, namespace.ErrFenced if fence is stale or names another
	// namespace than name, and namespace.ErrNotFound if the namespace does not
	// exist. On every error nothing changes. The port of a namespace has no
	// other write of the switches, so no caller can change them without an entry.
	SetOverridesRecording(
		ctx context.Context, name namespace.Name, ov namespace.Overrides, fence namespace.Fence, e Entry,
	) error
}

// Keys of the changes of an entry of the override switches.
const (
	// ChangeAllowForcedWrites is the key of the forced-write switch.
	ChangeAllowForcedWrites = "allowForcedWrites"
	// ChangeAllowUnlockedWrites is the key of the unlocked-write switch.
	ChangeAllowUnlockedWrites = "allowUnlockedWrites"
)

// OverrideChanges returns the changes of an entry that records a write of the
// override switches: each switch with its value before and after the write.
// It returns both switches, also when only one changes, so that the entry
// shows the full state that the write leaves.
func OverrideChanges(from, to namespace.Overrides) []Change {
	change := func(key string, before, after bool) Change {
		old := strconv.FormatBool(before)

		return Change{Key: key, Old: &old, New: strconv.FormatBool(after), Layer: "", TakesEffect: ""}
	}

	return []Change{
		change(ChangeAllowForcedWrites, from.Forced, to.Forced),
		change(ChangeAllowUnlockedWrites, from.Unlocked, to.Unlocked),
	}
}
