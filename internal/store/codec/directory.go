package codec

import (
	"encoding/json"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/pkg/session"
)

// errNoDirectoryURL reports the settings of a directory with no URL, or a URL
// with no settings.
var errNoDirectoryURL = errors.New("the URL and the settings of a directory must exist together")

// directoryColumns are the columns of the directory of a provider.
type directoryColumns struct{ url, settings string }

// toDirectoryColumns returns the URL and the settings of the document doc of
// directoryconf, or two empty texts for no document. The URL has its own column,
// with a unique index. The settings hold the reference to the bind password and
// never the password.
func toDirectoryColumns(doc json.RawMessage) (directoryColumns, error) {
	var none directoryColumns

	if len(doc) == 0 {
		return none, nil
	}

	s, err := directoryconf.Parse(doc)
	if err != nil {
		return none, fmt.Errorf("parse: %w", err)
	}

	url := s.URL
	if url == "" {
		return none, errNoDirectoryURL
	}

	s.URL = ""

	settings, err := s.Document()
	if err != nil {
		return none, fmt.Errorf("encode: %w", err)
	}

	return directoryColumns{url: url, settings: string(settings)}, nil
}

// fromDirectoryColumns returns the document of the columns url and settings, or
// nil for two empty columns. It refuses one of them without the other.
func fromDirectoryColumns(url, settings string) (json.RawMessage, error) {
	if url == "" && settings == "" {
		return json.RawMessage(nil), nil
	}

	if url == "" || settings == "" {
		return nil, errNoDirectoryURL
	}

	s, err := directoryconf.Parse(json.RawMessage(settings))
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}

	if s.URL != "" {
		return nil, errNoDirectoryURL
	}

	s.URL = url

	doc, err := s.Document()
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}

	return doc, nil
}

// ReadableDirectory reports whether this version can read the directory columns of
// a stored provider in the mode mode. A provider of another mode has none, so it is
// readable.
func ReadableDirectory(mode, url, settings string) bool {
	if session.ProviderMode(mode) != session.ModeLDAP {
		return true
	}

	doc, err := fromDirectoryColumns(url, settings)

	return err == nil && len(doc) > 0
}
