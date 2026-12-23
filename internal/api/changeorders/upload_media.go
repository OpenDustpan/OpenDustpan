package changeorders

import (
	"errors"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/uploadframe"
)

// ErrUploadMedia reports a missing, ambiguous or unsupported representation.
var ErrUploadMedia = errors.New("send application/octet-stream without encoding")

// ReadUpload checks the media before reading a plan into private staging.
// Call only after current authorization and reservation, with a body deadline.
// Discard both outputs on any error. Frame errors pass through unchanged.
// Success establishes neither authority to commit nor validity of the plans.
func ReadUpload(r *http.Request, display, saved io.Writer) error {
	if !apidesc.IsUnencodedOctetStream(r) {
		return ErrUploadMedia
	}

	return uploadframe.Read(r.Body, r.ContentLength, display, saved)
}
