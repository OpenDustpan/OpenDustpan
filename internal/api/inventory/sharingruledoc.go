package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// maxSharingRuleBodyBytes bounds the body of a sharing rule. Two lists of 100
// names with 256 bytes each need more than 50 KiB, and an escaped name needs
// more bytes than its text.
const maxSharingRuleBodyBytes = 512 << 10

// sharingRuleOutputs is what a rule shares. With no outputs field, the rule
// shares each plain output. An empty list shares no plain output.
type sharingRuleOutputs struct {
	Outputs       *[]string `json:"outputs,omitempty"`
	SecretOutputs []string  `json:"secretOutputs,omitempty"`
}

type sharingRuleRequest struct {
	sharingRuleOutputs

	Consumer string `dustpan:"required" json:"consumer"`
}

type ruleConsumer struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	ID        string `json:"id"`
}

// ruleStateText is the description of the state of an output, for a person who reads
// the API description.
const ruleStateText = "What the present state of the producer has: plain, secret, not-found or unknown. " +
	"It is unknown when the producer is a collection or a namespace, when the caller does not hold " +
	"unit:read-outputs, and when the server cannot read the state. The answer to a change with an " +
	"Idempotency-Key always has unknown: the server keeps this answer for a repeat, and the caller of a " +
	"repeat may not hold unit:read-outputs. Read the rule to see the state."

// ruleOutput is a plain output that a rule names. State is plain, secret,
// not-found or unknown.
type ruleOutput struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// ruleSecretOutput is a secret output that a rule names. ValueDelivered says
// whether a job gets the value.
type ruleSecretOutput struct {
	Name           string `json:"name"`
	State          string `json:"state"`
	ValueDelivered bool   `json:"valueDelivered"`
}

type ruleWarning struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// sharingRuleDocument is a rule on the wire.
//
// Contract: never remove or rename these fields.
type sharingRuleDocument struct {
	ID                    string             `json:"id"`
	Consumer              ruleConsumer       `json:"consumer"`
	SharesEachPlainOutput bool               `json:"sharesEachPlainOutput"`
	Outputs               []ruleOutput       `json:"outputs"`
	SecretOutputs         []ruleSecretOutput `json:"secretOutputs"`
	Warnings              []ruleWarning      `json:"warnings"`
}

type sharingRuleList struct {
	Rules []sharingRuleDocument `json:"rules"`
}

const (
	warnSecretShared    = "secret-output-shared"
	warnSecretNotShared = "secret-output-not-shared"
)

func ruleDocument(r *outputshare.Rule, states outputsharesvc.OutputStates) sharingRuleDocument {
	plain, secret := r.Shares.Plain(), r.Shares.Secret()
	doc := sharingRuleDocument{
		ID: string(r.ID),
		Consumer: ruleConsumer{
			Kind:      string(r.Consumer.Kind),
			Namespace: r.Consumer.Namespace.String(),
			ID:        r.Consumer.ID,
		},
		SharesEachPlainOutput: r.Shares.SharesEachPlain(),
		Outputs:               make([]ruleOutput, 0, len(plain)),
		SecretOutputs:         make([]ruleSecretOutput, 0, len(secret)),
		Warnings:              []ruleWarning{},
	}

	var notShared []string

	for _, name := range plain {
		state := states.Of(name)
		doc.Outputs = append(doc.Outputs, ruleOutput{Name: name, State: string(state)})

		if state == outputsharesvc.OutputSecret {
			notShared = append(notShared, name)
		}
	}

	for _, name := range secret {
		doc.SecretOutputs = append(doc.SecretOutputs, ruleSecretOutput{
			Name: name, State: string(states.Of(name)), ValueDelivered: false,
		})
	}

	if len(secret) > 0 {
		doc.Warnings = append(doc.Warnings, ruleWarning{Kind: warnSecretShared, Message: fmt.Sprintf(
			"This rule shares %s: %s. This version sends no secret value to a job.",
			secretCount(len(secret)), quotedNames(secret),
		)})
	}

	if len(notShared) > 0 {
		doc.Warnings = append(doc.Warnings, ruleWarning{Kind: warnSecretNotShared, Message: fmt.Sprintf(
			"The field outputs names %s, which the rule does not share: %s. To share a secret output, name it in secretOutputs.",
			secretCount(len(notShared)),
			quotedNames(notShared),
		)})
	}

	return doc
}

// quotedNames quotes each name, so that a name cannot add text to a message.
func quotedNames(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, strconv.Quote(name))
	}

	return strings.Join(quoted, ", ")
}

func secretCount(n int) string {
	if n == 1 {
		return "1 secret output"
	}

	return strconv.Itoa(n) + " secret outputs"
}

// namesOutput reports whether s names an output.
func namesOutput(s outputshare.Selection) bool {
	return len(s.Plain())+len(s.Secret()) > 0
}

