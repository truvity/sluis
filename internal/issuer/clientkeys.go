package issuer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/truvity/sluis/internal/egress"
	"github.com/truvity/sluis/policy"
	"github.com/truvity/sluis/storage/logattr"
)

// A `private_key_jwt` client that names its keys by `jwks_uri` (RFC 7591 2),
// so that a relying party which changes its signing key often needs no policy
// change each time.
//
// Whoever controls the address can authenticate as the client, so the address
// is the policy's alone (never a caller's) and should be the client's own
// host. What is fetched is untrusted: every key passes the rules of an inline
// `jwks` ([policy.ClientJWKS.CheckedKeys]), and one bad key, or any private
// material, refuses the whole set. A set that is partly wrong is a site that
// is not doing what its author thinks, and picking the good keys out of it
// would hide that.
//
// A set is cached per address for its `max-age`, held between
// [clientKeysCacheMin] and [clientKeysCacheMax]. The ceiling is short because
// it is how long a withdrawn key still works. A `kid` the cached set does not
// hold refetches it, at most once per [clientKeysRefetchEvery], so a new key
// works at once and a caller that invents kids cannot make this process hammer
// the site. A failure is remembered as long.
//
// Nothing is fetched at start-up, and a client's failure is its own.
const (
	// clientKeysMax is how many keys a fetched set may hold. More than the
	// inline [policy.MaxClientKeys]: a site that rotates daily publishes
	// several days of keys.
	clientKeysMax = 16
	// clientKeysMaxBytes is what is read of a set before it is refused.
	clientKeysMaxBytes = 64 << 10
	// clientKeysFetchTimeout bounds one attempt, connection to last byte.
	clientKeysFetchTimeout = 10 * time.Second
	// clientKeysCacheMin and clientKeysCacheMax bound what the site's
	// `Cache-Control` may ask for; with none, the ceiling is used.
	clientKeysCacheMin = time.Minute
	clientKeysCacheMax = 10 * time.Minute
	// clientKeysRefetchEvery is the least time between two refetches for an
	// unknown `kid`, and how long a failed fetch is not tried again.
	clientKeysRefetchEvery = 30 * time.Second
	// clientKeysStaleFor is how long past its expiry a set may still be used,
	// and only while refreshing it fails on the transport.
	clientKeysStaleFor = time.Hour
)

// errUnknownKid is a `kid` the client's set does not hold.
var errUnknownKid = errors.New("the assertion names no key of the client's jwks_uri")

// clientKeys resolves the keys of clients that name a `jwks_uri`.
type clientKeys struct {
	fetch *http.Client
	now   func() time.Time
	log   *slog.Logger
	// backoff is the pause before the single retry; a field so tests need not
	// wait.
	backoff time.Duration

	mu sync.Mutex
	// sets is one entry per address. The addresses are the policy's, so the
	// map does not grow with what callers send.
	sets map[string]*keySetEntry
}

// keySetEntry is what is known of one address. Every field is read and written
// under [clientKeys.mu].
type keySetEntry struct {
	// keys is the last set that validated, and until when it is fresh. A
	// refusal from the site drops it.
	keys  []jose.JSONWebKey
	until time.Time
	// err is how the last fetch failed, nil when it did not; failedAt is when.
	err      error
	failedAt time.Time
	// refetchedAt is when an unknown kid last refetched a fresh set.
	refetchedAt time.Time
	// inflight is closed when the fetch now running ends; nil when none is.
	inflight chan struct{}
}

func (e *keySetEntry) find(kid string) (*jose.JSONWebKey, bool) {
	for i := range e.keys {
		if e.keys[i].KeyID == kid {
			key := e.keys[i]
			return &key, true
		}
	}
	return nil, false
}

// newClientKeys builds a resolver that connects under network. Like the client
// document fetch, it follows no redirect: a redirect would move the trust the
// policy put in one address to another.
func newClientKeys(network egress.Policy) *clientKeys {
	return &clientKeys{
		now:     time.Now,
		log:     slog.Default(),
		backoff: documentRetryBackoff,
		fetch: &http.Client{
			Timeout:   clientKeysFetchTimeout,
			Transport: network.Transport(),
			CheckRedirect: func(req *http.Request, _ []*http.Request) error {
				return fmt.Errorf("%w: the jwks_uri redirected to %s", errRedirected, req.URL.Redacted())
			},
		},
		sets: map[string]*keySetEntry{},
	}
}

