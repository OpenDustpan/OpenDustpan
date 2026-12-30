package errcode

// The codes of the blueprints and the requests of the self-service API. A code is never
// removed and never changes its meaning.
const (
	// SelfServiceBlueprintNotFound means that the namespace has no blueprint
	// with the name, or no version of it.
	SelfServiceBlueprintNotFound = "self-service.blueprint-not-found"
	// SelfServiceBlueprintInvalid means that the blueprint is not valid.
	SelfServiceBlueprintInvalid = "self-service.blueprint-invalid"
	// SelfServiceBlueprintTooLarge means that the blueprint document is larger
	// than the limit.
	SelfServiceBlueprintTooLarge = "self-service.blueprint-too-large"
	// SelfServiceBlueprintStale means that the draft changed since it was read,
	// or that the If-Match header is missing.
	SelfServiceBlueprintStale = "self-service.blueprint-stale"
	// SelfServiceBlueprintAlreadyPublished means that this draft version is
	// already published.
	SelfServiceBlueprintAlreadyPublished = "self-service.blueprint-already-published"
	// SelfServiceBlueprintLimit means that the namespace holds the largest
	// number of blueprints or versions.
	SelfServiceBlueprintLimit = "self-service.blueprint-limit"
	// SelfServiceBlueprintCollection means that the blueprint names a collection
	// that the namespace does not have, or that the author cannot read.
	SelfServiceBlueprintCollection = "self-service.blueprint-collection-not-found"
	// SelfServiceCheckFailed means that the checks of a submit refused the
	// request document. The answer lists each failure.
	SelfServiceCheckFailed = "self-service.check-failed"
	// SelfServiceRequestInFlight means that another revision of the request has
	// not ended.
	SelfServiceRequestInFlight = "self-service.request-in-flight"
	// SelfServiceRequestNotFound means that the namespace has no request with the
	// ID, or that the caller cannot read it.
	SelfServiceRequestNotFound = "self-service.request-not-found"
)

// selfServiceSpecs are the codes of the self-service API.
// No code of the area has arguments.
func selfServiceSpecs() []Spec {
	meanings := [][2]string{
		{
			SelfServiceBlueprintNotFound,
			"the namespace has no blueprint with the name, or no version of it",
		},
		{SelfServiceBlueprintInvalid, "the blueprint is not valid"},
		{SelfServiceBlueprintTooLarge, "the blueprint document is larger than the limit"},
		{
			SelfServiceBlueprintStale,
			"the draft changed since it was read, or the If-Match header is missing",
		},
		{
			SelfServiceBlueprintAlreadyPublished,
			"this draft version is already published: change the draft first",
		},
		{SelfServiceBlueprintLimit, "the namespace holds the largest number of blueprints or versions"},
		{
			SelfServiceBlueprintCollection,
			"the blueprint names a collection that the namespace does not have, or that the author cannot read",
		},
		{SelfServiceCheckFailed, "the checks of the submit refused the request document: read each failure"},
		{SelfServiceRequestInFlight, "another revision of the request has not ended: wait for its end"},
		{SelfServiceRequestNotFound, "the namespace has no request with the ID, or the caller cannot read it"},
	}

	out := make([]Spec, 0, len(meanings))
	for _, m := range meanings {
		out = append(out, Spec{Code: m[0], Meaning: m[1], Args: nil})
	}

	return out
}
