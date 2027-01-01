package shredcarry

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/filesetstore"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/secret"
)

// RedactTx holds the rows of jobs and file sets in the swap transaction.
type RedactTx interface {
	jobstore.Tx
	filesetstore.Tx
}

// RedactAgain applies the stored redaction r to the rows of a restored backup,
// in the transaction tx of the swap: it marks the item redacted and shreds its
// item key. The backup is from before the redaction, so its rows hold the item
// as readable. The record exists already, so this writes none.
//
// It does not run the rules of a new redaction. A log version that is the
// current one in the backup is redacted too: the version that replaced it does
// not exist in the backup. An item that the backup does not hold, or whose row
// is damaged, gets no mark. Its key is shredded all the same, because the key
// alone decides whether somebody can read the content.
func RedactAgain(ctx context.Context, tx RedactTx, r history.Redaction) error {
	var markErr error
	if r.Item.Kind == secret.ItemKindFileSet {
		markErr = filesetstore.MarkAgain(ctx, tx, &r)
	} else {
		markErr = jobstore.MarkAgain(ctx, tx, &r)
	}

	if markErr != nil {
		return fmt.Errorf("mark %s %s redacted again: %w", r.Item.Kind, r.Item.Item, markErr)
	}

	ref, err := r.Item.KeyRef()
	if err != nil {
		return fmt.Errorf("item key reference of %s %s: %w", r.Item.Kind, r.Item.Item, err)
	}

	return tx.ShredItemKey(ctx, ref, r.At)
}
