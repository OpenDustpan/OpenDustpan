// Package providernet holds the installation settings of the outbound calls
// of profile providers: the private networks that a provider can reach, for
// each namespace, and the extra certificate authorities that each provider
// call trusts. It also holds the read of both that fails closed. The rules of
// the networks are in package egress, so that each connection check applies
// them; this package holds the settings so that the packages that link
// egress do not link the settings service.
package providernet

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/setting"
)

// The keys of the settings.
const (
	// SettingNetworks is the key of the private destinations that a profile
	// provider can reach, each with its namespaces. It is empty by default:
	// a provider then reaches public addresses only.
	SettingNetworks = "profileProviderNetworks"
	// SettingCACertificates is the key of the certificate authorities that
	// each provider call trusts in addition to the system roots. It is empty
	// by default.
	SettingCACertificates = "profileCACertificates"
)

// Bounds of the settings.
const (
	// MaxNetworksBytes is the longest value of SettingNetworks.
	MaxNetworksBytes = 8192
	// MaxCACertificatesBytes is the longest value of SettingCACertificates.
	// A change of the settings has a body of at most 16 KiB.
	MaxCACertificatesBytes = 12288
	// MaxCACertificates is the most certificates of SettingCACertificates.
	MaxCACertificates = 16
)

// ErrCACertificates is the error for a value of SettingCACertificates that
// ParseCACertificates does not accept.
var ErrCACertificates = errors.New("the value is not a base64 PEM bundle of CA certificates")

// ErrNoReader is the error of ReadConfig with no settings reader.
var ErrNoReader = errors.New("the provider settings have no reader")

// SettingDeclarations returns the declarations of the settings of the
// provider calls, for the settings resource of the installation. The database
// layer holds each one, and the static layer can lock each one. A change that
// opens a destination for a namespace, or that trusts a new certificate
// authority, reduces security and needs a fresh authentication.
func SettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingNetworks, Level: setting.LevelInstallation, Kind: setting.KindString, Default: "",
			Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: func(value string) error {
				if err := egress.CheckProviderNetworks(value); err != nil {
					return fmt.Errorf("check: %w", err)
				}

				return nil
			},
			// Fail closed: a value that does not parse counts as a wider
			// list.
			ReducesSecurity: egress.ProviderNetworksWiden,
			Doc: "The private destinations that a profile provider can reach: entries joined with a semicolon, " +
				"each a CIDR range or a host:port, then = and the namespace IDs joined with a comma, or * " +
				"for each namespace. Loopback and link-local addresses stay refused.",
			Limit: MaxNetworksBytes,
		},
		{
			Key: SettingCACertificates, Level: setting.LevelInstallation, Kind: setting.KindString, Default: "",
			Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: func(value string) error {
				if _, err := ParseCACertificates(value); err != nil {
					return fmt.Errorf("check: %w", err)
				}

				return nil
			},
			ReducesSecurity: caReduceSecurity,
			Doc: "The certificate authorities that each profile provider call trusts in addition to the system " +
				"roots: a PEM bundle of CA certificates, encoded with base64 on one line.",
			Limit: MaxCACertificatesBytes,
		},
	}
}

// caReduceSecurity reports whether next trusts a certificate that old does
// not trust. Fail closed: a value that does not parse counts as a reduction.
func caReduceSecurity(old, next string) bool {
	o, err := ParseCACertificates(old)
	if err != nil {
		return true
	}

	n, err := ParseCACertificates(next)
	if err != nil {
		return true
	}

	for _, c := range n {
		if !slices.ContainsFunc(o, func(k *x509.Certificate) bool { return bytes.Equal(k.Raw, c.Raw) }) {
			return true
		}
	}

	return false
}

