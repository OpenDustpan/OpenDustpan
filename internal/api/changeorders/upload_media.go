package changeorders

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// UploadMediaError reports an unsupported representation without request data.
type UploadMediaError struct{}

func (UploadMediaError) Error() string {
	return "send application/octet-stream without encoding"
}

// ErrUploadMedia reports a missing, ambiguous or unsupported representation.
var ErrUploadMedia = UploadMediaError{}

// ValidateUploadMedia checks only the representation headers of a server
// request. It leaves the body untouched on success and failure. A future
// handler must authorize and reserve the upload before reading the frame.
func ValidateUploadMedia(r *http.Request) error {
	if !apidesc.IsUnencodedOctetStream(r) {
		return ErrUploadMedia
	}

	return nil
}
