package agent

import (
	"maps"
	"slices"
)

// SettingEntry is one extra header or query parameter of a connection. A
// plain entry has Value. A secret entry has Secret, and the adapter reads
// the value from the secret items at the call.
type SettingEntry struct {
	Name   string
	Value  string
	Secret SecretRef
}

// ModelSettings is the read-only view of a ConnectionSpec that an adapter
// uses. It holds no secret value: each secret is a SecretRef. Entries are in
// the order of their names, so a request has the same bytes each time.
type ModelSettings struct {
	Format        string
	BaseURL       string
	Model         string
	UserAgent     string
	AuthNone      bool
	AuthHeader    string
	AuthPrefix    string
	AuthSecret    SecretRef
	Headers       []SettingEntry
	Query         []SettingEntry
	OutputField   string
	OutputMax     int64
	ContextTokens int64
	// ToolChoice is omit or auto. ToolParallel is omit, on or off.
	ToolChoice   string
	ToolParallel string
	// Transport is whole or stream. The empty value of the document is
	// whole.
	Transport     string
	ReasoningKeep []string
	// CacheMode is none, automatic or breakpoints. The empty value of the
	// document is none.
	CacheMode        string
	CacheTTL         string
	KeyHeaders       []string
	KeyBodyField     string
	KeyPrefix        string
	ProviderFields   map[string]any
	QuotaCodes       []string
	ContextCodes     []string
	WaitHeaders      []string
	RequestIDHeaders []string
}

// Settings returns the view of c for an adapter. Every slice and map is a
// copy.
func (c ConnectionSpec) Settings() ModelSettings {
	s := ModelSettings{
		Format:           c.format,
		Headers:          nil,
		Query:            nil,
		BaseURL:          c.BaseURL(),
		Model:            c.model,
		UserAgent:        c.userAgent,
		AuthNone:         c.auth.none,
		AuthHeader:       c.auth.header,
		AuthPrefix:       c.auth.prefix,
		AuthSecret:       c.auth.secret,
		OutputField:      c.outputTokens.field,
		OutputMax:        c.outputTokens.max,
		ContextTokens:    c.contextTokens,
		ToolChoice:       c.tools.choice,
		ToolParallel:     c.tools.parallel,
		Transport:        c.transport,
		ReasoningKeep:    slicesClone(c.reasoning.keep),
		CacheMode:        c.cache.mode,
		CacheTTL:         c.cache.ttl,
		KeyHeaders:       slicesClone(c.conversationKey.headers),
		KeyBodyField:     c.conversationKey.bodyField,
		KeyPrefix:        c.conversationKey.prefix,
		ProviderFields:   c.ProviderFields(),
		QuotaCodes:       slicesClone(c.errors.quota),
		ContextCodes:     slicesClone(c.errors.contextTooLong),
		WaitHeaders:      slicesClone(c.rateLimit.waitHeaders),
		RequestIDHeaders: slicesClone(c.requestIDHeaders),
	}

	for _, name := range slices.Sorted(maps.Keys(c.headers)) {
		e := c.headers[name]
		s.Headers = append(s.Headers, SettingEntry{Name: name, Value: derefString(e.value), Secret: e.secret})
	}

	for _, name := range slices.Sorted(maps.Keys(c.query)) {
		e := c.query[name]
		s.Query = append(s.Query, SettingEntry{Name: name, Value: derefString(e.value), Secret: e.secret})
	}

	return s
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}

	return *p
}
