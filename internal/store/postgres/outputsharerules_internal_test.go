package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/outputsharestore"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// TestRuleInsertMapsATableRefusalToErrInvalid proves that a refusal of a CHECK
// or of the foreign key of the rule table reaches the caller as
// outputshare.ErrInvalid, and never as a raw driver error. The rows go to the
// insert with no Go check before it, as a new caller would send them.
func TestRuleInsertMapsATableRefusalToErrInvalid(t *testing.T) {
	t.Parallel()

	seed := newPlacementSeed(t)
	good := outputsharestore.Insert{
		Namespace: seed.alpha.Name.String(), ID: "rule-001", ProducerKind: "namespace", ProducerID: "",
		ConsumerKind: "unit", ConsumerNamespace: seed.alpha.Name.String(), ConsumerID: "ws-web",
		CreatedBy: "tester", CreatedAtMs: 1,
		SharesEachPlain: 1,
	}

	noCreator := good
	noCreator.ID, noCreator.CreatedBy = "rule-002", ""

	noNamespace := good
	noNamespace.ID, noNamespace.Namespace, noNamespace.ConsumerNamespace = "rule-003", "ghost", "ghost"

	tx := ruleTx{q: seed.s.queries}

	for name, row := range map[string]outputsharestore.Insert{"a CHECK": noCreator, "the foreign key": noNamespace} {
		if _, err := tx.Insert(t.Context(), row); !errors.Is(err, outputshare.ErrInvalid) {
			t.Fatalf("insert refused by %s = %v, want outputshare.ErrInvalid", name, err)
		}
	}

	if n, err := tx.Insert(t.Context(), good); err != nil || n != 1 {
		t.Fatalf("insert of the good row = %d, %v, want 1 row", n, err)
	}

	checkOutputInsert(t, tx, &good)
	checkSelectionUpdate(t, tx, &good)
}

// checkOutputInsert proves the mapping of a refusal of the table of the outputs,
// for the stored rule good.
func checkOutputInsert(t *testing.T, tx ruleTx, good *outputsharestore.Insert) {
	t.Helper()

	output := outputsharestore.Output{Namespace: good.Namespace, RuleID: good.ID, Name: "vpc_id", Secret: false}
	noName, noRule := output, output
	noName.Name, noRule.RuleID = "", "rule-004"

	for name, out := range map[string]outputsharestore.Output{"a CHECK": noName, "the foreign key": noRule} {
		if err := tx.InsertOutput(t.Context(), out); !errors.Is(err, outputshare.ErrInvalid) {
			t.Fatalf("output refused by %s = %v, want outputshare.ErrInvalid", name, err)
		}
	}

	if err := tx.InsertOutput(t.Context(), output); err != nil {
		t.Fatalf("insert of the good output: %v", err)
	}
}

// checkSelectionUpdate proves each condition of the update alone: another
// producer kind, another producer ID and another version change no row.
func checkSelectionUpdate(t *testing.T, tx ruleTx, good *outputsharestore.Insert) {
	t.Helper()

	update := outputsharestore.Update{
		SharesEachPlain: 1, Namespace: good.Namespace, ID: good.ID, ProducerKind: good.ProducerKind,
		ProducerID: good.ProducerID, Version: 1,
	}
	otherKind, otherID, oldVersion := update, update, update
	otherKind.ProducerKind, otherID.ProducerID = "unit", "ws-other"
	oldVersion.Version = 2

	for name, u := range map[string]outputsharestore.Update{
		"producer kind": otherKind, "producer ID": otherID, "version": oldVersion,
	} {
		if n, updateErr := tx.Update(t.Context(), u); updateErr != nil || n != 0 {
			t.Fatalf("update with another %s = %d, %v, want 0 rows", name, n, updateErr)
		}
	}

	if n, updateErr := tx.Update(t.Context(), update); updateErr != nil || n != 1 {
		t.Fatalf("update of the good row = %d, %v, want 1 row", n, updateErr)
	}
}
