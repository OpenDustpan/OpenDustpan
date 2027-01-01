package jobstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepoutput"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
)

// The JSON body of a stored job. The domain types carry no JSON names, and a
// stored body must not change when a domain field moves, so each part of the
// body is a type of this package. The columns of the row hold the state, the
// wait reason, the current phase, the key and the version. The body holds
// the other fields.

type unitBody struct {
	Tool      string `json:"tool"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UnitID    string `json:"unitID"`
}

type locationBody struct {
	Connection string `json:"connection"`
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	Directory  string `json:"directory"`
	Revision   string `json:"revision"`
}

type outputBody struct {
	StandardOutput bool   `json:"standardOutput,omitempty"`
	Kind           string `json:"kind"`
	Path           string `json:"path,omitempty"`
	// Args is empty for an output with a path.
	Args []string `json:"args,omitempty"`
}

func (o *outputBody) UnmarshalJSON(data []byte) error {
	if err := stepoutput.CheckJSON(data); err != nil {
		return fmt.Errorf("job output: %w", err)
	}
	type wire outputBody
	if err := json.Unmarshal(data, (*wire)(o)); err != nil {
		return fmt.Errorf("job output: %w", err)
	}
	return nil
}

func (o *outputBody) output() (job.Output, error) {
	var invalid job.Output
	switch {
	case o.StandardOutput:
		if o.Path == "" && o.Args == nil && o.Kind == string(job.OutputPlanDisplay) {
			return job.StandardOutput(), nil
		}
	case o.Args != nil:
		if len(o.Args) > 0 && o.Path == "" && o.Kind == string(job.OutputPlanDisplay) {
			return job.ProgramOutput(o.Args), nil
		}
	case job.ValidOutputPath(o.Path):
		return job.FileOutput(job.OutputKind(o.Kind), o.Path), nil
	default:
	}
	return invalid, fmt.Errorf("%w: output source", errBodyValue)
}

type stepBody struct {
	Name             string            `json:"name"`
	Role             string            `json:"role"`
	Phase            string            `json:"phase"`
	Args             []string          `json:"args"`
	Env              map[string]string `json:"env"`
	Dir              string            `json:"dir"`
	TimeoutNanos     int64             `json:"timeoutNanos"`
	AllowFailure     bool              `json:"allowFailure"`
	ChangesResources bool              `json:"changesResources"`
	Outputs          []outputBody      `json:"outputs"`
}

type editBody struct {
	Path string            `json:"path"`
	Keys map[string][]byte `json:"keys"`
}

type fileSetBody struct {
	Digest       string            `json:"digest"`
	ManifestSize int64             `json:"manifestSize"`
	TarSize      int64             `json:"tarSize"`
	Limits       fileSetLimitsBody `json:"limits"`
}

type fileSetLimitsBody struct {
	Manifest int64 `json:"manifest"`
	Tar      int64 `json:"tar"`
	Content  int64 `json:"content"`
	File     int64 `json:"file"`
	Entries  int   `json:"entries"`
}

type specBody struct {
	FileSet        *fileSetBody `json:"fileSet,omitempty"`
	Variables      []string     `json:"variables,omitempty"`
	Unit           unitBody     `json:"unit"`
	Operation      string       `json:"operation"`
	Purpose        string       `json:"purpose"`
	Executor       string       `json:"executor"`
	Location       locationBody `json:"location"`
	LocationSource string       `json:"locationSource,omitempty"`
	Steps          []stepBody   `json:"steps"`
	Pool           string       `json:"pool"`
	// Profiles is absent from a body of a job with no attached profile.
	Profiles []profilePinBody `json:"profiles,omitempty"`
	Edits    []editBody       `json:"edits"`
	Delivery string           `json:"delivery"`
	// Defaulted is absent from a body that an older server wrote and from a
	// job whose request gave every value, and both decode to no list.
	Defaulted    []string `json:"defaulted,omitempty"`
	RefProtected bool     `json:"refProtected,omitempty"`
	// RevisionSource is absent from a body of a job with no commit.
	RevisionSource string `json:"revisionSource,omitempty"`
	// RequiredLabels is absent from a body of a job that requires no label.
	RequiredLabels map[string]string `json:"requiredLabels,omitempty"`
	// Execution is absent from a body of a job whose steps and time limits are
	// the defaults of the tool.
	Execution *executionBody `json:"execution,omitempty"`
}

// executionBody is the stored form of job.Execution.
type executionBody struct {
	Steps          originBody       `json:"steps"`
	TimeoutNanos   map[string]int64 `json:"timeoutNanos,omitempty"`
	TimeoutsOrigin originBody       `json:"timeoutsOrigin"`
}

// originBody is the stored form of job.Origin.
type originBody struct {
	Source    string `json:"source"`
	ProfileID string `json:"profileID,omitempty"`
	Revision  int    `json:"revision,omitempty"`
	Digest    string `json:"digest,omitempty"`
}

type logBody struct {
	ID         string    `json:"id"`
	ItemKey    string    `json:"itemKey"`
	Version    int       `json:"version"`
	Chunks     int       `json:"chunks"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	CreatedAt  time.Time `json:"createdAt"`
	ClosedAt   time.Time `json:"closedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	RedactedAt time.Time `json:"redactedAt"`
	ReplacedBy string    `json:"replacedBy"`
	Matches    int       `json:"matches"`
	Replaces   string    `json:"replaces,omitempty"`
}

type stepRecordBody struct {
	Name       string    `json:"name"`
	Token      int64     `json:"token"`
	ExitCode   int       `json:"exitCode"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	Log        *logBody  `json:"log"`
	Earlier    []logBody `json:"earlier,omitempty"`
	// CleanupMode is how the launcher ended the processes of the step. A step
	// with no mode writes no key.
	CleanupMode string `json:"cleanupMode,omitempty"`
	// RunAs is the user and the group that the step ran as. A step with none
	// writes no key.
	RunAs *runAsBody `json:"runAs,omitempty"`
}

// proxyLogBody is the stored form of job.ProxyLog.
type proxyLogBody struct {
	Token       int64     `json:"token"`
	Owner       string    `json:"owner"`
	Session     string    `json:"session"`
	RulesDigest string    `json:"rulesDigest"`
	OpenedAt    time.Time `json:"openedAt"`
	EndedAt     time.Time `json:"endedAt"`
	EndedPhase  bool      `json:"endedPhase,omitempty"`
	Allowed     int64     `json:"allowed"`
	Refused     int64     `json:"refused"`
	Log         *logBody  `json:"log"`
	// Mark is absent from a log with no end mark.
	Mark *proxyMarkBody `json:"mark,omitempty"`
}

// proxyMarkBody is the stored form of job.ProxyLogMark.
type proxyMarkBody struct {
	Batches int   `json:"batches"`
	Missing int64 `json:"missing"`
}

// runAsBody is the stored form of job.RunAs.
type runAsBody struct {
	UID uint32 `json:"uid"`
	GID uint32 `json:"gid"`
}

type planPartBody struct {
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Secret bool   `json:"secret"`
	// StoredSize and StoredMD5 are those of the sealed bytes in the blob store.
	StoredSize int64  `json:"storedSize"`
	StoredMD5  string `json:"storedMd5"`
}

