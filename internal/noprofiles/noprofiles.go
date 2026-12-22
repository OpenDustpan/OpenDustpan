// Package noprofiles is a test helper: the profile port of a job service in a
// test where no attached profile covers a unit. The binary never links it.
package noprofiles

import (
	"context"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// Port finds no profile.
type Port struct{}

// HasProfiles answers that no profile covers the unit.
func (Port) HasProfiles(context.Context, identity.Object) (bool, error) { return false, nil }

// CheckLocation refuses each location.
func (Port) CheckLocation(context.Context, identity.Object, job.Location) error {
	return job.ErrSecretsWithheld
}

// FixProfiles answers no pin.
func (Port) FixProfiles(context.Context, identity.Object) ([]job.ProfilePin, error) { return nil, nil }
