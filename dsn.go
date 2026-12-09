// Package larabug reports errors from Go applications to LaraBug.
//
// This is the starting point of the SDK. So far it holds the DSN, the one
// value an application is configured with.
package larabug

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DSN is where reports go and the two keys they are sent with. It is the same
// DSN the other LaraBug SDKs use:
//
//	https://login-key:project-key@www.larabug.com/api/log
type DSN struct {
	// LoginKey identifies the account.
	LoginKey string
	// ProjectKey identifies the application within it.
	ProjectKey string
	// Endpoint is the address reports are posted to, without the keys.
	Endpoint string
}

// Errors ParseDSN returns. A caller can tell them apart with errors.Is.
var (
	ErrDSNEmpty      = errors.New("larabug: the DSN is empty")
	ErrDSNInvalid    = errors.New("larabug: the DSN is not a valid address")
	ErrDSNScheme     = errors.New("larabug: the DSN must start with http:// or https://")
	ErrDSNHost       = errors.New("larabug: the DSN has no host")
	ErrDSNLoginKey   = errors.New("larabug: the DSN has no login key")
	ErrDSNProjectKey = errors.New("larabug: the DSN has no project key")
)

// ParseDSN reads a DSN. Surrounding whitespace is ignored, since the value
// usually comes from an environment file.
func ParseDSN(value string) (DSN, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return DSN{}, ErrDSNEmpty
	}

	parsed, err := url.Parse(value)
	if err != nil {
		// The parse error can quote the address, keys included, so it is
		// not passed on.
		return DSN{}, ErrDSNInvalid
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return DSN{}, ErrDSNScheme
	}
	if parsed.Host == "" {
		return DSN{}, ErrDSNHost
	}

	loginKey := parsed.User.Username()
	if loginKey == "" {
		return DSN{}, ErrDSNLoginKey
	}
	projectKey, _ := parsed.User.Password()
	if projectKey == "" {
		return DSN{}, ErrDSNProjectKey
	}

	endpoint := url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: parsed.Path, RawQuery: parsed.RawQuery}

	return DSN{LoginKey: loginKey, ProjectKey: projectKey, Endpoint: endpoint.String()}, nil
}

// String shows where reports go without the keys, so a DSN that ends up in a
// log line or an error message gives nothing away.
func (d DSN) String() string {
	return fmt.Sprintf("DSN(%s, keys hidden)", d.Endpoint)
}

// GoString keeps the keys out of %#v as well.
func (d DSN) GoString() string {
	return d.String()
}
