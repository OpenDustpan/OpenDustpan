package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ResourceCount is the result of a count of the managed resources of a state.
// The zero value is no result.
type ResourceCount uint8

const (
	// ResourcesNotReadable means that the server cannot tell whether the state
	// holds managed resources.
	ResourcesNotReadable ResourceCount = iota + 1
	// ResourcesNone means that the state holds no managed resource.
	ResourcesNone
	// ResourcesSome means that the state holds a managed resource.
	ResourcesSome
)

const (
	stateKeyResources = "resources"
	resourceKeyMode   = "mode"
	resourceKeyList   = "instances"

	resourceModeManaged = "managed"
	resourceModeData    = "data"

	// countedFormatVersion is the state format whose resources the server counts.
	countedFormatVersion = "4"

	// maxModeBytes bounds the raw bytes of the mode of a resource.
	maxModeBytes = 64
	// maxFormatVersionBytes bounds the raw bytes of the format version.
	maxFormatVersionBytes = 32
)

// countResources reads the state in r as a stream and reports whether it holds
// a managed resource with an instance. A deposed instance counts, because its
// object exists. A state that the server cannot read for certain gives
// ResourcesNotReadable: a missing or a repeated member, a name that differs from
// the known one only in its case, another format version, another resource mode,
// or a state that the client encrypted. An error means that the read of r
// failed, and then there is no result.
func countResources(r io.Reader) (ResourceCount, error) {
	source := &sourceReader{r: r, err: nil}
	s := newJSONScanner(source)
	count := resourceCounter{scanner: s, managed: false}

	valid := count.state() == nil && s.end() == nil

	switch {
	case source.err != nil:
		return 0, source.err
	case !valid:
		// The bytes arrived, so the document is the cause.
		return ResourcesNotReadable, nil
	case count.managed:
		return ResourcesSome, nil
	default:
		return ResourcesNone, nil
	}
}

// sourceReader keeps the error of a failed read. The scanner reports a failed
// read as an invalid state, and a count must tell the two apart.
type sourceReader struct {
	r   io.Reader
	err error
}

// Read implements io.Reader.
func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err == nil {
		return n, nil
	}

	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}

	s.err = err

	return n, fmt.Errorf("read the state: %w", err)
}

// resourceCounter walks one state document.
type resourceCounter struct {
	scanner *jsonScanner
	managed bool
}

// state reads the top-level object. It needs the format version and the
// resources.
func (c *resourceCounter) state() error {
	if err := c.scanner.skipSpace(); err != nil {
		return err
	}

	seen, err := c.scanner.knownMembers(
		[]string{stateKeyFormatVersion, stateKeyResources, encryptedStateKey},
		func(name string) error {
			switch name {
			case stateKeyFormatVersion:
				return c.formatVersion()
			case stateKeyResources:
				return c.scanner.elements(c.resource)
			default:
				return syntaxError("state has " + encryptedStateKey)
			}
		},
	)
	if err != nil {
		return err
	}

	if !seen[stateKeyFormatVersion] || !seen[stateKeyResources] {
		return syntaxError("state has no " + stateKeyFormatVersion + " or no " + stateKeyResources)
	}

	return nil
}

func (c *resourceCounter) formatVersion() error {
	raw, err := c.scanner.keepValue(maxFormatVersionBytes, nil)
	if err != nil {
		return boundedError(err, stateKeyFormatVersion)
	}

	if string(raw) != countedFormatVersion {
		return syntaxError("another state format version")
	}

	return nil
}

// resource reads one entry of the resources. It needs the mode and the
// instances, in any order.
func (c *resourceCounter) resource() error {
	var mode string

	instances := false

	seen, err := c.scanner.knownMembers([]string{resourceKeyMode, resourceKeyList}, func(name string) error {
		if name == resourceKeyMode {
			var modeErr error

			mode, modeErr = c.mode()

			return modeErr
		}

		return c.scanner.elements(func() error {
			instances = true

			return c.scanner.object()
		})
	})
	if err != nil {
		return err
	}

	if !seen[resourceKeyMode] || !seen[resourceKeyList] {
		return syntaxError("a resource has no " + resourceKeyMode + " or no " + resourceKeyList)
	}

	switch mode {
	case resourceModeManaged:
		c.managed = c.managed || instances

		return nil
	case resourceModeData:
		return nil
	default:
		return syntaxError("another resource mode")
	}
}

func (c *resourceCounter) mode() (string, error) {
	raw, err := c.scanner.keepValue(maxModeBytes, nil)
	if err != nil {
		return "", boundedError(err, resourceKeyMode)
	}

	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		return "", syntaxError("the mode of a resource is not a string")
	}

	return mode, nil
}

// knownMembers consumes one JSON object. It calls visit at the value of each
// member that known names, and visit consumes that value. It skips the value of
// each other member. It refuses a known member that comes twice, and a name that
// folds to a known one: OpenTofu reads such a member as the known one, so this
// reader and OpenTofu would disagree. It returns the known members it met.
func (s *jsonScanner) knownMembers(known []string, visit func(name string) error) (map[string]bool, error) {
	seen := make(map[string]bool, len(known))

	err := s.container('{', '}', func() error {
		name, err := s.memberName()
		if err != nil {
			return err
		}

		if err := s.colon(); err != nil {
			return err
		}

		for _, key := range known {
			if name == key && !seen[key] {
				seen[key] = true

				return visit(key)
			}

			if strings.EqualFold(name, key) {
				return syntaxError("a second member for " + key + ", or another case of it")
			}
		}

		return s.value()
	})

	return seen, err
}

// elements consumes one JSON array, and calls visit at each element, which visit
// consumes.
func (s *jsonScanner) elements(visit func() error) error {
	return s.container('[', ']', visit)
}

// container consumes one object or one array. It calls visit at each entry.
func (s *jsonScanner) container(opening, closing byte, visit func() error) error {
	if err := s.enter(); err != nil {
		return err
	}

	defer func() { s.depth-- }()

	if err := s.expect(opening); err != nil {
		return err
	}

	if err := s.skipSpace(); err != nil {
		return err
	}

	if b, err := s.peek(); err != nil {
		return err
	} else if b == closing {
		_, err := s.read()

		return err
	}

	for {
		if err := visit(); err != nil {
			return err
		}

		done, err := s.separator(closing)
		if err != nil || done {
			return err
		}
	}
}

// colon consumes the colon between a member name and its value.
func (s *jsonScanner) colon() error {
	if err := s.skipSpace(); err != nil {
		return err
	}

	if err := s.expect(':'); err != nil {
		return err
	}

	return s.skipSpace()
}