// outputStates reads the present state of the producer when one of the selections
// names an output. The states only add to the answer and never fail the request. So
// an error is in the log only, and each name shows as unknown.
func (h *Handler) outputStates(
	r *http.Request, c *ruleCall, shares ...outputshare.Selection,
) outputsharesvc.OutputStates {
	if !slices.ContainsFunc(shares, namesOutput) {
		return outputsharesvc.OutputStates{}
	}

	states, err := c.service.OutputStates(r.Context(), c.caller, h.outputs, c.producer)
	if err != nil {
		h.logger.WarnContext(r.Context(), "read the outputs that a sharing rule names",
			slog.String("unit", c.producer.String()), slog.Any("error", err))
	}

	return states
}

// writeRule answers one rule, with its version in the ETag header.
func (h *Handler) writeRule(
	w http.ResponseWriter, r *http.Request, c *ruleCall, status int, rule *outputshare.Rule,
) {
	states := h.outputStates(r, c, rule.Shares)

	w.Header().Set("ETag", ruleETag(rule))
	h.writeJSON(r.Context(), w, status, ruleDocument(rule, states))
}

func ruleETag(rule *outputshare.Rule) string {
	return `"` + strconv.FormatInt(rule.Version, 10) + `"`
}

var errRuleResult = errors.New("the store passed a result that is not a sharing rule")

// replacedRuleAnswer answers a change with the Idempotency-Key header from the result
// of its write. A repeat gets this answer, and its caller may have fewer rights than
// the first one: the person can lose the right to read the outputs, and a job has the
// subject of the person who started it. So the answer has no state of an output, which
// needs a right of its own.
func replacedRuleAnswer(result any) (idempotency.Answer, error) {
	rule, ok := result.(outputshare.Rule)
	if !ok {
		return idempotency.Answer{}, errRuleResult
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(ruleDocument(&rule, outputsharesvc.OutputStates{})); err != nil {
		return idempotency.Answer{}, fmt.Errorf("encode sharing rule: %w", err)
	}

	return idempotency.Answer{
		Status:  http.StatusOK,
		Headers: map[string]string{"Content-Type": "application/json", "Etag": ruleETag(&rule)},
		Body:    buf.Bytes(),
	}, nil
}

var (
	errRuleVersionMissing = errors.New("the change of a sharing rule has no If-Match header")
	errRuleVersionInvalid = errors.New("the If-Match header is not one version")
	ruleVersionForm       = regexp.MustCompile(`^"([1-9]\d{0,18})"$`)
)

// ruleVersion returns the version of the If-Match header.
func ruleVersion(r *http.Request) (int64, error) {
	values := apidesc.HeaderValues(r, "If-Match")
	if len(values) == 0 {
		return 0, errRuleVersionMissing
	}

	match := ruleVersionForm.FindStringSubmatch(values[0])
	if match == nil || len(values) > 1 {
		return 0, errRuleVersionInvalid
	}

	version, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return 0, errRuleVersionInvalid
	}

	return version, nil
}

// ruleOutputsError is a list of outputs that is not valid. Its text says which
// name, and the caller sent each name that it holds.
type ruleOutputsError struct{ err error }

func (e *ruleOutputsError) Error() string { return e.err.Error() }

func (e *ruleOutputsError) Unwrap() error { return e.err }

// readRuleBody decodes the body of a rule into in, and returns what the rule
// shares. lists is the part of in that holds the lists.
func readRuleBody(
	w http.ResponseWriter, r *http.Request, in any, lists *sharingRuleOutputs,
) (outputshare.Selection, error) {
	body, err := textbody.Read(w, r, maxSharingRuleBodyBytes)
	if errors.Is(err, textbody.ErrTooLarge) {
		return outputshare.Selection{}, fmt.Errorf("read the sharing rule: %w", err)
	}

	if err != nil || textbody.Unmarshal(body, in, textbody.Object()) != nil {
		return outputshare.Selection{}, outputshare.ErrInvalid
	}

	if nullErr := refuseNullLists(body); nullErr != nil {
		return outputshare.Selection{}, nullErr
	}

	var shares outputshare.Selection
	if lists.Outputs == nil {
		shares, err = outputshare.EachPlain(lists.SecretOutputs)
	} else {
		shares, err = outputshare.OnlyNamed(*lists.Outputs, lists.SecretOutputs)
	}

	if err != nil {
		return outputshare.Selection{}, &ruleOutputsError{err: err}
	}

	return shares, nil
}

// refuseNullLists refuses null for a list. The decode reads it as a missing
// field, and a missing field outputs shares each plain output. A client that
// sends null can mean the opposite.
func refuseNullLists(body []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return outputshare.ErrInvalid
	}

	for name, value := range fields {
		if string(value) == "null" {
			return &ruleOutputsError{err: fmt.Errorf("%w: the field %s is null", outputshare.ErrInvalid, name)}
		}
	}

	return nil
}
