// Package urlshape holds the rules for an HTTPS address this issuer fetches:
// a client's metadata document (its `client_id`) and a client's `jwks_uri`.
// Both are held to the same shape, so it is written once.
package urlshape

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Parse reads raw and refuses the shapes that are URLs but must not be
// fetched: no host, credentials, a fragment, no path component (a bare origin
// names a site, not a resource) and dot segments (a second spelling of another
// address). what names the thing in the error, "client document" or
// "jwks_uri". The scheme is the caller's to check.
func Parse(what, raw string) (*url.URL, error) {
	target, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%q is not a URL: %w", raw, err)
	}
	if target.Host == "" {
		return nil, fmt.Errorf("%q names no host", raw)
	}
	if target.User != nil {
		return nil, errors.New("a " + what + " URL carries no credentials")
	}
	if target.Fragment != "" {
		return nil, errors.New("a " + what + " URL carries no fragment")
	}
	if target.Path == "" || target.Path == "/" {
		return nil, fmt.Errorf("a %s URL has a path component; %q names only an origin", what, raw)
	}
	for _, segment := range strings.Split(target.EscapedPath(), "/") {
		switch strings.ToLower(segment) {
		case ".", "..", "%2e", "%2e%2e", ".%2e", "%2e.":
			return nil, fmt.Errorf("a %s URL has no dot segments; %q has %q", what, raw, segment)
		}
	}
	return target, nil
}
