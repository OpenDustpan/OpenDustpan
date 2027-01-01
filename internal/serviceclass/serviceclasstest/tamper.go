package serviceclasstest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// Tamper is one statement that makes a stored row one that the server would not
// have stored. Both SQL dialects take it.
type Tamper struct {
	Name      string
	Statement string
}

// SeedTamper stores the rows that each Tamper changes: one rule, one classified
// principal with an owner and one with no owner, one person with a username, and
// one namespace.
func SeedTamper(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	addAccount(t, h, "prn-robot", "corp:robot", "svc-robot")
	addAccount(t, h, adminID, "corp:admin", "admin")

	h.ExecForTest(t, `INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
		VALUES ('acme', 'local', 1, 1, 'ns-acme')`)

	if err := h.Store.SetExternalOwner(t.Context(), personID, adminID, entry()); err != nil {
		t.Fatalf("set the owner: %v", err)
	}

	wantKind(t, h, adminID, principal.KindPerson)
}

// CheckedTampers are the rows that a check of the tables refuses.
func CheckedTampers() []Tamper {
	return []Tamper{
		{Name: "a rule with an ID of another form", Statement: `UPDATE service_classification_rules SET id = 'rule-a'`},
		{
			Name:      "a rule with a line break in the ID",
			Statement: `UPDATE service_classification_rules SET id = 'scr-a' || REPLACE('x', 'x', '` + "\n" + `') || 'b'`,
		},
		{
			Name: "a rule with an ID that is too long",
			Statement: `UPDATE service_classification_rules
				SET id = 'scr-0123456789012345678901234567890123456789012345678901234567890'`,
		},
		{Name: "a rule with the revision 0", Statement: `UPDATE service_classification_rules SET revision = 0`},
		{
			Name:      "a rule with an unknown choice",
			Statement: `UPDATE service_classification_rules SET existing_principals = 'force'`,
		},
		{Name: "an account with an empty username", Statement: `UPDATE external_principals SET username = ''`},
		{
			Name: "a classification with no time",
			Statement: `UPDATE external_principals SET classified_at_ms = 0
				WHERE classification_rule_id <> ''`,
		},
		{
			Name: "a classification with no actor",
			Statement: `UPDATE external_principals SET classified_by = ''
				WHERE classification_rule_id <> ''`,
		},
		{
			Name: "a classification with no rule",
			Statement: `UPDATE external_principals SET classification_rule_id = ''
				WHERE classification_rule_id <> ''`,
		},
		{
			Name:      "values of a principal with no row",
			Statement: `UPDATE external_principals SET principal_id = 'prn-gone' WHERE principal_id = 'prn-person'`,
		},
	}
}

// personTamper makes a classified principal with no owner a person. The tables
// cannot refuse it, because the kind is in another table.
func personTamper() Tamper {
	return Tamper{
		Name:      "a person with a classification",
		Statement: `UPDATE principals SET kind = 'person' WHERE id = 'prn-robot'`,
	}
}

// UncheckedTampers are the rows that no check of the tables refuses.
func UncheckedTampers() []Tamper {
	return []Tamper{
		personTamper(),
		{Name: "a glob that matches all", Statement: `UPDATE service_classification_rules SET glob = '*'`},
		{Name: "a rule with no creator", Statement: `UPDATE service_classification_rules SET created_by = ''`},
		{
			Name:      "a rule with an owner that is no ID",
			Statement: `UPDATE service_classification_rules SET owner_id = 'zoe'`,
		},
		{
			Name:      "a rule that changed before it was made",
			Statement: `UPDATE service_classification_rules SET updated_at_ms = created_at_ms - 1`,
		},
		{
			Name:      "a classified agent",
			Statement: `UPDATE principals SET kind = 'agent' WHERE id = 'prn-robot'`,
		},
		{
			Name:      "a classified break-glass account",
			Statement: `UPDATE principals SET break_glass = (1 = 1) WHERE id = 'prn-robot'`,
		},
		{
			Name: "a classified principal of a namespace",
			Statement: `UPDATE principals SET namespace_id = 'ns-acme', name = 'robot',
			 subject = 'namespace-principal:prn-robot' WHERE id = 'prn-robot'`,
		},
		{
			Name:      "a classified local user",
			Statement: `UPDATE principals SET subject = 'local:zoe' WHERE id = 'prn-person'`,
		},
		{
			Name:      "a classified person of the dev sign-in",
			Statement: `UPDATE principals SET subject = 'dev:zoe' WHERE id = 'prn-person'`,
		},
		{
			Name:      "a rule ID of another form",
			Statement: `UPDATE external_principals SET classification_rule_id = 'x' WHERE classification_rule_id <> ''`,
		},
		{Name: "a username with a line break", Statement: `UPDATE external_principals SET username = 'a` + "\n" + `b'`},
		{
			Name:      "an owner that is no ID",
			Statement: `UPDATE external_principals SET owner_id = 'zoe' WHERE owner_id <> ''`,
		},
		{
			Name:      "a person with an owner",
			Statement: `UPDATE external_principals SET owner_id = 'prn-person' WHERE principal_id = 'prn-admin'`,
		},
		{
			Name: "a service principal with a live token",
			Statement: `INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms)
				VALUES ('tok-old', 'prn-person', 'old', 'service', 'd-old', 1, 9000000000000)`,
		},
	}
}
