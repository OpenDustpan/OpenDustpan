package identity

import (
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// profileObjectPrefix starts the wire form of a profile reference.
	profileObjectPrefix = "profile/"
	// profileFolderObjectPrefix starts the wire form of a profile folder
	// reference.
	profileFolderObjectPrefix = "profile-folder/"
	// profileIDPrefix starts each profile ID.
	profileIDPrefix = "prf-"
	// maxProfileIDLength bounds the part of a profile ID after its prefix,
	// with one more byte, as the profile package checks it.
	maxProfileIDLength = 64
	// maxProfileFolderLength bounds a profile folder: a profile name has at
	// most 100 bytes, and a name with a folder holds a '/' and at least one
	// more byte.
	maxProfileFolderLength = 98
)

// ProfileObject returns the reference to the profile with the stable ID id
// in the namespace ns. Its wire form is "profile/<namespace>/<id>". The
// reference is keyed by the ID and never by the name, so a rename keeps
// each grant on the profile. It returns ErrInvalidObject when ns is not a
// namespace name or id is not a profile ID: "prf-" and then lowercase
// letters, digits and '-'.
func ProfileObject(ns namespace.Name, id string) (Object, error) {
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return Object{}, fmt.Errorf("%w: profile namespace %q", ErrInvalidObject, ns.String())
	}

	if !validProfileID(id) {
		return Object{}, fmt.Errorf("%w: profile ID %q", ErrInvalidObject, id)
	}

	return Object{
		raw: profileObjectPrefix + ns.String() + "/" + id, ns: ns, tool: "", unit: "",
		isUnit: false, isCaller: false, isServer: false, isCollection: false, collection: "",
		unitID: "", collectionID: "", profileID: id, profileFolder: "", principal: "",
	}, nil
}

// ProfileFolderObject returns the reference to the profile folder named
// folder in the namespace ns: the first segment of each profile name with two
// segments. Its wire form is "profile-folder/<namespace>/<folder>". It
// returns ErrInvalidObject when ns is not a namespace name or folder is not
// a folder name: 1 to 98 of a-z, 0-9, '.', '_' and '-' that does not start
// with "prf-".
func ProfileFolderObject(ns namespace.Name, folder string) (Object, error) {
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return Object{}, fmt.Errorf("%w: profile folder namespace %q", ErrInvalidObject, ns.String())
	}

	if !validProfileFolder(folder) {
		return Object{}, fmt.Errorf("%w: profile folder %q", ErrInvalidObject, folder)
	}

	return Object{
		raw: profileFolderObjectPrefix + ns.String() + "/" + folder, ns: ns, tool: "", unit: "",
		isUnit: false, isCaller: false, isServer: false, isCollection: false, collection: "",
		unitID: "", collectionID: "", profileID: "", profileFolder: folder, principal: "",
	}, nil
}

// parseProfileForms parses s as a profile or a profile folder reference. It
// reports false when s has neither prefix, or has a prefix and only one '/':
// "profile/x" and "profile-folder/x" stay the collection x of the namespace
// "profile" or "profile-folder". A collection name holds no '/', so a form
// with two '/' is never a collection. A form with a prefix and more than two
// '/' is refused: neither an ID nor a folder holds a '/'.
func parseProfileForms(s string) (Object, bool, error) {
	if rest, ok := strings.CutPrefix(s, profileObjectPrefix); ok && strings.Contains(rest, "/") {
		nsPart, id, err := splitProfileForm(s, rest)
		if err != nil {
			return Object{}, true, err
		}

		obj, err := ProfileObject(nsPart, id)

		return obj, true, err
	}

	if rest, ok := strings.CutPrefix(s, profileFolderObjectPrefix); ok && strings.Contains(rest, "/") {
		nsPart, folder, err := splitProfileForm(s, rest)
		if err != nil {
			return Object{}, true, err
		}

		obj, err := ProfileFolderObject(nsPart, folder)

		return obj, true, err
	}

	var none Object

	return none, false, nil
}

// splitProfileForm splits rest, the part of s after its prefix, into the
// namespace and the last segment. A last segment with a '/' fails the ID or
// the folder grammar of the constructor.
func splitProfileForm(s, rest string) (namespace.Name, string, error) {
	nsPart, last, _ := strings.Cut(rest, "/")

	ns, err := namespace.ParseName(nsPart)
	if err != nil {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidObject, s)
	}

	return ns, last, nil
}

// validProfileID reports whether id is a profile ID: "prf-" and then 1 to 63
// lowercase ASCII letters, digits and '-'. The profile package mints and
// checks the IDs by the same rule.
func validProfileID(id string) bool {
	rest, ok := strings.CutPrefix(id, profileIDPrefix)

	return ok && rest != "" && ident.ValidSlug("a"+rest, maxProfileIDLength)
}

// validProfileFolder reports whether folder is a profile folder: 1 to 98 of
// a-z, 0-9, '.', '_' and '-', not starting with "prf-". A profile name
// never starts with "prf-", so its folder never does.
func validProfileFolder(folder string) bool {
	if folder == "" || len(folder) > maxProfileFolderLength || strings.HasPrefix(folder, profileIDPrefix) {
		return false
	}

	for i := range len(folder) {
		c := folder[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}

	return true
}

// IsProfile reports whether the reference names one profile.
func (o Object) IsProfile() bool {
	return o.profileID != ""
}

// ProfileID returns the stable ID of the profile that the reference names,
// or the empty string when it names no profile.
func (o Object) ProfileID() string {
	return o.profileID
}

// IsProfileFolder reports whether the reference names a profile folder.
func (o Object) IsProfileFolder() bool {
	return o.profileFolder != ""
}

// ProfileFolder returns the name of the profile folder that the reference
// names, or the empty string when it names no profile folder.
func (o Object) ProfileFolder() string {
	return o.profileFolder
}