// Key returns the key of the set at uri whose `kid` is exactly kid. clientID
// only names the client in the log.
func (c *clientKeys) Key(ctx context.Context, clientID, uri, kid string) (*jose.JSONWebKey, error) {
	if kid == "" {
		return nil, errors.New("the assertion has no kid, which a client with a jwks_uri must send")
	}

	c.mu.Lock()
	e := c.sets[uri]
	if e == nil {
		e = &keySetEntry{}
		c.sets[uri] = e
	}

	now := c.now()
	fresh := e.keys != nil && now.Before(e.until)
	if fresh {
		if key, ok := e.find(kid); ok {
			c.mu.Unlock()
			return key, nil
		}
	}

	done := e.inflight
	if done == nil {
		failedLately := e.err != nil && now.Sub(e.failedAt) < clientKeysRefetchEvery
		refetchedLately := fresh && !e.refetchedAt.IsZero() && now.Sub(e.refetchedAt) < clientKeysRefetchEvery
		if !failedLately && !refetchedLately {
			if fresh {
				e.refetchedAt = now
			}
			done = make(chan struct{})
			e.inflight = done
			// Every caller waiting on this address shares the fetch, so it
			// must not end because the one that started it went away. Its own
			// timeouts bound it, and each caller still gives up with its own
			// context.
			go c.refresh(context.WithoutCancel(ctx), e, uri, done)
		}
	}
	c.mu.Unlock()

	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for the keys at the jwks_uri: %w", ctx.Err())
		}
	}

	return c.answer(ctx, clientID, uri, kid, e)
}

// answer is what the entry says now: the fresh set, or an old one inside its
// stale window while the site cannot be reached.
func (c *clientKeys) answer(ctx context.Context, clientID, uri, kid string, e *keySetEntry) (*jose.JSONWebKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if e.keys != nil {
		now := c.now()
		switch {
		case now.Before(e.until):
			if key, ok := e.find(kid); ok {
				return key, nil
			}
		case errors.Is(e.err, errTransient) && now.Before(e.until.Add(clientKeysStaleFor)):
			if key, ok := e.find(kid); ok {
				c.log.WarnContext(ctx, "using a stale client key set: the jwks_uri could not be reached",
					logattr.SafeString("client", clientID), logattr.SafeString("jwks_host", hostOf(uri)),
					logattr.SafeError("error", e.err))
				return key, nil
			}
		}
	}
	if e.err != nil {
		return nil, e.err
	}
	return nil, errUnknownKid
}

// refresh fetches the set at uri into e, and closes done.
func (c *clientKeys) refresh(ctx context.Context, e *keySetEntry, uri string, done chan struct{}) {
	// The life of a set is counted from before it was asked for, so that a
	// slow answer never lengthens it.
	asked := c.now()
	keys, life, err := c.loadWithRetry(ctx, uri)

	c.mu.Lock()
	defer c.mu.Unlock()

	if err == nil {
		e.keys, e.until = keys, asked.Add(life)
		e.err, e.failedAt = nil, time.Time{}
	} else {
		if !errors.Is(err, errTransient) {
			// The site answered, and its answer is not a usable set: what it
			// served before is no longer what it says.
			e.keys, e.until = nil, time.Time{}
		}
		e.err, e.failedAt = err, c.now()
	}
	e.inflight = nil
	close(done)
}

// loadWithRetry is [clientKeys.load] with one retry of a transient failure.
func (c *clientKeys) loadWithRetry(ctx context.Context, uri string) ([]jose.JSONWebKey, time.Duration, error) {
	keys, life, err := c.load(ctx, uri)
	if err == nil || !errors.Is(err, errTransient) {
		return keys, life, err
	}
	time.Sleep(c.backoff)
	return c.load(ctx, uri)
}

// load fetches and validates one set.
func (c *clientKeys) load(ctx context.Context, uri string) ([]jose.JSONWebKey, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, clientKeysFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("jwks_uri request: %w", err)
	}
	req.Header.Set("Accept", "application/jwk-set+json, application/json")

	resp, err := c.fetch.Do(req)
	if err != nil {
		if transportFailure(err) {
			err = fmt.Errorf("%w: %w", errTransient, err)
		}
		return nil, 0, fmt.Errorf("fetch the jwks_uri: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		kind := errRefused
		// A 429 says to come back later, and nothing about the keys.
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			kind = errTransient
		}
		return nil, 0, fmt.Errorf("%w: the jwks_uri answered %s", kind, resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, clientKeysMaxBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: read the jwks_uri: %w", errTransient, err)
	}
	if len(body) > clientKeysMaxBytes {
		return nil, 0, fmt.Errorf("the set at the jwks_uri is larger than %d bytes", clientKeysMaxBytes)
	}

	var set policy.ClientJWKS
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, 0, fmt.Errorf("the set at the jwks_uri is not a JSON Web Key Set: %w", err)
	}
	keys, err := set.CheckedKeys(clientKeysMax)
	if err != nil {
		return nil, 0, fmt.Errorf("the set at the jwks_uri: %w", err)
	}

	return keys, lifetimeWithin(resp.Header, clientKeysCacheMax, clientKeysCacheMin, clientKeysCacheMax), nil
}

// transportFailure says a request failed on the way, and not because of what
// is at the other end: a redirect, a refused address, a certificate that does
// not verify and a name that does not exist are answers, so they are neither
// retried nor covered by an old set.
func transportFailure(err error) bool {
	if errors.Is(err, errRedirected) || errors.Is(err, egress.ErrBlocked) {
		return false
	}
	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) {
		return false
	}
	var name *net.DNSError
	return !errors.As(err, &name) || !name.IsNotFound
}
