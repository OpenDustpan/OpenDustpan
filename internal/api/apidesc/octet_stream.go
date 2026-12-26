package apidesc

import (
	"net/http"
	"strings"
)

// IsUnencodedOctetStream checks the representation of a server request.
// Content-Encoding is forbidden even when empty. Check presence here so
// handlers cannot read its value through the shared header allowlist.
func IsUnencodedOctetStream(r *http.Request) bool {
	const media = "application/octet-stream"

	if _, encoded := r.Header["Content-Encoding"]; encoded {
		return false
	}

	types := HeaderValues(r, "Content-Type")
	if len(types) != 1 {
		return false
	}

	// HTTP permits space and tab around the field value. Match the entire
	// token pair, without parameters. The byte count excludes Unicode folds.
	value := strings.Trim(types[0], " \t")

	return len(value) == len(media) && strings.EqualFold(value, media)
}
