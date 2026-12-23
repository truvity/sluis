package issuer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/truvity/sluis/internal/egress"
)

// keySite is a test jwks_uri: what it answers can be changed between asks.
type keySite struct {
	mu     sync.Mutex
	status int
	body   []byte
	header http.Header
	asked  atomic.Int32
}

func (k *keySite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.asked.Add(1)

	k.mu.Lock()
	defer k.mu.Unlock()

	for name, values := range k.header {
		w.Header()[name] = values
	}

	if k.status == http.StatusFound {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
		return
	}

	w.WriteHeader(k.status)
	_, _ = w.Write(k.body)
}

func (k *keySite) answer(status int, body []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.status, k.body = status, body
}

func (k *keySite) serve(t *testing.T, keys ...jose.JSONWebKey) {
	t.Helper()
	k.answer(http.StatusOK, jwkSetJSON(t, keys...))
}

func jwkSetJSON(t *testing.T, keys ...jose.JSONWebKey) []byte {
	t.Helper()

	raw, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	return key
}

func ecJWK(t *testing.T, kid string) jose.JSONWebKey {
	t.Helper()

	return jose.JSONWebKey{Key: &ecKey(t).PublicKey, KeyID: kid, Algorithm: "ES256", Use: "sig"}
}

// clock is a time a test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// keysAt is a resolver over a test site, trusting its certificate and
// otherwise as built, with a clock the test moves.
func keysAt(t *testing.T, site http.Handler) (*clientKeys, string, *testClock) {
	t.Helper()

	srv := httptest.NewTLSServer(site)
	t.Cleanup(srv.Close)

	resolver := newClientKeys(egress.Public)
	resolver.fetch.Transport = srv.Client().Transport
	resolver.backoff = time.Millisecond
	clock := &testClock{now: time.Now()}
	resolver.now = clock.Now

	return resolver, srv.URL + "/jwks.json", clock
}

// want asks for kid at uri, and fails unless it is found, or not, as ok says.
func want(t *testing.T, resolver *clientKeys, uri, kid string, ok bool) {
	t.Helper()

	if !ok {
		_ = refusalFor(t, resolver, uri, kid)
		return
	}

	key, err := resolver.Key(t.Context(), "portal", uri, kid)
	switch {
	case err != nil:
		t.Fatalf("kid %q: %v, want the key", kid, err)
	case key.KeyID != kid:
		t.Fatalf("kid %q: got the key %q", kid, key.KeyID)
	}
}

// refusalFor is why kid at uri is refused.
func refusalFor(t *testing.T, resolver *clientKeys, uri, kid string) error {
	t.Helper()

	_, err := resolver.Key(t.Context(), "portal", uri, kid)
	if err == nil {
		t.Fatalf("kid %q: got a key, want a refusal", kid)
	}

	return err
}

func asked(t *testing.T, site *keySite, n int32) {
	t.Helper()

	if got := site.asked.Load(); got != n {
		t.Fatalf("the site was asked %d times, want %d", got, n)
	}
}

func TestAKeySetIsCachedAndAnUnknownKidRefetchesItAtMostOnceEveryThirtySeconds(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "day-1"))
	resolver, uri, clock := keysAt(t, site)

	want(t, resolver, uri, "day-1", true)
	want(t, resolver, uri, "day-1", true)
	asked(t, site, 1)

	// A new key works at once, well inside the cached set's life.
	site.serve(t, ecJWK(t, "day-1"), ecJWK(t, "day-2"))
	want(t, resolver, uri, "day-2", true)
	asked(t, site, 2)

	// A caller inventing kids gets no further fetch for thirty seconds.
	for i := range 20 {
		want(t, resolver, uri, "made-up-"+strconv.Itoa(i), false)
	}
	asked(t, site, 2)

	clock.add(clientKeysRefetchEvery - time.Second)
	want(t, resolver, uri, "made-up", false)
	asked(t, site, 2)

	clock.add(time.Second)
	want(t, resolver, uri, "made-up", false)
	want(t, resolver, uri, "made-up-too", false)
	asked(t, site, 3)

	// An assertion with no kid is refused and asks nothing.
	want(t, resolver, uri, "", false)
	asked(t, site, 3)
}

// The ceiling bounds how long a withdrawn key still works, whatever the site
// asks for; the floor bounds how often it is asked.
func TestAWithdrawnKeyStopsWorkingAtTheCeiling(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		header string
		life   time.Duration
	}{
		"no header":        {"", clientKeysCacheMax},
		"a day":            {"max-age=86400", clientKeysCacheMax},
		"five minutes":     {"public, max-age=300", 5 * time.Minute},
		"no-store":         {"no-store", clientKeysCacheMin},
		"under the floor":  {"max-age=1", clientKeysCacheMin},
		"an absurd number": {"max-age=9223372036854775807", clientKeysCacheMax},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			site := &keySite{}
			if tc.header != "" {
				site.header = http.Header{"Cache-Control": {tc.header}}
			}
			site.serve(t, ecJWK(t, "old"))
			resolver, uri, clock := keysAt(t, site)

			want(t, resolver, uri, "old", true)
			site.serve(t, ecJWK(t, "new"))

			clock.add(tc.life - time.Second)
			want(t, resolver, uri, "old", true)
			asked(t, site, 1)

			clock.add(2 * time.Second)
			want(t, resolver, uri, "old", false)
			asked(t, site, 2)
		})
	}
}