// ParseCACertificates parses the value of SettingCACertificates: a PEM
// bundle, encoded with standard base64 on one line. An empty value has no
// certificate. It refuses, with ErrCACertificates, a value that is not base64,
// a block that is not a CERTIFICATE (for example a private key), text outside
// the blocks, a certificate that does not parse, a certificate that is not a
// CA, and more than MaxCACertificates certificates. The message never holds a
// part of the value.
func ParseCACertificates(value string) ([]*x509.Certificate, error) {
	if value == "" {
		return nil, nil
	}

	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%w: the base64 does not decode", ErrCACertificates)
	}

	var out []*x509.Certificate

	for rest := raw; len(bytes.TrimSpace(rest)) > 0; {
		c, next, err := parseCABlock(rest)
		if err != nil {
			return nil, err
		}

		if out = append(out, c); len(out) > MaxCACertificates {
			return nil, fmt.Errorf("%w: the bundle has more than %d certificates", ErrCACertificates,
				MaxCACertificates)
		}

		rest = next
	}

	return out, nil
}

// parseCABlock parses the first PEM block of rest as a CA certificate, and
// returns the text after it.
func parseCABlock(rest []byte) (*x509.Certificate, []byte, error) {
	// pem.Decode skips text before a block. Refuse that text here, so that
	// the bundle holds nothing that a reader does not see.
	start := bytes.Index(rest, []byte("-----BEGIN "))
	if start < 0 || len(bytes.TrimSpace(rest[:start])) > 0 {
		return nil, nil, fmt.Errorf("%w: the bundle holds text that is not a PEM block", ErrCACertificates)
	}

	block, next := pem.Decode(rest[start:])
	if block == nil {
		return nil, nil, fmt.Errorf("%w: a PEM block does not decode", ErrCACertificates)
	}

	if block.Type != "CERTIFICATE" || len(block.Headers) > 0 {
		return nil, nil, fmt.Errorf("%w: a block is not a CERTIFICATE", ErrCACertificates)
	}

	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: a certificate does not parse", ErrCACertificates)
	}

	if !c.BasicConstraintsValid || !c.IsCA {
		return nil, nil, fmt.Errorf("%w: a certificate is not a CA certificate", ErrCACertificates)
	}

	return c, next, nil
}

// Read reads the effective values of the settings of the installation. The
// settings service implements it.
type Read interface {
	// Effective returns the setting key of scope as consumers read it: the
	// effective value and its source.
	Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error)
}

// The settings service of the installation implements Read.
var _ Read = (*setting.Service)(nil)

// Config is what a provider call reads from the settings.
type Config struct {
	// Networks is the value of the provider networks, which
	// egress.CheckProviderDial reads. An empty value opens no private
	// destination.
	Networks string
	// CACertificates are the certificate authorities that a call trusts in
	// addition to the system roots.
	CACertificates []*x509.Certificate
}

// ReadConfig reads both settings through read. It fails closed: on a read
// error, a missing reader or a value that does not parse, it returns the
// error and a Config that opens no private destination and trusts no extra
// certificate authority.
func ReadConfig(ctx context.Context, read Read) (Config, error) {
	closed := Config{Networks: "", CACertificates: nil}

	if read == nil {
		return closed, ErrNoReader
	}

	// A nil settings service in the interface is not a nil interface, and its
	// Effective panics. Refuse it as no reader.
	if svc, ok := read.(*setting.Service); ok && svc == nil {
		return closed, ErrNoReader
	}

	scope := setting.InstallationScope()

	networks, err := read.Effective(ctx, scope, SettingNetworks)
	if err != nil {
		return closed, fmt.Errorf("read %s: %w", SettingNetworks, err)
	}

	cas, err := read.Effective(ctx, scope, SettingCACertificates)
	if err != nil {
		return closed, fmt.Errorf("read %s: %w", SettingCACertificates, err)
	}

	// Defense in depth: the settings service checks a value when a person
	// saves it. These parses stay so that a value from the static layer, a
	// restored backup or another version cannot open more.
	if checkErr := egress.CheckProviderNetworks(networks.Value); checkErr != nil {
		return closed, fmt.Errorf("parse %s: %w", SettingNetworks, checkErr)
	}

	c, err := ParseCACertificates(cas.Value)
	if err != nil {
		return closed, fmt.Errorf("parse %s: %w", SettingCACertificates, err)
	}

	return Config{Networks: networks.Value, CACertificates: c}, nil
}
