package errcode

// The codes of the runner management API. A code is never removed and never
// changes its meaning.
const (
	// RunnerImmutable means that the request changes a field of the runner
	// pool that cannot change after its creation.
	RunnerImmutable = "runner.immutable"
	// RunnerInvalid means that the runner request has an empty or bad field.
	RunnerInvalid = "runner.invalid"
	// RunnerLimit means that the request is over the limit of runner pools,
	// runners or join tokens.
	RunnerLimit = "runner.limit"
	// RunnerNotFound means that the runner pool or the runner does not exist,
	// or that the caller cannot read it.
	RunnerNotFound = "runner.not-found"
	// RunnerPoolExists means that the namespace has a runner pool with the
	// name.
	RunnerPoolExists = "runner.pool-exists"
	// RunnerPoolInUse means that a job that did not end, or a sweep target,
	// names the runner pool.
	RunnerPoolInUse = "runner.pool-in-use"
	// RunnerPoolRequired means a feature needs a pool of the given purpose.
	RunnerPoolRequired = "runner.pool-required"
	// RunnerRetired means that an administrator retired the runner.
	RunnerRetired = "runner.retired"
	// RunnerSweepNoFinish means that a runner asked to finish a sweep session. A
	// sweep has no finish: the upload of its report ends it.
	RunnerSweepNoFinish = "runner.sweep-no-finish"
	// RunnerTFEAgentTokenRefused means that the server does not create a TFE
	// agent token. A runner joins a pool with a one-use join token.
	RunnerTFEAgentTokenRefused = "runner.tfe-agent-token-refused"
	// RunnerTokenUsed means that a request already used the join token or the
	// handoff token.
	RunnerTokenUsed = "runner.token-used"
)

// runnerSpecs are the codes of the runners and the runner pools.
func runnerSpecs() []Spec {
	return []Spec{
		{
			Code:    RunnerImmutable,
			Meaning: "the request changes a field of the runner pool that cannot change after its creation",
			Args:    nil,
		},
		{Code: RunnerInvalid, Meaning: "the runner request has an empty or bad field", Args: nil},
		{
			Code:    RunnerLimit,
			Meaning: "the request is over the limit of runner pools, runners or join tokens",
			Args:    nil,
		},
		{
			Code:    RunnerNotFound,
			Meaning: "the runner pool or the runner does not exist, or the caller cannot read it",
			Args:    nil,
		},
		{Code: RunnerPoolExists, Meaning: "the namespace has a runner pool with the name", Args: nil},
		{
			Code:    RunnerPoolInUse,
			Meaning: "a job that did not end, or a sweep target, names the runner pool",
			Args:    nil,
		},
		{
			Code:    RunnerPoolRequired,
			Meaning: "the feature needs a runner pool of the given purpose",
			Args: []Arg{
				{Name: "feature", Kind: KindIdentifier},
				{Name: "purpose", Kind: KindIdentifier},
			},
		},
		{Code: RunnerRetired, Meaning: "an administrator retired the runner", Args: nil},
		{
			Code:    RunnerSweepNoFinish,
			Meaning: "a runner asked to finish a sweep session, and a sweep has no finish",
			Args:    nil,
		},
		{
			Code:    RunnerTFEAgentTokenRefused,
			Meaning: "the server does not create a TFE agent token, and a runner joins a pool with a join token",
			Args: []Arg{
				{Name: "namespace", Kind: KindIdentifier},
				{Name: "pool", Kind: KindIdentifier},
			},
		},
		{
			Code:    RunnerTokenUsed,
			Meaning: "a request already used the join token or the handoff token",
			Args:    nil,
		},
	}
}