func TestAFetchedSetWithAnyBadKeyIsRefusedWhole(t *testing.T) {
	t.Parallel()

	good := ecJWK(t, "good")
	private := ecKey(t)

	weak, err := rsa.GenerateKey(rand.Reader, 1024) //nolint:gosec // the refusal of a small key is what is tested
	if err != nil {
		t.Fatal(err)
	}

	withMember := func(name, value string) []byte {
		var set map[string][]map[string]any
		if err := json.Unmarshal(jwkSetJSON(t, good), &set); err != nil {
			t.Fatal(err)
		}
		set["keys"][0][name] = value
		raw, err := json.Marshal(set)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	many := make([]jose.JSONWebKey, 0, clientKeysMax+1)
	many = append(many, good)
	for i := range clientKeysMax {
		many = append(many, ecJWK(t, "k"+strconv.Itoa(i)))
	}

	for name, tc := range map[string]struct {
		body []byte
		want string
	}{
		"a private key": {
			jwkSetJSON(t, good, jose.JSONWebKey{Key: private, KeyID: "p", Algorithm: "ES256"}), "private material",
		},
		"a private factor and no d": {withMember("p", "AQAB"), "private material"},
		"a symmetric key": {
			jwkSetJSON(t, good, jose.JSONWebKey{Key: []byte("0123456789012345"), KeyID: "s", Algorithm: "HS256"}), "private material",
		},
		"a kid twice": {jwkSetJSON(t, good, good), "named twice"},
		"no kid":      {jwkSetJSON(t, good, ecJWK(t, "")), "has no kid"},
		"a weak RSA key": {
			jwkSetJSON(t, good, jose.JSONWebKey{Key: &weak.PublicKey, KeyID: "w", Algorithm: "RS256"}), "at least 2048",
		},
		"an alg the key cannot sign": {
			jwkSetJSON(t, good, jose.JSONWebKey{Key: &ecKey(t).PublicKey, KeyID: "a", Algorithm: "RS256"}), "needs an RSA key",
		},
		"an algorithm not accepted": {
			jwkSetJSON(t, good, jose.JSONWebKey{Key: &ecKey(t).PublicKey, KeyID: "a", Algorithm: "ES384"}), "is not one of",
		},
		"an encryption key": {
			jwkSetJSON(t, good, jose.JSONWebKey{Key: &ecKey(t).PublicKey, KeyID: "e", Algorithm: "ES256", Use: "enc"}), "for signatures",
		},
		"seventeen keys": {jwkSetJSON(t, many...), "17 keys, at most 16"},
		"no keys":        {[]byte(`{"keys":[]}`), "at least one"},
		"not JSON":       {[]byte(`<html>`), "not a JSON Web Key Set"},
		"too large":      {[]byte(`{"keys":[],"pad":"` + strings.Repeat("x", clientKeysMaxBytes) + `"}`), "larger than"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			site := &keySite{}
			site.answer(http.StatusOK, tc.body)
			resolver, uri, _ := keysAt(t, site)

			err := refusalFor(t, resolver, uri, "good")
			if !strings.Contains(err.Error(), tc.want) || errors.Is(err, errTransient) {
				t.Errorf("err = %v, want a refusal that says %q", err, tc.want)
			}
			asked(t, site, 1)
		})
	}
}

func TestSixteenKeysAreAccepted(t *testing.T) {
	t.Parallel()

	keys := make([]jose.JSONWebKey, 0, clientKeysMax)
	for i := range clientKeysMax {
		keys = append(keys, ecJWK(t, "k"+strconv.Itoa(i)))
	}

	site := &keySite{}
	site.serve(t, keys...)
	resolver, uri, _ := keysAt(t, site)

	want(t, resolver, uri, "k15", true)
}

func TestAKeySetIsServedStaleOnlyWhileTheSiteCannotBeReachedAndForAnHour(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "k1"))
	resolver, uri, clock := keysAt(t, site)

	want(t, resolver, uri, "k1", true)

	site.answer(http.StatusBadGateway, nil)
	clock.add(clientKeysCacheMax + time.Second)
	want(t, resolver, uri, "k1", true)
	asked(t, site, 3) // the failed refresh, retried once

	// The failure is remembered: the stale set is served without asking.
	want(t, resolver, uri, "k1", true)
	want(t, resolver, uri, "k2", false)
	asked(t, site, 3)

	// An hour past the expiry, and not after.
	clock.add(clientKeysStaleFor - 2*time.Second)
	want(t, resolver, uri, "k1", true)
	clock.add(2 * time.Second)
	want(t, resolver, uri, "k1", false)
}

