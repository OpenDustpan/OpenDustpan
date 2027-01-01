package classificationstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Get returns the external principal id.
func Get(ctx context.Context, tx PrincipalReads, id string) (serviceclass.Principal, error) {
	row, err := principalRow(ctx, tx, id)
	if err != nil {
		return serviceclass.Principal{}, err
	}

	return principalOf(row)
}

func principalRow(ctx context.Context, tx PrincipalReads, id string) (PrincipalRow, error) {
	row, found, err := tx.ByID(ctx, id)
	if err != nil {
		return PrincipalRow{}, storeerr.Step("select the external principal", err)
	}

	if !found || !row.external() {
		return PrincipalRow{}, serviceclass.ErrPrincipalNotFound
	}

	return row, nil
}

// SetOwner stores the owner of the classified principal id.
func SetOwner(ctx context.Context, tx Tx, id, ownerID string, e *audit.Entry) error {
	p, err := Get(ctx, tx, id)
	if err != nil {
		return err
	}

	if p.Fields().Classification.IsZero() {
		return serviceclass.ErrNotClassified
	}

	if ownerErr := checkOwner(ctx, tx, ownerID); ownerErr != nil {
		return ownerErr
	}

	n, err := tx.SetOwner(ctx, id, ownerID)
	err = oneRow("store the owner", n, err)
	if err != nil {
		return err
	}

	e.Object = principal.Ref(id)
	addChanges(e, changed("owner", p.Fields().OwnerID, ownerID))

	return nil
}

// Removal is the removal of the classification of the principal ID.
type Removal struct {
	Check  serviceclass.Check
	Reason serviceclass.Reason
	ID     string
}

// Validate returns serviceclass.ErrReasonInvalid for a removal with no reason,
// and serviceclass.ErrFunctionMissing for one with no check.
func (r Removal) Validate() error {
	// Defense in depth: the route needs a reason and always gives a check. These
	// checks stay so that no caller of the store makes a person of a machine
	// without them.
	if r.Reason.String() == "" {
		return fmt.Errorf("%w: missing reason", serviceclass.ErrReasonInvalid)
	}

	if r.Check == nil {
		return fmt.Errorf("%w: a removal needs a check of the caller", serviceclass.ErrFunctionMissing)
	}

	return nil
}

// Unclassify makes the principal of r a person, and revokes each live token that
// it had as a service principal. It returns the number of the sign-in factors
// that work again.
func Unclassify(ctx context.Context, tx Tx, r Removal, e *audit.Entry) (int64, error) {
	row, err := principalRow(ctx, tx, r.ID)
	if err != nil {
		return 0, err
	}

	p, rowErr := principalOf(row)
	if !row.removable(rowErr) {
		return 0, serviceclass.ErrNotClassified
	}

	if checkErr := tx.RunCheck(ctx, r.Check, r.ID); checkErr != nil {
		return 0, checkErr
	}

	if row.Record.Kind == principal.KindService {
		n, kindErr := tx.MakePerson(ctx, r.ID, codec.Millis(e.At))
		err = oneRow("change the kind of the principal", n, kindErr)
		if err != nil {
			return 0, err
		}

		// Defense in depth: the store gives an external service principal no token,
		// the token service refuses one, and a restore refuses it too. This step
		// stays so that a token that no such write made does not work for the
		// person. A principal that is a person already keeps the personal tokens.
		revoked, tokenErr := tx.RevokeTokens(ctx, r.ID, codec.Millis(e.At))
		if tokenErr != nil {
			return 0, storeerr.Step("revoke the access tokens", tokenErr)
		}

		addChanges(
			e,
			changed("kind", string(principal.KindService), string(principal.KindPerson)),
			count("tokensRevoked", revoked),
		)
	}

	// Values that are not valid all go: the server cannot say which one is right.
	clearStep, clearValues := "remove the classification", tx.ClearClassification
	if rowErr != nil {
		clearStep, clearValues = "remove the external values", tx.DeleteValues
	}

	n, err := clearValues(ctx, r.ID)
	err = oneRow(clearStep, n, err)
	if err != nil {
		return 0, err
	}

	factors, err := tx.Factors(ctx, r.ID)
	if err != nil {
		return 0, storeerr.Step("count the sign-in factors", err)
	}

	e.Object, e.Reason = principal.Ref(r.ID), r.Reason.String()

	if rowErr != nil {
		// Values that are not valid never reach the audit log.
		addChanges(e, added("unreadableValues", "removed"))
	} else {
		f := p.Fields()
		addChanges(
			e, changed("classificationRule", string(f.Classification.RuleID()), ""), changed("owner", f.OwnerID, ""),
		)
	}

	addChanges(e, count("signInFactors", factors))

	return factors, nil
}

// removable reports whether the row has a classification to remove. rowErr is
// the error of principalOf. A service principal with no rule is one that the API
// made. It stays one, also when its other values are not valid.
func (row PrincipalRow) removable(rowErr error) bool {
	return row.RuleID != "" || (rowErr != nil && row.Record.Kind == principal.KindPerson)
}
