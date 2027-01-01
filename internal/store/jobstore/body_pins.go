package jobstore

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

type profileRevisionBody struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int    `json:"revision"`
}

type profileReadBody struct {
	By        string              `json:"by"`
	Reference string              `json:"reference"`
	Target    profileRevisionBody `json:"target"`
}

// profilePinBody is one attached profile of a job. Object is the wire form of
// the object, and ObjectID its stable ID, which is empty for a namespace.
type profilePinBody struct {
	Attachment string              `json:"attachment"`
	Authority  string              `json:"authority"`
	Object     string              `json:"object"`
	ObjectID   string              `json:"objectID,omitempty"`
	Root       profileRevisionBody `json:"root"`
	Reads      []profileReadBody   `json:"reads,omitempty"`
}

func encodePins(pins []job.ProfilePin) []profilePinBody {
	out := make([]profilePinBody, 0, len(pins))

	for i := range pins {
		p := pins[i].Params()
		b := profilePinBody{
			Attachment: p.Attachment, Authority: p.Authority, Object: p.Object.String(),
			ObjectID: p.Object.UnitID() + p.Object.CollectionID(), Root: profileRevisionBody(p.Root), Reads: nil,
		}

		for _, r := range p.Reads {
			b.Reads = append(b.Reads, profileReadBody{
				By: r.By, Reference: r.Reference, Target: profileRevisionBody(r.Target),
			})
		}

		out = append(out, b)
	}

	return out
}

// decodePins checks each pin as a new one. An error names the field only,
// never the value.
//
// Defense in depth: the pins were checked when the job started. This check
// stays so that a row that a restore or another version wrote cannot open a
// profile with a pin that no start makes.
func decodePins(unit identity.Object, bodies []profilePinBody) ([]job.ProfilePin, error) {
	if len(bodies) == 0 {
		return nil, nil
	}

	// The counts come first, so that a hostile row costs no check of each part.
	// CheckProfilePins refuses the same row later: these counts limit the cost.
	imports := 0
	for i := range bodies {
		imports += len(bodies[i].Reads)
	}

	if len(bodies) > job.MaxProfilePins || imports > job.MaxProfileImports {
		return nil, fmt.Errorf("%w: number of profiles", errBodyValue)
	}

	out := make([]job.ProfilePin, 0, len(bodies))

	for i := range bodies {
		pin, err := decodePin(&bodies[i])
		if err != nil {
			return nil, fmt.Errorf("%w: profiles", errBodyValue)
		}

		out = append(out, pin)
	}

	if err := job.CheckProfilePins(unit, out); err != nil {
		return nil, fmt.Errorf("%w: profiles", errBodyValue)
	}

	return out, nil
}

func decodePin(b *profilePinBody) (job.ProfilePin, error) {
	obj, err := identity.ParseObject(b.Object)
	if err != nil {
		return job.ProfilePin{}, fmt.Errorf("object of a profile: %w", err)
	}

	switch {
	case obj.IsUnit():
		obj = obj.WithUnitID(b.ObjectID)
	case obj.IsCollection():
		obj = obj.WithCollectionID(b.ObjectID)
	case b.ObjectID != "":
		return job.ProfilePin{}, fmt.Errorf("object of a profile: %w", errBodyValue)
	default:
	}

	p := job.ProfilePinParams{
		Attachment: b.Attachment, Authority: b.Authority, Object: obj, Root: job.ProfileRevision(b.Root), Reads: nil,
	}

	for i := range b.Reads {
		p.Reads = append(p.Reads, job.ProfilePinRead{
			By: b.Reads[i].By, Reference: b.Reads[i].Reference, Target: job.ProfileRevision(b.Reads[i].Target),
		})
	}

	pin, err := job.NewProfilePin(p)
	if err != nil {
		return job.ProfilePin{}, fmt.Errorf("profile of a job: %w", err)
	}

	return pin, nil
}
