package jobstore_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// testPins returns one pin of a namespace, one of a collection and one of a
// unit. The first one has an import.
func testPins(t *testing.T) []job.ProfilePin {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatal(err)
	}

	out := make([]job.ProfilePin, 0, 3)

	objects := []identity.Object{
		identity.NamespaceObject("acme"), identity.CollectionObject("acme", "team").WithCollectionID("col-1"),
		unit.WithUnitID("unt-1"),
	}

	for id := range objects {
		suffix := string(rune('a' + id))
		p := job.ProfilePinParams{
			Attachment: "pat-" + suffix, Authority: "prn-bo", Object: objects[id],
			Root: job.ProfileRevision{ID: "prf-" + suffix, Name: "base", Revision: 2}, Reads: nil,
		}

		if id == 0 {
			p.Reads = []job.ProfilePinRead{
				{
					By:        "prf-a",
					Reference: "aws@stable",
					Target:    job.ProfileRevision{ID: "prf-9", Name: "aws", Revision: 7},
				},
			}
		}

		pin, pinErr := job.NewProfilePin(p)
		if pinErr != nil {
			t.Fatal(pinErr)
		}

		out = append(out, pin)
	}

	return out
}

// TestBodyRefusesDamagedPins proves that a stored pin that no start makes fails
// the read of the job, and that the error does not hold the value.
func TestBodyRefusesDamagedPins(t *testing.T) {
	t.Parallel()

	in := fullJob(t)

	body, err := jobstore.EncodeJobBody(&in)
	if err != nil {
		t.Fatal(err)
	}

	for name, row := range map[string][2]string{
		"attachment":                  {`"attachment":"pat-b"`, `"attachment":"hostile' OR 1=1"`},
		"attachment twice":            {`"attachment":"pat-b"`, `"attachment":"pat-a"`},
		"no authority":                {`"authority":"prn-bo"`, `"authority":""`},
		"object text":                 {`"object":"opentofu:acme/net"`, `"object":"hostile:"`},
		"object of a unit, no ID":     {`"objectID":"unt-1"`, `"objectID":""`},
		"object of a collection":      {`"objectID":"col-1"`, `"objectID":"hostile 1"`},
		"revision 0":                  {`"revision":7`, `"revision":0`},
		"object of another namespace": {`"object":"acme"`, `"object":"hostile"`},
		"ID on a namespace":           {`"object":"acme"`, `"object":"acme","objectID":"hostile 1"`},
		"another namespace of a unit": {`"object":"opentofu:acme/net"`, `"object":"opentofu:hostile/net"`},
		"another unit ID":             {`"objectID":"unt-1"`, `"objectID":"unt-hostile"`},
		"authority is a name":         {`"authority":"prn-bo"`, `"authority":"hostile"`},
		"import that reads itself":    {`"by":"prf-a"`, `"by":"prf-9"`},
		"import of a stranger":        {`"by":"prf-a"`, `"by":"prf-hostile"`},
	} {
		if !strings.Contains(body, row[0]) {
			t.Fatalf("%s: the body lacks %s: %s", name, row[0], body)
		}

		var got job.Job

		got.ID = in.ID

		decodeErr := jobstore.DecodeJobBody(strings.Replace(body, row[0], row[1], 1), &got)
		if decodeErr == nil || strings.Contains(decodeErr.Error(), "hostile") {
			t.Errorf("%s: DecodeBody = %v, want an error with no value", name, decodeErr)
		}
	}
}

// TestBodyCountsPinsFirst proves that a row with too many pins or imports fails before
// the server checks one of them. Each pin here is invalid too.
func TestBodyCountsPinsFirst(t *testing.T) {
	t.Parallel()

	in := fullJob(t)
	in.Spec.Profiles = nil

	body, err := jobstore.EncodeJobBody(&in)
	if err != nil {
		t.Fatal(err)
	}

	list := func(item string, n int) string {
		return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
	}

	for name, row := range map[string]struct {
		pins    string
		counted bool
	}{
		"pins at the limit":       {list(`{}`, job.MaxProfilePins), false},
		"pins above the limit":    {list(`{}`, job.MaxProfilePins+1), true},
		"imports at the limit":    {`[{"reads":` + list(`{}`, job.MaxProfileImports) + `}]`, false},
		"imports above the limit": {`[{"reads":` + list(`{}`, job.MaxProfileImports) + `},{"reads":[{}]}]`, true},
	} {
		var got job.Job

		got.ID = in.ID

		text := strings.Replace(body, `"spec":{`, `"spec":{"profiles":`+row.pins+`,`, 1)

		decodeErr := jobstore.DecodeJobBody(text, &got)
		if decodeErr == nil || strings.Contains(decodeErr.Error(), "number of profiles") != row.counted {
			t.Errorf("%s: DecodeBody = %v, want an error of the count: %t", name, decodeErr, row.counted)
		}
	}
}

// TestBodyWithNoPins proves that a job with no profile has no member for it, and
// that a body with no member reads as a job with no profile.
func TestBodyWithNoPins(t *testing.T) {
	t.Parallel()

	in := fullJob(t)
	in.Spec.Profiles = nil

	body, err := jobstore.EncodeJobBody(&in)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(body, "profile") {
		t.Errorf("body names a profile: %s", body)
	}

	var got job.Job

	got.ID = in.ID

	if err = jobstore.DecodeJobBody(body, &got); err != nil || !reflect.DeepEqual(got.Spec, in.Spec) {
		t.Errorf("DecodeBody = %+v, %v, want the spec", got.Spec, err)
	}
}

// TestBodyRefusesToWriteForeignPins proves that the writer refuses the pin of
// another unit, so that it never stores a job that no read accepts.
func TestBodyRefusesToWriteForeignPins(t *testing.T) {
	t.Parallel()

	in := fullJob(t)
	in.Spec.Unit = in.Spec.Unit.WithUnitID("unt-other")

	if _, err := jobstore.EncodeJobBody(&in); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("EncodeBody = %v, want ErrInvalid", err)
	}
}
