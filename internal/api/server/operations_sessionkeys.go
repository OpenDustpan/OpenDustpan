package server

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// tagSessionKeys is the tag of the session key routes.
const tagSessionKeys = "session-keys"

// sessionKeyOperationLabels names the session key routes in the
// description. The key is the pattern of the route.
func sessionKeyOperationLabels() map[string]apidesc.Label {
	ring := apidesc.Typed[sessionKeysResponse]("SessionKeys",
		apidesc.Named[sessionKeyBody]("SessionKey"), apidesc.Named[sessionKeyRotationBody]("SessionKeyRotation"))

	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodGet, sessionKeysPath): apidesc.Name("getSessionKeys", tagSessionKeys).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, ring),
		apidesc.Pattern(http.MethodPost, sessionKeyRotatePath): apidesc.Name("rotateSessionKeys", tagSessionKeys).
			On(apidesc.KindServer).
			WithBodies(apidesc.Typed[sessionKeyRotateRequest]("SessionKeyRotateRequest"), ring),
	}
}
