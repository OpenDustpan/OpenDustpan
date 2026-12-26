package source

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// FetchVersion is the version of the operation KindFetch and of its input.
const FetchVersion = 1

// FetchInput is the input of the durable operation KindFetch. It names the
// snapshot only: the request is in the record of the snapshot, so no value is in
// two places.
type FetchInput struct {
	// NamespaceID is the stable ID of the namespace of the snapshot.
	NamespaceID namespace.ID `json:"namespaceID"`
	Snapshot    string       `json:"snapshot"`
	// Job is the job whose start made the operation. The audit entry of a
	// refused address names it.
	Job string `json:"job"`
}

// Encode returns the stored form of the input. It returns portsource.ErrInvalid
// for a field that DecodeFetchInput refuses.
func (in FetchInput) Encode() ([]byte, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}

	b, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("encode the input of a fetch: %w", err)
	}

	return b, nil
}

// DecodeFetchInput reads the stored input of a fetch. It returns
// portsource.ErrInvalid for an unknown field, for data after the input, and for an
// ID that is not valid.
func DecodeFetchInput(b []byte) (FetchInput, error) {
	var in, none FetchInput

	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()

	if err := d.Decode(&in); err != nil {
		return none, fmt.Errorf("%w: the input of a fetch", portsource.ErrInvalid)
	}

	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return none, fmt.Errorf("%w: data after the input of a fetch", portsource.ErrInvalid)
	}

	if err := in.validate(); err != nil {
		return none, err
	}

	return in, nil
}

func (in FetchInput) validate() error {
	if _, err := namespace.ParseID(in.NamespaceID.String()); err != nil || !ValidID(in.Snapshot) {
		return fmt.Errorf("%w: a fetch needs a namespace and a snapshot", portsource.ErrInvalid)
	}

	return CheckJob(in.Job)
}
