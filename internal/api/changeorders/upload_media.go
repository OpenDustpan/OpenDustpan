package changeorders

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/uploadframe"
)

// ErrUploadMedia reports a missing, ambiguous or unsupported representation.
var ErrUploadMedia = errors.New("send application/octet-stream without encoding")

// UploadStage accepts plaintext chunks for one private upload. Each method
// follows io.Writer semantics and must finish with the chunk before returning.
// Never send these bytes to a response or keep a plaintext spool.
type UploadStage interface {
	StageDisplay([]byte) (int, error)
	StageSaved([]byte) (int, error)
}

type partWriter func([]byte) (int, error)

func (write partWriter) Write(p []byte) (int, error) {
	return write(p)
}

// ReadUpload checks the media before reading a plan into private staging.
// Call only after current authorization and reservation, with a body deadline.
// Supply a non-nil concrete stage.
// Discard both outputs on any error. Frame errors pass through unchanged.
// Success establishes neither authority to commit nor validity of the plans.
func ReadUpload(r *http.Request, stage UploadStage) error {
	if !apidesc.IsUnencodedOctetStream(r) {
		return ErrUploadMedia
	}

	// Defense in depth: the part methods exclude ordinary response writers.
	// Refuse a stage that also implements the HTTP response interface.
	if _, response := stage.(http.ResponseWriter); response || stage == nil {
		return uploadframe.ErrStage
	}

	return uploadframe.Read(r.Body, r.ContentLength,
		partWriter(stage.StageDisplay), partWriter(stage.StageSaved))
}