type planBody struct {
	ID           string         `json:"id"`
	ItemKey      string         `json:"itemKey"`
	StateVersion string         `json:"stateVersion"`
	Parts        []planPartBody `json:"parts"`
	CreatedAt    time.Time      `json:"createdAt"`
	ExpiresAt    time.Time      `json:"expiresAt"`
	RedactedAt   time.Time      `json:"redactedAt"`
	// ReservePhase, ReserveOperation and ReserveToken name the phase and the
	// claim that recorded a reserve. Only the claim that made the reserve
	// fills it. A filled plan keeps no binding.
	ReservePhase     int    `json:"reservePhase"`
	ReserveOperation string `json:"reserveOperation"`
	ReserveToken     int64  `json:"reserveToken"`
}

type gateBody struct {
	Type         string   `json:"type"`
	Name         string   `json:"name"`
	Approvals    int      `json:"approvals"`
	Groups       []string `json:"groups"`
	GroupIDs     []string `json:"groupIds"`
	Users        []string `json:"users"`
	UserIDs      []string `json:"userIds"`
	MachineIDs   []string `json:"machineIds"`
	HumansOnly   bool     `json:"humansOnly,omitempty"`
	UnitOwners   bool     `json:"unitOwners"`
	Scope        string   `json:"scope"`
	AllowSelf    bool     `json:"allowSelf"`
	TimeoutNanos int64    `json:"timeoutNanos"`
	BindPlan     bool     `json:"bindPlan"`
	// FreshAuth is null for none and the count of seconds otherwise. A missing
	// key and a count that no rule allows fail the decode.
	FreshAuth storedWindow `json:"freshAuth"`
}

// storedWindow is the window of a gate in the body. It tells a null value from
// a missing key, so that a damaged row never loses its window in silence.
type storedWindow struct {
	present bool
	seconds *int
}

// MarshalJSON writes the seconds, or null for none.
func (w storedWindow) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(w.seconds)
	if err != nil {
		return nil, fmt.Errorf("encode the window of a gate: %w", err)
	}

	return b, nil
}

// UnmarshalJSON reads the seconds or null. The decoder does not call it for a
// missing key.
func (w *storedWindow) UnmarshalJSON(data []byte) error {
	w.present = true

	if err := json.Unmarshal(data, &w.seconds); err != nil {
		return fmt.Errorf("decode the window of a gate: %w", err)
	}

	return nil
}

type bindingBody struct {
	Plan          string `json:"plan"`
	DisplaySHA256 string `json:"displaySha256"`
	ApplySHA256   string `json:"applySha256"`
	StateVersion  string `json:"stateVersion"`
}

// decisionBody is the stored form of job.PlanDecision.
type decisionBody struct {
	Record string      `json:"record"`
	Result string      `json:"result"`
	Plan   bindingBody `json:"plan"`
	At     time.Time   `json:"at"`
	Start  *startBody  `json:"start,omitempty"`
}

// startBody is the stored form of job.PlanStart.
type startBody struct {
	Decision    string    `json:"decision"`
	Subject     string    `json:"subject"`
	PrincipalID string    `json:"principalID"`
	At          time.Time `json:"at"`
}

type approvalBody struct {
	Gate    string       `json:"gate"`
	For     []string     `json:"for"`
	Subject string       `json:"subject"`
	Agent   string       `json:"agent"`
	Verdict string       `json:"verdict"`
	Comment string       `json:"comment"`
	Plan    *bindingBody `json:"plan"`
	At      time.Time    `json:"at"`
	Auth    string       `json:"auth"`
	AuthAt  time.Time    `json:"authAt"`
	// Credential and MachineID say who approved: a person in a session, or
	// the machine with this stable ID.
	Credential string `json:"credential"`
	MachineID  string `json:"machineID"`
}

type refusalBody struct {
	Runner           string    `json:"runner"`
	Reason           string    `json:"reason"`
	At               time.Time `json:"at"`
	OthersFirstUntil time.Time `json:"othersFirstUntil"`
}

type phaseBody struct {
	Kind      string           `json:"kind"`
	Operation string           `json:"operation"`
	Claims    int              `json:"claims"`
	Waits     int              `json:"waits"`
	HeldToken int64            `json:"heldToken"`
	Refusals  []refusalBody    `json:"refusals"`
	Executor  string           `json:"executor"`
	Steps     []stepRecordBody `json:"steps"`
	// ProxyLogs is absent from the body of a phase with no job proxy.
	ProxyLogs    []proxyLogBody `json:"proxyLogs,omitempty"`
	StateVersion string         `json:"stateVersion"`
	Plan         *planBody      `json:"plan"`
	Gates        []gateBody     `json:"gates"`
	Approvals    []approvalBody `json:"approvals"`
	Decision     *decisionBody  `json:"decision,omitempty"`
	StartedAt    time.Time      `json:"startedAt"`
	FinishedAt   time.Time      `json:"finishedAt"`
	ReportedAt   time.Time      `json:"reportedAt,omitzero"`
	// EarlierAttempts is absent from a phase that no replan ran again.
	EarlierAttempts []phaseAttemptBody `json:"earlierAttempts,omitempty"`
}

// phaseAttemptBody is the stored form of job.PhaseAttempt.
type phaseAttemptBody struct {
	Claims       int       `json:"claims"`
	Steps        int       `json:"steps"`
	Executor     string    `json:"executor"`
	StateVersion string    `json:"stateVersion"`
	Plan         string    `json:"plan"`
	Reason       string    `json:"reason"`
	StartedAt    time.Time `json:"startedAt"`
	FinishedAt   time.Time `json:"finishedAt"`
	ReplacedAt   time.Time `json:"replacedAt"`
}

type deliveryBody struct {
	Delivery      string    `json:"delivery"`
	Commit        string    `json:"commit"`
	Branch        string    `json:"branch"`
	ReviewRequest string    `json:"reviewRequest"`
	MergedAt      time.Time `json:"mergedAt"`
	DeliveredAt   time.Time `json:"deliveredAt"`
}

type intentBody struct {
	Branch  string `json:"branch"`
	Changes string `json:"changes"`
}

