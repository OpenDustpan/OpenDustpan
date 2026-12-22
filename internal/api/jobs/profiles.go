package jobs

import "opendustpan.org/opendustpan/pkg/job"

// profileRevisionResponse is one profile revision that a job reads.
type profileRevisionResponse struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int    `json:"revision"`
}

// profileResponse is one attached profile of a job. Imports are the other
// profile revisions that it reads.
type profileResponse struct {
	Attachment string                    `json:"attachment"`
	ID         string                    `json:"id"`
	Name       string                    `json:"name"`
	Revision   int                       `json:"revision"`
	Imports    []profileRevisionResponse `json:"imports,omitempty"`
}

func profilesOf(s *job.Spec) []profileResponse {
	out := make([]profileResponse, 0, len(s.Profiles))

	for i := range s.Profiles {
		revisions := s.Profiles[i].Revisions()
		p := profileResponse{
			Attachment: s.Profiles[i].Params().Attachment, ID: revisions[0].ID, Name: revisions[0].Name,
			Revision: revisions[0].Revision, Imports: nil,
		}

		for _, r := range revisions[1:] {
			p.Imports = append(p.Imports, profileRevisionResponse(r))
		}

		out = append(out, p)
	}

	return out
}