func TestAnUnreachableSiteWithNothingCachedIsRefusedAndRemembered(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.answer(http.StatusInternalServerError, nil)
	resolver, uri, clock := keysAt(t, site)

	if err := refusalFor(t, resolver, uri, "k1"); !errors.Is(err, errTransient) {
		t.Errorf("err = %v, want a transient one", err)
	}
	want(t, resolver, uri, "k1", false)
	asked(t, site, 2)

	site.serve(t, ecJWK(t, "k1"))
	clock.add(clientKeysRefetchEvery)
	want(t, resolver, uri, "k1", true)
	asked(t, site, 3)
}

// A 4xx other than 429, a redirect and an invalid set are the site's answer: the set it
// served before is dropped, not used past it.
func TestARefusalIsNeverServedStale(t *testing.T) {
	t.Parallel()

	for name, status := range map[string]int{
		"not found":  http.StatusNotFound,
		"a redirect": http.StatusFound, "an invalid set": http.StatusOK, "no content": http.StatusNoContent,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			site := &keySite{}
			site.serve(t, ecJWK(t, "k1"))
			resolver, uri, clock := keysAt(t, site)

			want(t, resolver, uri, "k1", true)

			site.answer(status, []byte(`{"keys":[]}`))
			clock.add(clientKeysCacheMax + time.Second)
			want(t, resolver, uri, "k1", false)
			asked(t, site, 2) // not retried, and no redirect followed

			// Nor once the site then only fails.
			site.answer(http.StatusBadGateway, nil)
			clock.add(clientKeysRefetchEvery)
			want(t, resolver, uri, "k1", false)
		})
	}
}

// A site that limits its callers has not withdrawn its keys.
func TestARateLimitedSiteIsCoveredByTheStaleSet(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "k1"))
	resolver, uri, clock := keysAt(t, site)

	want(t, resolver, uri, "k1", true)

	site.answer(http.StatusTooManyRequests, nil)
	clock.add(clientKeysCacheMax + time.Second)
	want(t, resolver, uri, "k1", true)
}

// A connection dropped is a transport failure, retried once and covered.
func TestADroppedConnectionIsRetriedAndCoveredByTheStaleSet(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "k1"))
	var drop atomic.Bool
	var dropped atomic.Int32
	resolver, uri, clock := keysAt(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if drop.Load() {
			dropped.Add(1)
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		site.ServeHTTP(w, r)
	}))

	want(t, resolver, uri, "k1", true)
	drop.Store(true)
	clock.add(clientKeysCacheMax + time.Second)
	want(t, resolver, uri, "k1", true)
	if dropped.Load() < 2 {
		t.Errorf("dropped %d requests, want the retry too", dropped.Load())
	}
}

func TestAKeySetAtAPrivateAddressIsNotFetched(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "k1"))
	srv := httptest.NewTLSServer(site)
	t.Cleanup(srv.Close)

	resolver := newClientKeys(egress.Public)

	_, err := resolver.Key(t.Context(), "portal", srv.URL+"/jwks.json", "k1")
	if !errors.Is(err, egress.ErrBlocked) || errors.Is(err, errTransient) {
		t.Fatalf("err = %v, want the address blocked, and not as a transport failure", err)
	}
	asked(t, site, 0)
}

func TestACertificateThatDoesNotVerifyIsARefusal(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "k1"))
	srv := httptest.NewTLSServer(site)
	t.Cleanup(srv.Close)

	// The address guard is lifted and the test server's certificate is not
	// trusted.
	resolver := newClientKeys(egress.Development)

	_, err := resolver.Key(t.Context(), "portal", srv.URL+"/jwks.json", "k1")
	if err == nil || errors.Is(err, errTransient) {
		t.Fatalf("err = %v, want a refusal", err)
	}
}

func TestConcurrentLookupsShareOneFetch(t *testing.T) {
	t.Parallel()

	site := &keySite{}
	site.serve(t, ecJWK(t, "k1"))
	release := make(chan struct{})
	arrived := make(chan struct{}, 64)
	resolver, uri, _ := keysAt(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		site.ServeHTTP(w, r)
	}))

	// The caller that starts the fetch gives up; the fetch goes on for the
	// others.
	first, giveUp := context.WithCancel(t.Context())
	gone := make(chan error, 1)
	go func() {
		_, err := resolver.Key(first, "portal", uri, "k1")
		gone <- err
	}()
	<-arrived
	giveUp()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up got %v", err)
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := resolver.Key(t.Context(), "portal", uri, "k1"); err != nil {
				t.Errorf("Key: %v", err)
			}
		}()
	}
	close(release)
	wg.Wait()
	asked(t, site, 1)
}

func TestAKeyOfAnotherAddressNeverMatches(t *testing.T) {
	t.Parallel()

	mine, theirs := &keySite{}, &keySite{}
	mine.serve(t, ecJWK(t, "mine"))
	theirs.serve(t, ecJWK(t, "theirs"))

	mux := http.NewServeMux()
	mux.Handle("/jwks.json", mine)
	mux.Handle("/theirs.json", theirs)
	resolver, uri, _ := keysAt(t, mux)
	other := strings.Replace(uri, "/jwks.json", "/theirs.json", 1)

	want(t, resolver, uri, "mine", true)
	want(t, resolver, other, "theirs", true)
	want(t, resolver, uri, "theirs", false)
	want(t, resolver, other, "mine", false)
}
