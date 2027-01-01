package triggersvc

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// ClassifiedSavers is a trigger.SaverCheck that also refuses a saver with a
// classification. RefuseClassified makes it.
type ClassifiedSavers struct {
	next    trigger.SaverCheck
	classes serviceclass.ClassReader
}

// RefuseClassified returns next with a check of the classification of the
// saver before each check of next. It reads the classification and not the
// kind of the saver, and it applies only to a start and a save: the reads of a
// job that runs do not use it. It returns an error that wraps
// trigger.ErrInvalid when a port is nil.
func RefuseClassified(next trigger.SaverCheck, classes serviceclass.ClassReader) (*ClassifiedSavers, error) {
	if next == nil || classes == nil {
		return nil, fmt.Errorf(
			"%w: the check of a classified saver needs a saver check and classes", trigger.ErrInvalid,
		)
	}

	return &ClassifiedSavers{next: next, classes: classes}, nil
}

var _ trigger.SaverCheck = (*ClassifiedSavers)(nil)

// SaverID implements trigger.SaverCheck.
func (c *ClassifiedSavers) SaverID(ctx context.Context, subject string) (string, error) {
	return c.next.SaverID(ctx, subject)
}

// CheckSave implements trigger.SaverCheck. The author of a trigger with a
// run-as principal is checked too.
func (c *ClassifiedSavers) CheckSave(ctx context.Context, t trigger.Trigger) error {
	if err := c.refuse(ctx, t); err != nil {
		return err
	}

	return c.next.CheckSave(ctx, t)
}

// CheckStart implements trigger.SaverCheck. A trigger that runs as a service
// principal does not use the rights of its saver, so the classification of the
// saver does not stop it.
func (c *ClassifiedSavers) CheckStart(ctx context.Context, t trigger.Trigger) error {
	if t.RunAsID == "" {
		if err := c.refuse(ctx, t); err != nil {
			return err
		}
	}

	return c.next.CheckStart(ctx, t)
}

// StillHolds implements trigger.SaverCheck. A classified saver does not hold
// the actions of the trigger, and a classification that cannot be read is a
// fault. It records nothing: the answer is only the flag of a trigger.
func (c *ClassifiedSavers) StillHolds(ctx context.Context, t trigger.Trigger) error {
	if t.RunAsID == "" {
		if err := c.refuse(ctx, t); err != nil {
			return err
		}
	}

	return c.next.StillHolds(ctx, t)
}

// refuse returns trigger.ErrSaverClassified for a saver with a classification.
// It fails closed: a classification that cannot be read denies too.
func (c *ClassifiedSavers) refuse(ctx context.Context, t trigger.Trigger) error {
	classified, err := c.classes.IsClassified(ctx, t.LastSaverID)
	if err != nil {
		return fmt.Errorf("%w: trigger %s: %w", trigger.ErrSaverUnread, t.ID, err)
	}

	if classified {
		return fmt.Errorf("trigger %s: %w", t.ID, trigger.ErrSaverClassified)
	}

	return nil
}