type cleanupBody struct {
	State  string    `json:"state"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

type verificationNoteBody struct {
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

type noPushBody struct {
	Cause string    `json:"cause"`
	Token int64     `json:"token"`
	At    time.Time `json:"at"`
}

type stateVersionBody struct {
	Unit      unitBody  `json:"unit"`
	VersionID string    `json:"versionID"`
	Commit    string    `json:"commit"`
	Job       string    `json:"job"`
	At        time.Time `json:"at"`
	Final     bool      `json:"final"`
}

type breakGlassBody struct {
	Reason string `json:"reason"`
	Freeze string `json:"freeze"`
}

type triggerBody struct {
	ID    string `json:"id"`
	Saver string `json:"saver"`
}

// jobBody is the part of a job that no column holds.
type jobBody struct {
	Spec             specBody              `json:"spec"`
	Reason           string                `json:"reason"`
	WaitsFor         string                `json:"waitsFor,omitempty"`
	Phases           []phaseBody           `json:"phases"`
	StartedBy        string                `json:"startedBy"`
	StartedByID      string                `json:"startedByID,omitempty"`
	StartedWith      string                `json:"startedWith,omitempty"`
	Source           string                `json:"source"`
	Agent            string                `json:"agent"`
	AgentMode        string                `json:"agentMode"`
	BreakGlass       *breakGlassBody       `json:"breakGlass"`
	Trigger          *triggerBody          `json:"trigger,omitempty"`
	Intent           *intentBody           `json:"intent,omitempty"`
	NoPush           *noPushBody           `json:"noPush,omitempty"`
	Delivery         *deliveryBody         `json:"delivery"`
	Cleanup          *cleanupBody          `json:"cleanup,omitempty"`
	Closed           *stateVersionBody     `json:"closed"`
	Verification     string                `json:"verification"`
	VerificationNote *verificationNoteBody `json:"verificationNote,omitempty"`
	RequestHash      string                `json:"requestHash"`
	// Restored is absent from a body of a job that no restore rolled back.
	Restored *restoreMarkBody `json:"restored,omitempty"`
}

type restoreMarkBody struct {
	Restore string    `json:"restore"`
	At      time.Time `json:"at"`
	State   string    `json:"state"`
	// Live is absent for a job with no change in the data before the restore.
	Live *liveJobBody `json:"live,omitempty"`
}

// liveJobBody is the stored form of a job.LiveJob. The state is empty for a
// record that did not decode.
type liveJobBody struct {
	State  string `json:"state"`
	Step   string `json:"step"`
	Branch string `json:"branch,omitempty"`
}

func encodeUnit(o identity.Object) unitBody {
	return unitBody{Tool: o.Tool(), Namespace: o.Namespace().String(), Name: o.UnitName(), UnitID: o.UnitID()}
}

func decodeUnit(b unitBody) (identity.Object, error) {
	ns, err := namespace.ParseName(b.Namespace)
	if err != nil {
		return identity.Object{}, fmt.Errorf("unit namespace: %w", err)
	}

	o, err := identity.UnitObject(b.Tool, ns, b.Name)
	if err != nil {
		return identity.Object{}, fmt.Errorf("unit object: %w", err)
	}

	// An empty ID is allowed: the reference has no stable ID then. Any other
	// value must be in the stable ID format, so that a stored row cannot put
	// a hidden rune or free text into an audit reason.
	if b.UnitID != "" && !ident.ValidSlug(b.UnitID, maxUnitIDLength) {
		return identity.Object{}, fmt.Errorf("unit ID: %w", errBodyUnit)
	}

	return o.WithUnitID(b.UnitID), nil
}

func encodeFileSet(files *job.FileSet) *fileSetBody {
	if files == nil {
		return nil
	}

	return &fileSetBody{
		Digest: files.Digest, ManifestSize: files.ManifestSize, TarSize: files.TarSize,
		Limits: fileSetLimitsBody(files.Limits),
	}
}

func decodeFileSet(files *fileSetBody) *job.FileSet {
	if files == nil {
		return nil
	}

	return &job.FileSet{
		Digest: files.Digest, ManifestSize: files.ManifestSize, TarSize: files.TarSize,
		Limits: job.FileSetLimits(files.Limits),
	}
}

func encodeSpec(s *job.Spec) specBody {
	files, names := s.RunInputs()
	out := specBody{
		FileSet: encodeFileSet(files), Variables: names,
		Unit:           encodeUnit(s.Unit),
		Operation:      string(s.Operation),
		Purpose:        string(s.Purpose),
		Executor:       string(s.Executor),
		Location:       locationBody(s.Location),
		LocationSource: string(s.LocationSource),
		Steps:          nil,
		Pool:           s.Pool,
		Profiles: encodePins(
			s.Profiles,
		),
		Edits:          nil,
		Delivery:       string(s.Delivery),
		Defaulted:      slices.Clone(s.Defaulted),
		RefProtected:   s.RefProtected,
		RevisionSource: string(s.RevisionSource()),
		RequiredLabels: s.RequiredLabels(),
		Execution:      encodeExecution(s.Execution()),
	}

	for i := range s.Steps {
		st := &s.Steps[i]
		sb := stepBody{
			Name: st.Name, Role: string(st.Role), Phase: string(st.Phase), Args: st.Args, Env: st.Env, Dir: st.Dir,
			TimeoutNanos: int64(st.Timeout), AllowFailure: st.AllowFailure, ChangesResources: st.ChangesResources,
			Outputs: nil,
		}

		for _, o := range st.Outputs {
			sb.Outputs = append(
				sb.Outputs,
				outputBody{Kind: string(o.Kind), Path: o.Path(), Args: o.Args(), StandardOutput: o.FromStep()},
			)
		}

		out.Steps = append(out.Steps, sb)
	}

	for _, e := range s.Edits {
		out.Edits = append(out.Edits, editBody{Path: e.Path, Keys: e.Keys})
	}

	return out
}

// encodeExecution returns the stored form of e, or nil for the defaults of the tool.
func encodeExecution(e job.Execution) *executionBody {
	if e.StepsOrigin() == job.DefaultOrigin() && e.TimeoutsOrigin() == job.DefaultOrigin() {
		return nil
	}

	out := &executionBody{
		Steps: encodeOrigin(e.StepsOrigin()), TimeoutNanos: nil, TimeoutsOrigin: encodeOrigin(e.TimeoutsOrigin()),
	}

	for phase, d := range e.Timeouts() {
		if out.TimeoutNanos == nil {
			out.TimeoutNanos = map[string]int64{}
		}

		out.TimeoutNanos[string(phase)] = int64(d)
	}

	return out
}

func encodeOrigin(o job.Origin) originBody {
	return originBody{Source: string(o.Source), ProfileID: o.ProfileID, Revision: o.Revision, Digest: o.Digest}
}

func decodeOrigin(b originBody) job.Origin {
	return job.Origin{
		Source: job.ExecutionSource(b.Source), ProfileID: b.ProfileID, Revision: b.Revision, Digest: b.Digest,
	}
}

// decodeExecution returns the evidence of b. A stored row is untrusted, so it passes the
// checks of a new one.
//
// Defense in depth: job.NewExecution checked the evidence when the job started. This check
// stays so that a row that a restore or another version wrote cannot give a job a time
// limit or an origin that no start makes.
func decodeExecution(b *executionBody) (job.Execution, error) {
	if b == nil {
		return job.Execution{}, nil
	}

	timeouts := make(map[job.PhaseKind]time.Duration, len(b.TimeoutNanos))
	for phase, n := range b.TimeoutNanos {
		timeouts[job.PhaseKind(phase)] = time.Duration(n)
	}

	e, err := job.NewExecution(decodeOrigin(b.Steps), timeouts, decodeOrigin(b.TimeoutsOrigin))
	if err != nil {
		return job.Execution{}, fmt.Errorf("%w: %w: execution", errBodyValue, ErrDamaged)
	}

	return e, nil
}

func decodeSpec(b *specBody) (job.Spec, error) {
	unit, err := decodeUnit(b.Unit)
	if err != nil {
		return job.Spec{}, fmt.Errorf("%w: %w", errBodyUnit, err)
	}

	out := job.Spec{
		Unit: unit, Operation: job.Operation(b.Operation), Purpose: job.Purpose(b.Purpose),
		Executor: job.ExecutorKind(b.Executor),
		Location: job.Location(b.Location), LocationSource: job.LocationSource(b.LocationSource), Steps: nil,
		Pool: b.Pool, Profiles: nil, Edits: nil, Delivery: job.Delivery(b.Delivery),
		Defaulted:    slices.Clone(b.Defaulted),
		RefProtected: b.RefProtected,
	}

	// A stored row is untrusted, so the labels pass the checks of a new spec.
	// The error names the field only, never the value.
	//
	// Defense in depth: the spec was checked when the job started. This check
	// stays so that a row that a restore or another version wrote cannot give
	// a claim labels that no start allows.
	out, err = out.WithRequiredLabels(b.RequiredLabels)
	if err != nil {
		return job.Spec{}, fmt.Errorf("%w: required labels", errBodyValue)
	}

	if out.Profiles, err = decodePins(unit, b.Profiles); err != nil {
		return job.Spec{}, err
	}

	// Defense in depth: the service sets the source of the commit. This check
	// stays so that a row that a restore or another version wrote cannot give a
	// source to a commit that is not a full commit ID.
	out, err = out.WithRevisionSource(job.RevisionSource(b.RevisionSource))
	if err != nil {
		return job.Spec{}, fmt.Errorf("%w: the source of the commit", errBodyValue)
	}

	e, err := decodeExecution(b.Execution)
	if err != nil {
		return job.Spec{}, err
	}

	out = out.WithExecution(e)

	for i := range b.Steps {
		sb := &b.Steps[i]
		st := job.Step{
			Name: sb.Name, Role: job.StepRole(sb.Role), Phase: job.PhaseKind(sb.Phase), Args: sb.Args, Env: sb.Env,
			Dir: sb.Dir, Timeout: time.Duration(sb.TimeoutNanos), AllowFailure: sb.AllowFailure,
			ChangesResources: sb.ChangesResources, Outputs: nil,
		}

		for _, o := range sb.Outputs {
			output, outputErr := o.output()
			if outputErr != nil {
				return job.Spec{}, outputErr
			}
			st.Outputs = append(st.Outputs, output)
		}

		out.Steps = append(out.Steps, st)
	}

	// Defense in depth: a restored job must meet the same display rules as a new job.
	if err := out.CheckDisplay(); err != nil {
		return job.Spec{}, fmt.Errorf("%w: preview output", errBodyValue)
	}
	for _, e := range b.Edits {
		out.Edits = append(out.Edits, job.FileEdit{Path: e.Path, Keys: e.Keys})
	}

	// Defense in depth: a restored spec must pass the same input checks as a new job.
	out, err = out.WithRunInputs(decodeFileSet(b.FileSet), b.Variables)
	if err != nil {
		return job.Spec{}, fmt.Errorf("%w: %w: run inputs", errBodyValue, ErrDamaged)
	}

	return out, nil
}

func encodeLog(l *job.LogRef) *logBody {
	if l == nil {
		return nil
	}

	return &logBody{
		ID: l.ID, ItemKey: string(l.ItemKey), Version: l.Version, Chunks: l.Chunks, SHA256: l.SHA256, Size: l.Size,
		CreatedAt: l.CreatedAt, ClosedAt: l.ClosedAt, ExpiresAt: l.ExpiresAt, RedactedAt: l.RedactedAt,
		ReplacedBy: l.ReplacedBy, Matches: l.Matches, Replaces: l.Replaces,
	}
}

func decodeLog(b *logBody) *job.LogRef {
	if b == nil {
		return nil
	}

	return &job.LogRef{
		ID: b.ID, ItemKey: secret.ItemKeyID(b.ItemKey), Version: b.Version, Chunks: b.Chunks, SHA256: b.SHA256,
		Size: b.Size, CreatedAt: b.CreatedAt, ClosedAt: b.ClosedAt, ExpiresAt: b.ExpiresAt,
		RedactedAt: b.RedactedAt, ReplacedBy: b.ReplacedBy, Matches: b.Matches, Replaces: b.Replaces,
	}
}

func encodeProxyLogs(in []job.ProxyLog) []proxyLogBody {
	// Keep a nil slice for a phase with no proxy log, so that the decoded job
	// equals the original.
	if len(in) == 0 {
		return nil
	}

	out := make([]proxyLogBody, 0, len(in))

	for i := range in {
		l := &in[i]
		out = append(out, proxyLogBody{
			Token:       l.Token,
			Owner:       l.Owner,
			Session:     l.Session,
			RulesDigest: l.RulesDigest,
			OpenedAt:    l.OpenedAt,
			EndedAt:     l.EndedAt,
			EndedPhase:  l.EndedPhase,
			Allowed:     l.Counts.Allowed,
			Refused:     l.Counts.Refused,
			Log:         encodeLog(l.Log),
			Mark:        (*proxyMarkBody)(l.Mark),
		})
	}

	return out
}

func decodeProxyLogs(in []proxyLogBody) []job.ProxyLog {
	if len(in) == 0 {
		return nil
	}

	out := make([]job.ProxyLog, 0, len(in))

	for i := range in {
		b := &in[i]
		out = append(out, job.ProxyLog{
			Token:       b.Token,
			Owner:       b.Owner,
			Session:     b.Session,
			RulesDigest: b.RulesDigest,
			OpenedAt:    b.OpenedAt,
			EndedAt:     b.EndedAt,
			EndedPhase:  b.EndedPhase,
			Counts:      proxyrecord.RecordCounts{Allowed: b.Allowed, Refused: b.Refused},
			Log:         decodeLog(b.Log),
			Mark:        (*job.ProxyLogMark)(b.Mark),
		})
	}

	return out
}

func encodePlan(p *job.PlanRef) *planBody {
	if p == nil {
		return nil
	}

	out := &planBody{
		ID: p.ID, ItemKey: string(p.ItemKey), StateVersion: p.StateVersion, Parts: nil, CreatedAt: p.CreatedAt,
		ExpiresAt: p.ExpiresAt, RedactedAt: p.RedactedAt,
		ReservePhase: 0, ReserveOperation: "", ReserveToken: 0,
	}

	for _, part := range p.Parts {
		out.Parts = append(out.Parts, planPartBody{
			Kind: string(part.Kind), Size: part.Size, SHA256: part.SHA256, Secret: part.Secret,
			StoredSize: part.StoredSize, StoredMD5: part.StoredMD5,
		})
	}

	return out
}

// encodeReservePlan returns the body of a reserve: the plan fields, and the
// phase, the operation and the token of the claim that made the reserve.
func encodeReservePlan(p *job.PlanRef, pc job.PhaseClaim) *planBody {
	out := encodePlan(p)
	out.ReservePhase, out.ReserveOperation, out.ReserveToken = pc.Phase, string(pc.Claim.Operation), pc.Claim.Token

	return out
}

func decodePlan(b *planBody) *job.PlanRef {
	if b == nil {
		return nil
	}

	out := &job.PlanRef{
		ID: b.ID, ItemKey: secret.ItemKeyID(b.ItemKey), StateVersion: b.StateVersion, Parts: nil,
		CreatedAt: b.CreatedAt, ExpiresAt: b.ExpiresAt, RedactedAt: b.RedactedAt,
	}

	for _, part := range b.Parts {
		out.Parts = append(out.Parts, job.PlanPart{
			Kind: job.OutputKind(part.Kind), Size: part.Size, SHA256: part.SHA256, Secret: part.Secret,
			StoredSize: part.StoredSize, StoredMD5: part.StoredMD5,
		})
	}

	return out
}

func encodeBinding(p *job.PlanBinding) *bindingBody {
	if p == nil {
		return nil
	}

	b := bindingBody(*p)

	return &b
}

func decodeBinding(b *bindingBody) *job.PlanBinding {
	if b == nil {
		return nil
	}

	p := job.PlanBinding(*b)

	return &p
}

func encodeDecision(d *job.PlanDecision) *decisionBody {
	if d == nil {
		return nil
	}

	out := &decisionBody{
		Record: string(d.Record), Result: string(d.Result), Plan: bindingBody(d.Plan), At: d.At, Start: nil,
	}
	if s := d.Start; s != nil {
		out.Start = &startBody{
			Decision: string(s.Decision), Subject: s.Subject, PrincipalID: s.PrincipalID, At: s.At,
		}
	}

	return out
}

func decodeDecision(b *decisionBody) *job.PlanDecision {
	if b == nil {
		return nil
	}

	out := &job.PlanDecision{
		Record: gate.RecordID(b.Record), Result: gate.Result(b.Result), Plan: job.PlanBinding(b.Plan), At: b.At,
		Start: nil,
	}
	if s := b.Start; s != nil {
		out.Start = &job.PlanStart{
			Decision: gate.RecordID(s.Decision), Subject: s.Subject, PrincipalID: s.PrincipalID, At: s.At,
		}
	}

	return out
}

func encodePhase(p *job.Phase) phaseBody {
	out := phaseBody{
		Kind: string(
			p.Kind,
		),
		Operation:    p.Operation,
		Claims:       p.Claims,
		Waits:        p.Waits,
		HeldToken:    p.HeldToken,
		Refusals:     nil,
		Executor:     p.Executor,
		Steps:        nil,
		ProxyLogs:    encodeProxyLogs(p.ProxyLogs),
		StateVersion: p.StateVersion,
		Plan:         encodePlan(p.Plan),
		Gates:        nil,
		Approvals:    nil,
		Decision:     encodeDecision(p.Decision),
		StartedAt:    p.StartedAt,
		FinishedAt:   p.FinishedAt,
		ReportedAt:   p.ReportedAt,

		EarlierAttempts: nil,
	}

	for i := range p.Earlier {
		out.EarlierAttempts = append(out.EarlierAttempts, phaseAttemptBody(p.Earlier[i]))
	}

	for _, r := range p.Refusals {
		out.Refusals = append(out.Refusals, refusalBody{
			Runner: r.Runner, Reason: string(r.Reason), At: r.At, OthersFirstUntil: r.OthersFirstUntil,
		})
	}

	for i := range p.Steps {
		s := &p.Steps[i]
		// Keep a nil slice when there is no earlier version, so that the decoded job equals the original.
		var earlier []logBody
		if len(s.Earlier) > 0 {
			earlier = make([]logBody, 0, len(s.Earlier))
		}
		for e := range s.Earlier {
			earlier = append(earlier, *encodeLog(&s.Earlier[e]))
		}

		out.Steps = append(out.Steps, stepRecordBody{
			Name: s.Name, Token: s.Token, ExitCode: s.ExitCode, StartedAt: s.StartedAt, FinishedAt: s.FinishedAt,
			Log: encodeLog(s.Log), Earlier: earlier, CleanupMode: string(s.CleanupMode), RunAs: encodeRunAs(s.RunAs),
		})
	}

	for i := range p.Gates {
		g := &p.Gates[i]
		out.Gates = append(out.Gates, gateBody{
			Type: string(g.Type), Name: g.Name, Approvals: g.Approvals, Groups: g.Groups, GroupIDs: g.GroupIDs,
			Users: g.Users, UserIDs: g.UserIDs, UnitOwners: g.UnitOwners, Scope: g.Scope.Key(),
			AllowSelf: g.AllowSelf, TimeoutNanos: int64(g.Timeout), BindPlan: g.BindPlan,
			FreshAuth: encodeWindow(g.FreshAuth), MachineIDs: g.MachineIDs, HumansOnly: g.HumansOnly,
		})
	}

	for i := range p.Approvals {
		a := &p.Approvals[i]
		out.Approvals = append(out.Approvals, approvalBody{
			Gate: string(a.Gate), For: a.For, Subject: a.Subject, Agent: a.Agent, Verdict: string(a.Verdict),
			Comment: a.Comment, Plan: encodeBinding(a.Plan), At: a.At, Auth: string(a.Auth), AuthAt: a.AuthAt,
			Credential: string(a.Credential), MachineID: a.MachineID,
		})
	}

	return out
}

// encodeWindow returns the stored form of the window f.
func encodeWindow(f gate.FreshAuth) storedWindow {
	if !f.Set {
		return storedWindow{present: true, seconds: nil}
	}

	return storedWindow{present: true, seconds: &f.Seconds}
}

// storedGateWindow returns the window of the stored form, and false for a
// missing key and for a count that no rule allows.
func storedGateWindow(w storedWindow) (gate.FreshAuth, bool) {
	if !w.present || w.seconds == nil {
		return gate.NoFreshAuth(), w.present
	}

	window, err := gate.ParseFreshAuth(*w.seconds)

	return window, err == nil
}

// storedGateScope checks the scope against the requirement and the job.
// The scope key carries the name of a unit but omits its stable ID. A unit
// scope gets the ID from the job only after its tool and name match.
func storedGateScope(g *gateBody, unit identity.Object) (gate.Scope, bool) {
	if g.Scope == "" {
		return gate.Scope{}, !g.UnitOwners
	}

	scope, err := gate.ParseScopeKey(g.Scope)
	if err != nil || !scope.HoldsApprovalDefault() || scope.Namespace() != unit.Namespace() ||
		g.Name != string(gate.ScopedDefaultRequirement(scope)) {
		return gate.Scope{}, false
	}

	if scope.Level() != gate.LevelUnit {
		return scope, true
	}

	ref, ok := scope.Unit()
	if !ok || ref.Tool() != unit.Tool() || ref.UnitName() != unit.UnitName() {
		return gate.Scope{}, false
	}

	scope, err = scope.WithUnitID(unit.UnitID())

	return scope, err == nil
}

// wholeAttempts reports whether the totals of the earlier attempts of b can be true:
// they never go down, and never pass the totals of the phase. A client uses Steps as
// a position in the step records.
func wholeAttempts(b *phaseBody) bool {
	claims, steps := 0, 0

	for i := range b.EarlierAttempts {
		a := &b.EarlierAttempts[i]
		// Only a replan writes an attempt: on a plan phase, with its time.
		if b.Kind != string(job.PhasePlan) || a.ReplacedAt.IsZero() || a.Claims < claims || a.Steps < steps {
			return false
		}

		claims, steps = a.Claims, a.Steps
	}

	return claims <= b.Claims && steps <= len(b.Steps)
}

// decodeAttempts returns the earlier attempts of a stored phase, when their totals can
// be true.
func decodeAttempts(b *phaseBody) ([]job.PhaseAttempt, error) {
	if !wholeAttempts(b) {
		return nil, fmt.Errorf("%w: %w: the counts of an earlier attempt", errBodyValue, ErrDamaged)
	}

	var out []job.PhaseAttempt

	for i := range b.EarlierAttempts {
		out = append(out, job.PhaseAttempt(b.EarlierAttempts[i]))
	}

	return out, nil
}

// decodeRefusals returns the refusals of a stored phase. The API shows the reason, so a
// row holds only a known one.
func decodeRefusals(bodies []refusalBody) ([]job.Refusal, error) {
	var out []job.Refusal

	for _, r := range bodies {
		reason := job.ReleaseReason(r.Reason)
		if !reason.Counts() {
			return nil, fmt.Errorf("%w: %w: refusal reason", errBodyValue, ErrDamaged)
		}

		out = append(out, job.Refusal{
			Runner: r.Runner, Reason: reason, At: r.At, OthersFirstUntil: r.OthersFirstUntil,
		})
	}

	return out, nil
}

func decodePhase(b *phaseBody, unit identity.Object) (job.Phase, error) {
	out := job.Phase{
		Kind: job.PhaseKind(b.Kind), Operation: b.Operation, Claims: b.Claims, Executor: b.Executor, Steps: nil,
		ProxyLogs:    decodeProxyLogs(b.ProxyLogs),
		StateVersion: b.StateVersion, Plan: decodePlan(b.Plan), Gates: nil, Approvals: nil, StartedAt: b.StartedAt,
		Decision:   decodeDecision(b.Decision),
		FinishedAt: b.FinishedAt,
		ReportedAt: b.ReportedAt,
		Refusals:   nil,
		Waits:      b.Waits,
		HeldToken:  b.HeldToken,
		Earlier:    nil,
	}

	var err error

	if out.Earlier, err = decodeAttempts(b); err != nil {
		return job.Phase{}, err
	}

	if out.Refusals, err = decodeRefusals(b.Refusals); err != nil {
		return job.Phase{}, err
	}

	// The error does not wrap job.ErrInvalid, because the request is not at
	// fault.
	if err = job.CheckStoredProxyLogs(&out); err != nil {
		return job.Phase{}, fmt.Errorf("%w: %w: proxy log", errBodyValue, ErrDamaged)
	}

	for i := range b.Steps {
		s := &b.Steps[i]
		// Keep a nil slice when there is no earlier version, so that the decoded job equals the original.
		var earlier []job.LogRef
		if len(s.Earlier) > 0 {
			earlier = make([]job.LogRef, 0, len(s.Earlier))
		}
		for e := range s.Earlier {
			earlier = append(earlier, *decodeLog(&s.Earlier[e]))
		}

		out.Steps = append(out.Steps, job.StepRecord{
			Name: s.Name, Token: s.Token, ExitCode: s.ExitCode, StartedAt: s.StartedAt, FinishedAt: s.FinishedAt,
			Log:         decodeLog(s.Log),
			Earlier:     earlier,
			CleanupMode: job.CleanupMode(s.CleanupMode),
			RunAs:       decodeRunAs(s.RunAs),
		})
	}

	for i := range b.Gates {
		g, err := decodeStoredGate(&b.Gates[i], unit)
		if err != nil {
			return job.Phase{}, err
		}

		out.Gates = append(out.Gates, g)
	}

	for i := range b.Approvals {
		a := &b.Approvals[i]
		out.Approvals = append(out.Approvals, job.Approval{
			Gate: job.GateType(a.Gate), For: a.For, Subject: a.Subject, Agent: a.Agent, Verdict: job.Verdict(a.Verdict),
			Comment: a.Comment, Plan: decodeBinding(a.Plan), At: a.At, Auth: job.ConfirmAuth(a.Auth),
			AuthAt: a.AuthAt, Credential: identity.Credential(a.Credential), MachineID: a.MachineID,
		})
	}

	return out, nil
}

// decodeStoredGate checks the scope and fresh step window before restoring a gate.
func decodeStoredGate(g *gateBody, unit identity.Object) (job.Gate, error) {
	scope, ok := storedGateScope(g, unit)
	if !ok {
		return job.Gate{}, fmt.Errorf("%w: %w: gate scope", errBodyValue, ErrDamaged)
	}

	window, ok := storedGateWindow(g.FreshAuth)
	if !ok {
		return job.Gate{}, fmt.Errorf("%w: %w: gate window", errBodyValue, ErrDamaged)
	}

	return job.Gate{
		Type: job.GateType(g.Type), Name: g.Name, Approvals: g.Approvals, Groups: g.Groups, GroupIDs: g.GroupIDs,
		AllowSelf: g.AllowSelf, Timeout: time.Duration(g.TimeoutNanos), BindPlan: g.BindPlan,
		Users:      g.Users,
		UserIDs:    g.UserIDs,
		MachineIDs: g.MachineIDs, HumansOnly: g.HumansOnly,
		UnitOwners: g.UnitOwners,
		Scope:      scope,
		FreshAuth:  window,
	}, nil
}

func encodeStateVersion(v *job.StateVersion) *stateVersionBody {
	if v == nil {
		return nil
	}

	return &stateVersionBody{
		Unit: encodeUnit(v.Unit), VersionID: v.VersionID, Commit: v.Commit, Job: string(v.Job), At: v.At,
		Final: v.Final,
	}
}

func decodeStateVersion(b *stateVersionBody) (*job.StateVersion, error) {
	if b == nil {
		return nil, nil //nolint:nilnil // No closing version is not an error.
	}

	unit, err := decodeUnit(b.Unit)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBodyUnit, err)
	}

	return &job.StateVersion{
		Unit: unit, VersionID: b.VersionID, Commit: b.Commit, Job: job.ID(b.Job), At: b.At, Final: b.Final,
	}, nil
}

// encodeRestoreMark sets the mark of a restore on b from j. It refuses a mark
// that no restore writes.
func encodeRestoreMark(b *jobBody, j *job.Job) error {
	m := j.Restored
	if m == nil {
		return nil
	}

	if err := m.Validate(); err != nil {
		return fmt.Errorf("encode job %s: %w", j.ID, err)
	}

	b.Restored = &restoreMarkBody{Restore: m.Restore, At: m.At, State: string(m.State), Live: nil}
	if m.Live != nil {
		b.Restored.Live = &liveJobBody{State: string(m.Live.State), Step: m.Live.Step, Branch: m.Live.Branch}
	}

	return nil
}

func encodeVerificationNote(n *job.VerificationNote) *verificationNoteBody {
	if n == nil {
		return nil
	}

	return &verificationNoteBody{Rule: string(n.Rule), Reason: n.Reason}
}

// encodePhases returns the stored form of the phases of j, and job.ErrInvalid
// for a phase that decodePhase would refuse.
func encodePhases(j *job.Job) ([]phaseBody, error) {
	var out []phaseBody

	for i := range j.Phases {
		// Defense in depth: the open and the append check the values, and
		// decodePhase checks them again. Never write a proxy log that does not
		// decode.
		if err := job.CheckStoredProxyLogs(&j.Phases[i]); err != nil {
			return nil, fmt.Errorf("encode job %s: %w", j.ID, err)
		}

		phase := encodePhase(&j.Phases[i])
		if err := checkStoredGates(phase.Gates, &j.Phases[i], j.Spec.Unit); err != nil {
			return nil, fmt.Errorf("encode job %s: %w", j.ID, err)
		}

		out = append(out, phase)
	}

	return out, nil
}

// encodeBody returns the JSON body of j.
func encodeBody(j *job.Job) (string, error) {
	// Defense in depth: the start checks the pins too, and decodePins checks
	// them again. This check stays so that no writer stores a job that no read
	// accepts.
	if err := job.CheckProfilePins(j.Spec.Unit, j.Spec.Profiles); err != nil {
		return "", fmt.Errorf("encode job %s: %w", j.ID, err)
	}

	// Defense in depth: a direct store caller cannot persist an invalid display.
	if err := j.Spec.CheckDisplay(); err != nil {
		return "", fmt.Errorf("job output: %w", err)
	}
	b := jobBody{
		Spec:        encodeSpec(&j.Spec),
		Reason:      j.Reason,
		WaitsFor:    j.WaitsFor,
		Phases:      nil,
		StartedBy:   j.StartedBy,
		StartedByID: j.StartedByID,
		StartedWith: string(j.StartedWith),
		Source:      string(j.Source),
		Agent:       j.Agent,
		AgentMode:   string(j.AgentMode),
		BreakGlass:  nil,
		Trigger:     nil,
		Intent:      nil, NoPush: nil,
		Delivery:         nil,
		Cleanup:          nil,
		Closed:           encodeStateVersion(j.Closed),
		Verification:     string(j.Verification),
		VerificationNote: encodeVerificationNote(j.VerificationNote),
		RequestHash:      j.RequestHash,
		Restored:         nil,
	}

	err := encodeRestoreMark(&b, j)
	if err != nil {
		return "", err
	}

	if b.Phases, err = encodePhases(j); err != nil {
		return "", err
	}

	fillOptionalBody(j, &b)

	// Defense in depth: the decode checks each stored body again. This check
	// stays so that a write of an unknown value fails at the write and never
	// stores a row that cannot decode.
	if err = checkWrite(&b); err != nil {
		return "", fmt.Errorf("encode job %s: %w", j.ID, err)
	}

	raw, err := json.Marshal(b)
	if err != nil {
		return "", fmt.Errorf("encode job %s: %w", j.ID, err)
	}

	return string(raw), nil
}

// fillOptionalBody sets the optional fields of b from j.
func fillOptionalBody(j *job.Job, b *jobBody) {
	if j.BreakGlass != nil {
		bg := breakGlassBody(*j.BreakGlass)
		b.BreakGlass = &bg
	}

	if j.Trigger != nil {
		b.Trigger = &triggerBody{ID: j.Trigger.ID, Saver: j.Trigger.Saver}
	}

	if d := j.Delivery; d != nil {
		b.Delivery = &deliveryBody{
			Delivery: string(d.Delivery), Commit: d.Commit, Branch: d.Branch, ReviewRequest: d.ReviewRequest,
			MergedAt: d.MergedAt, DeliveredAt: d.DeliveredAt,
		}
	}

	if j.Intent != nil {
		in := intentBody(*j.Intent)
		b.Intent = &in
	}

	if n := j.NoPush; n != nil {
		b.NoPush = &noPushBody{Cause: string(n.Cause), Token: n.Token, At: n.At}
	}

	if c := j.Cleanup; c != nil {
		b.Cleanup = &cleanupBody{State: string(c.State), Reason: c.Reason, At: c.At}
	}
}

// checkWrite returns an error that wraps job.ErrInvalid for a body that the decode
// refuses for its enum values or its earlier attempts.
func checkWrite(b *jobBody) error {
	for i := range b.Phases {
		if !wholeAttempts(&b.Phases[i]) {
			return fmt.Errorf("%w: earlier attempts of phase %d", job.ErrInvalid, i)
		}
	}

	return checkEnums(b, job.ErrInvalid)
}

// checkStoredGates returns an error that wraps job.ErrInvalid for a gate of phase that a
// stored job of unit cannot hold. stored holds the encoded gates of phase, in the
// same order.
func checkStoredGates(stored []gateBody, phase *job.Phase, unit identity.Object) error {
	for k := range stored {
		// Defense in depth: a restore can bypass the writer, so decodePhase
		// checks again. Never write a gate whose scope would change on reload.
		scope, ok := storedGateScope(&stored[k], unit)
		if !ok || scope != phase.Gates[k].Scope {
			return fmt.Errorf("%w: gate scope", job.ErrInvalid)
		}

		// Defense in depth: the decode refuses a window that no rule allows.
		// Never write one, so that a stored job always decodes.
		if _, ok := storedGateWindow(stored[k].FreshAuth); !ok {
			return fmt.Errorf("%w: gate window", job.ErrInvalid)
		}
	}

	return nil
}

// checkEnums returns an error that wraps sentinel for a source kind, an
// agent mode, a verification result, a starter ID or a runner of a refusal in b that
// this server never writes.
// The error names the field and never the value. The decode wraps ErrDamaged,
// because a stored row is untrusted: a restore or another version may have
// written it. The encode wraps job.ErrInvalid, because there the value comes
// from the caller. The empty agent mode is accepted, the empty source is
// refused, and the empty verification is valid.
func checkEnums(b *jobBody, sentinel error) error {
	source := job.SourceKind(b.Source)
	if !source.Valid() {
		return fmt.Errorf("source: %w", sentinel)
	}

	mode := job.AgentMode(b.AgentMode)
	if mode != "" && !mode.Valid() {
		return fmt.Errorf("agent mode: %w", sentinel)
	}

	verification := job.Verification(b.Verification)
	if !verification.Valid() {
		return fmt.Errorf("verification: %w", sentinel)
	}

	if err := checkStarters(b, sentinel); err != nil {
		return err
	}

	// Defense in depth: Hold checks the holder too. This check stays so that a
	// restore, or another writer, cannot put text into the answer.
	if !job.ValidWaitsFor(b.WaitsFor) {
		return fmt.Errorf("waitsFor: %w", sentinel)
	}

	// Defense in depth: the runner comes from the key of the poll. This check stays
	// so that a restore, or another writer, cannot put text into the answer, or an
	// empty name into the runners that leave the phase to another one.
	for i := range b.Phases {
		for _, r := range b.Phases[i].Refusals {
			if !validRefusalRunner(r.Runner) {
				return fmt.Errorf("refusal runner: %w", sentinel)
			}
		}
	}

	return nil
}

// checkStarters returns an error that wraps sentinel for an ID or a credential of
// a start in b that no start writes. The error never has the value.
func checkStarters(b *jobBody, sentinel error) error {
	// The credentials path reads the starter of the job by this ID. An ID of
	// another form names no principal that this server makes.
	if b.StartedByID != "" && !principal.ValidID(b.StartedByID) {
		return fmt.Errorf("starter ID: %w", sentinel)
	}

	// The job document shows this ID, so a restored row cannot put other text there.
	for i := range b.Phases {
		d := b.Phases[i].Decision
		if d != nil && d.Start != nil && !principal.ValidID(d.Start.PrincipalID) {
			return fmt.Errorf("ID of the person who started the apply: %w", sentinel)
		}
	}

	// The gates read this kind as a fact. A restore cannot give them a kind that
	// no start writes.
	if b.StartedWith != "" && !knownCredential(identity.Credential(b.StartedWith)) {
		return fmt.Errorf("start credential: %w", sentinel)
	}

	return nil
}

// knownCredential reports whether c is a kind of credential that a start can have.
func knownCredential(c identity.Credential) bool {
	return slices.Contains([]identity.Credential{
		identity.CredentialSession, identity.CredentialAccessToken, identity.CredentialJobToken,
		identity.CredentialTrustToken, identity.CredentialServer,
	}, c)
}

// maxRefusalRunnerLen is the maximum length of the ID of the runner of a refusal.
const maxRefusalRunnerLen = 64

// validRefusalRunner reports whether id has 1 to 64 letters, digits, "-" or "_". It is
// an allowlist. A line break, markup or a long text does not pass.
func validRefusalRunner(id string) bool {
	if id == "" || len(id) > maxRefusalRunnerLen {
		return false
	}

	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}

	return true
}

// The kinds of damage of a stored job row. DamageReason returns their text as
// the reason of a job.DamagedRow. The text never holds a value that the body
// stored.
var (
	// errBodyJSON reports a body that is not JSON.
	errBodyJSON = errors.New(backup.ReasonBodyJSON)
	// errBodyValue reports a body that holds a value that this version does
	// not know, for example a source kind, an agent mode or a verification
	// result that another version of the server wrote.
	errBodyValue = errors.New(backup.ReasonBodyValue)
	// errBodyUnit reports a body that holds a unit reference that this
	// version does not know.
	errBodyUnit = errors.New(backup.ReasonBodyUnit)
	// errBodyTrigger reports a body that holds a trigger reference that is
	// not valid.
	errBodyTrigger = errors.New(backup.ReasonBodyTrigger)
	// errBodyCleanup reports a body that holds an intent, a record of no push or a cleanup that is
	// not valid.
	errBodyCleanup = errors.New(backup.ReasonBodyCleanup)
	// errBodyVerification reports a body that holds a verification note that does
	// not fit the verification.
	errBodyVerification = errors.New(backup.ReasonBodyVerification)
	// errRowUnit reports a body that names another namespace or another unit
	// than its row.
	errRowUnit = errors.New(backup.ReasonRowUnit)
	// errBodyLeftOut reports the body of an ended job that a backup left out,
	// because the server of the backup could not read it.
	errBodyLeftOut = errors.New(backup.ReasonLeftOutBefore)
)

// DamageReason returns the kind of a decode error, for the reason of a
// job.DamagedRow. It never returns a value that the body stored.
func DamageReason(err error) string {
	switch {
	case errors.Is(err, errBodyJSON):
		return errBodyJSON.Error()
	case errors.Is(err, errBodyValue):
		return errBodyValue.Error()
	case errors.Is(err, errBodyUnit):
		return errBodyUnit.Error()
	case errors.Is(err, errBodyTrigger):
		return errBodyTrigger.Error()
	case errors.Is(err, errBodyCleanup):
		return errBodyCleanup.Error()
	case errors.Is(err, errBodyVerification):
		return errBodyVerification.Error()
	case errors.Is(err, errRowUnit):
		return errRowUnit.Error()
	case errors.Is(err, errBodyLeftOut):
		return errBodyLeftOut.Error()
	default:
		return backup.ReasonBodyDecode
	}
}

// decodeTrigger sets the trigger of j from t. A stored row is untrusted: a
// restore or another version may have written it. The read handler trusts this
// reference to find a saver.
func decodeTrigger(t *triggerBody, j *job.Job) error {
	if t == nil {
		return nil
	}

	ref := &job.TriggerRef{ID: t.ID, Saver: t.Saver}
	if err := ref.Validate(); err != nil {
		return fmt.Errorf("decode job %s: %w: trigger", j.ID, errBodyTrigger)
	}

	j.Trigger = ref

	return nil
}

// decodeRestoreMark sets the mark of a restore on j from m. A stored row is
// untrusted: a restore or another version may have written it. The error names
// the field only, never the value.
func decodeRestoreMark(m *restoreMarkBody, j *job.Job) error {
	if m == nil {
		return nil
	}

	mark := &job.RestoreMark{Restore: m.Restore, At: m.At, State: job.State(m.State), Live: nil}
	if m.Live != nil {
		mark.Live = &job.LiveJob{State: job.State(m.Live.State), Step: m.Live.Step, Branch: m.Live.Branch}
	}

	if err := mark.Validate(); err != nil {
		return fmt.Errorf("decode job %s: %w: %w: mark of a restore", j.ID, errBodyValue, ErrDamaged)
	}

	j.Restored = mark

	return nil
}

// decodeBody fills the fields of j that the body holds.
func decodeBody(body string, j *job.Job) error {
	var b jobBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return fmt.Errorf("decode job %s: %w: %w", j.ID, errBodyJSON, err)
	}

	// A stored row is untrusted: a restore or another version of the server
	// may have written it. The error names the field only, never the value.
	if err := checkEnums(&b, ErrDamaged); err != nil {
		return fmt.Errorf("decode job %s: %w: %w", j.ID, errBodyValue, err)
	}

	spec, err := decodeSpec(&b.Spec)
	if err != nil {
		return fmt.Errorf("decode job %s: %w", j.ID, err)
	}

	closed, err := decodeStateVersion(b.Closed)
	if err != nil {
		return fmt.Errorf("decode job %s: %w", j.ID, err)
	}

	j.Spec, j.Reason, j.StartedBy, j.Agent, j.AgentMode = spec, b.Reason, b.StartedBy, b.Agent, job.AgentMode(
		b.AgentMode,
	)
	// The cancel of a job that this version cannot read changes the row and not the
	// body, so a job with no wait never shows the holder that its body kept.
	if j.Wait != job.WaitNone {
		j.WaitsFor = b.WaitsFor
	}

	j.StartedByID = b.StartedByID
	j.StartedWith = identity.Credential(b.StartedWith)
	j.Source = job.SourceKind(b.Source)
	j.Closed, j.Verification = closed, job.Verification(b.Verification)
	j.RequestHash = b.RequestHash
	j.Phases = make([]job.Phase, len(b.Phases))

	for i := range b.Phases {
		j.Phases[i], err = decodePhase(&b.Phases[i], spec.Unit)
		if err != nil {
			return fmt.Errorf("decode job %s: %w", j.ID, err)
		}
	}

	if joined := errors.Join(decodeTrigger(b.Trigger, j), decodeRestoreMark(b.Restored, j)); joined != nil {
		return joined
	}

	if b.BreakGlass != nil {
		bg := job.BreakGlass(*b.BreakGlass)
		j.BreakGlass = &bg
	}

	if d := b.Delivery; d != nil {
		j.Delivery = &job.DeliveryResult{
			Delivery: job.Delivery(d.Delivery), Commit: d.Commit, Branch: d.Branch, ReviewRequest: d.ReviewRequest,
			MergedAt: d.MergedAt, DeliveredAt: d.DeliveredAt,
		}
	}

	return errors.Join(decodeVerificationNote(&b, j), decodeCleanup(&b, j))
}

// decodeVerificationNote sets the note of the verification of j. A stored row is
// untrusted: a restore or another version may have written it, and the API shows the
// reason.
func decodeVerificationNote(b *jobBody, j *job.Job) error {
	if b.VerificationNote == nil {
		return nil
	}

	r := job.VerificationResult{State: j.Verification, Note: job.VerificationNote{
		Rule: job.VerificationRule(b.VerificationNote.Rule), Reason: b.VerificationNote.Reason,
	}}
	if err := r.Validate(); err != nil {
		return fmt.Errorf("decode job %s: %w", j.ID, errBodyVerification)
	}

	j.VerificationNote = &r.Note

	return nil
}

// decodeCleanup sets the intent, the record of no push and the cleanup of j. The caller
// sets the spec, state, current phase, phases and delivery of j first. A stored row
// is untrusted: a restore or another version may have written it, and the cleanup
// deletes the branch that the intent names.
func decodeCleanup(b *jobBody, j *job.Job) error {
	if b.Intent != nil {
		in := job.DeliveryIntent(*b.Intent)
		if err := in.Validate(); err != nil {
			return fmt.Errorf("decode job %s: %w: intent", j.ID, errBodyCleanup)
		}

		j.Intent = &in
	}

	if n := b.NoPush; n != nil {
		j.NoPush = &job.NoPush{Cause: job.NoPushCause(n.Cause), Token: n.Token, At: n.At}
	}

	// Defense in depth: RecordNoPush checks the record at its write. This check stays so
	// that a changed row cannot hide a push that can be on the branch.
	if err := j.ValidateNoPush(); err != nil {
		return fmt.Errorf("decode job %s: %w: no push", j.ID, errBodyCleanup)
	}

	if b.Cleanup != nil {
		c := job.Cleanup{State: job.CleanupState(b.Cleanup.State), Reason: b.Cleanup.Reason, At: b.Cleanup.At}
		if err := c.Validate(); err != nil {
			return fmt.Errorf("decode job %s: %w: cleanup", j.ID, errBodyCleanup)
		}

		j.Cleanup = &c
	}

	return nil
}

// maxUnitIDLength is the largest length of a stable unit ID that the store
// accepts in a stored row and prints in an audit reason. An ID that the server
// makes has a prefix and 20 characters.
const maxUnitIDLength = 64

// encodeRunAs returns the stored form of r, or nil.
func encodeRunAs(r *job.RunAs) *runAsBody {
	if r == nil {
		return nil
	}

	return &runAsBody{UID: r.UID, GID: r.GID}
}

// decodeRunAs returns the run-as of a stored step, or nil.
func decodeRunAs(b *runAsBody) *job.RunAs {
	if b == nil {
		return nil
	}

	return &job.RunAs{UID: b.UID, GID: b.GID}
}
