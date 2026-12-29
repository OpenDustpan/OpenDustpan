package classificationstore

import (
	"context"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Tx is one transaction of an adapter. Each read of one row gives found false
// when no row exists. Each write gives the count of the changed rows. The
// transaction of a write holds the lock of the rule writes.
type Tx interface {
	RuleRows
	PrincipalReads
	PrincipalWrites
	PersonAccess
}

// RuleRows reads and changes the rules.
type RuleRows interface {
	Rules(ctx context.Context) ([]RuleRow, error)
	Rule(ctx context.Context, id string) (row RuleRow, found bool, err error)
	InsertRule(ctx context.Context, row RuleRow) (int64, error)
	// UpdateRule changes the rule with the revision stored.
	UpdateRule(ctx context.Context, row RuleRow, stored int64) (int64, error)
	DeleteRule(ctx context.Context, id string, revision int64) (int64, error)
}

// PrincipalReads reads the principals of the installation.
type PrincipalReads interface {
	ByID(ctx context.Context, id string) (row PrincipalRow, found bool, err error)
	BySubject(ctx context.Context, subject string) (row PrincipalRow, found bool, err error)
	// Page reads at most limit persons and principals with external values,
	// in the order of the ID, after the ID after. It leaves out each principal
	// that no rule may change.
	Page(ctx context.Context, after string, limit int) ([]PrincipalRow, error)
	// RunCheck runs check for the principal id with the reads of the
	// transaction.
	RunCheck(ctx context.Context, check serviceclass.Check, id string) error
}

// PrincipalWrites changes the external values and the kind of a principal.
type PrincipalWrites interface {
	// InsertPrincipal inserts p, or returns principal.ErrAlreadyExists.
	InsertPrincipal(ctx context.Context, p principal.Principal) error
	PutUsername(ctx context.Context, id, username string) (int64, error)
	PutClassification(ctx context.Context, id, username string, c serviceclass.Classification) (int64, error)
	SetOwner(ctx context.Context, id, ownerID string) (int64, error)
	// ClearClassification removes the classification and the owner.
	ClearClassification(ctx context.Context, id string) (int64, error)
	// DeleteValues removes every external value.
	DeleteValues(ctx context.Context, id string) (int64, error)
	MakeService(ctx context.Context, id string, atMs int64) (int64, error)
	MakePerson(ctx context.Context, id string, atMs int64) (int64, error)
}

// Kept counts what a classification of a person keeps.
type Kept struct {
	Groups      int64
	Grants      int64
	Triggers    int64
	RunningJobs int64
	WaitingJobs int64
}

// PersonAccess ends and counts the access of a person.
type PersonAccess interface {
	EndSessions(ctx context.Context, id string, atMs int64) (int64, error)
	RevokeTokens(ctx context.Context, id string, atMs int64) (int64, error)
	Kept(ctx context.Context, id string, atMs int64) (Kept, error)
	// AgentsWithNoSponsor returns the agents of the sponsor id that no other
	// enabled person sponsors.
	AgentsWithNoSponsor(ctx context.Context, id string) ([]string, error)
	Factors(ctx context.Context, id string) (int64, error)
	// KeepSiteAdministrator runs change, and returns
	// access.ErrLastSiteAdministrator when change takes the last site
	// administrator who can sign in.
	KeepSiteAdministrator(ctx context.Context, change func() error) error
}
