package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/truvity/sluis/tokens"
)

// These tests are about one failure: `sluisctl login` as a second person under
// the same operating-system account left every credential cache serving the
// FIRST person's entries until they expired, while new mints used the second
// person's session. Every cache is keyed by who is signed in, so another
// subject is a miss and the same subject still hits.

// identityIssuer answers the refresh and the exchanges with tokens that name
// the sign-in they were minted for, so a test can tell whose credential it was
// handed. It counts the exchanges.
type identityIssuer struct {
	URL       string
	exchanges atomic.Int32
}

func newIdentityIssuer(t *testing.T) *identityIssuer {
	t.Helper()
	f := &identityIssuer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") == "refresh_token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "signin-" + r.Form.Get("refresh_token"), "refresh_token": r.Form.Get("refresh_token"), "expires_in": 3600,
			})
			return
		}
		f.exchanges.Add(1)
		subject := r.Form.Get("subject_token")
		if r.Form.Get("requested_token_type") == tokens.TypeCloudflareToken {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issued_token_type": tokens.TypeCloudflareToken, "token_type": "N_A",
				"expires_on":   time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
				"access_token": "cf-" + subject, "token": "cf-" + subject,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "for-" + subject, "expires_in": 900})
	}))
	t.Cleanup(server.Close)
	f.URL = server.URL

	return f
}

// signInAs replaces the issuer's session the way `login` does: the file is
// overwritten, whoever it held before.
func signInAs(t *testing.T, issuer, subject string) {
	t.Helper()
	err := saveSession(issuer, Session{RefreshToken: "refresh-" + subject, Subject: subject, Email: subject + "@example.com"})
	if err != nil {
		t.Fatalf("sign in as %s: %v", subject, err)
	}
}

func identityConfig(t *testing.T, issuer string) Config {
	t.Helper()
	cfg, err := loadConfig(issuer, "")
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}

	return cfg
}

// A different subject is a different identity, the same subject is the same
// one, and the issuer is part of it.
func TestCacheIdentitySeparatesSubjects(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	cfg := identityConfig(t, issuer.URL)

	signInAs(t, issuer.URL, "ada")
	ada := cacheIdentity(cfg)
	signInAs(t, issuer.URL, "grace")
	grace := cacheIdentity(cfg)
	signInAs(t, issuer.URL, "ada")

	if ada == "" || grace == "" || ada == grace {
		t.Fatalf("identities %q and %q for two subjects, want two distinct non-empty ones", ada, grace)
	}
	if again := cacheIdentity(cfg); again != ada {
		t.Fatalf("the same subject came out as %q then %q; nothing would ever hit", ada, again)
	}
	other := cfg
	other.Issuer += ".other"
	if cacheIdentity(other) == ada {
		t.Fatal("the same subject at another issuer shares an identity")
	}
}

// With nobody to key by there is no cache at all: not a shared one.
func TestCacheIdentityIsEmptyWithoutASubject(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	cfg := identityConfig(t, issuer.URL)

	if err := saveSession(issuer.URL, Session{RefreshToken: "refresh-anonymous"}); err != nil {
		t.Fatal(err)
	}
	if id := cacheIdentity(cfg); id != "" {
		t.Fatalf("a session naming nobody has identity %q, want none", id)
	}
	if err := os.Remove(mustSessionPath(t, issuer.URL)); err != nil {
		t.Fatal(err)
	}
	if id := cacheIdentity(cfg); id != "" {
		t.Fatalf("no session has identity %q, want none", id)
	}

	if _, err := kubeCachePath(testIssuer, testClientID, "", testAudience); err == nil {
		t.Error("kubeCachePath named a file for no identity")
	}
	if _, err := awsCachePath(testIssuer, "", "aws:1:power", "arn"); err == nil {
		t.Error("awsCachePath named a file for no identity")
	}
	if _, err := r2CachePath(testIssuer, testClientID, "", testAudience); err == nil {
		t.Error("r2CachePath named a file for no identity")
	}
	if _, err := cloudflareCachePath(testIssuer, testClientID, "", "dns-example", 0); err == nil {
		t.Error("cloudflareCachePath named a file for no identity")
	}
}

func mustSessionPath(t *testing.T, issuer string) string {
	t.Helper()
	path, err := sessionPath(issuer)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

// A job has no session: it is keyed by its repository, so one job's entries
// are not another's.
func TestCacheIdentityOfAJobIsItsRepository(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envGitHubTokenURL, "https://token.example/request")
	t.Setenv(envGitHubTokenGrant, "the-grant")
	cfg := Config{Issuer: testIssuer, ClientID: testClientID}

	t.Setenv("GITHUB_REPOSITORY", "acme/one")
	one := cacheIdentity(cfg)
	t.Setenv("GITHUB_REPOSITORY", "acme/two")
	two := cacheIdentity(cfg)

	if one == "" || two == "" || one == two {
		t.Fatalf("job identities %q and %q, want two distinct non-empty ones", one, two)
	}
}

// Every cache kind: an entry written as one subject is a miss once the
// session is another subject's (same issuer), and a hit again for the first.
func TestEveryCacheMissesForAnotherSubjectAndHitsForTheSame(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	cfg := identityConfig(t, issuer.URL)
	const audience = "aws:1:power"
	role, err := roleFromAudience(audience)
	if err != nil {
		t.Fatalf("roleFromAudience: %v", err)
	}
	soon := time.Now().Add(time.Hour)

	type kind struct {
		name  string
		path  func(identity string) (string, error)
		write func(path string) error
		hit   func(path string) bool
	}
	kinds := []kind{
		{
			"aws",
			func(id string) (string, error) { return awsCachePath(cfg.Issuer, id, audience, role) },
			func(p string) error {
				return writeAWSCache(p, tokens.Credentials{AccessKeyID: "A", SecretAccessKey: "B", Expires: soon})
			},
			func(p string) bool { _, ok := readAWSCache(p); return ok },
		},
		{
			"kube",
			func(id string) (string, error) { return kubeCachePath(cfg.Issuer, cfg.ClientID, id, "k8s:one") },
			func(p string) error { return writeKubeCache(p, tokens.Token{AccessToken: "t", Expires: soon}) },
			func(p string) bool { _, ok := readKubeCache(p); return ok },
		},
		{
			"r2",
			func(id string) (string, error) { return r2CachePath(cfg.Issuer, cfg.ClientID, id, "r2-broker") },
			func(p string) error { return writeR2Cache(p, tokens.Token{AccessToken: "t", Expires: soon}) },
			func(p string) bool { _, ok := readR2Cache(p); return ok },
		},
		{
			"cloudflare",
			func(id string) (string, error) {
				return cloudflareCachePath(cfg.Issuer, cfg.ClientID, id, "dns-example", 0)
			},
			func(p string) error {
				return writeCloudflareCache(p, tokens.CloudflareCredential{Token: "t", ExpiresOn: soon}, time.Now())
			},
			func(p string) bool { _, ok := readCloudflareCache(p, time.Now()); return ok },
		},
	}

	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			signInAs(t, issuer.URL, "ada")
			asAda, err := k.path(cacheIdentity(cfg))
			if err != nil {
				t.Fatal(err)
			}
			if err = k.write(asAda); err != nil {
				t.Fatal(err)
			}
			if !k.hit(asAda) {
				t.Fatal("an entry written a moment ago is a miss for the same subject")
			}

			signInAs(t, issuer.URL, "grace")
			asGrace, err := k.path(cacheIdentity(cfg))
			if err != nil {
				t.Fatal(err)
			}
			if asGrace == asAda {
				t.Fatal("two subjects share one cache file")
			}
			if k.hit(asGrace) {
				t.Fatal("the next subject was served the previous subject's entry")
			}

			signInAs(t, issuer.URL, "ada")
			if again, _ := k.path(cacheIdentity(cfg)); again != asAda || !k.hit(again) {
				t.Fatal("signing back in as the first subject lost their entry")
			}
		})
	}
}

// kube-token end to end: the credential after a different person signs in is
// minted for them, and the first person's entry is still theirs.
func TestKubeTokenDoesNotServeThePreviousPersonsToken(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	token := func() string {
		return captureStdout(t, func() error {
			return kubeToken([]string{"--audience", "k8s:example", "--issuer", issuer.URL})
		})
	}

	signInAs(t, issuer.URL, "ada")
	if out := token(); !strings.Contains(out, "for-signin-refresh-ada") {
		t.Fatalf("ada was handed %q", out)
	}
	if out := token(); !strings.Contains(out, "for-signin-refresh-ada") || issuer.exchanges.Load() != 1 {
		t.Fatalf("ada's second call = %q after %d exchanges, want her cached token after 1", out, issuer.exchanges.Load())
	}

	signInAs(t, issuer.URL, "grace")
	out := token()
	if strings.Contains(out, "ada") || !strings.Contains(out, "for-signin-refresh-grace") {
		t.Fatalf("after grace signed in, kube-token printed %q, want a token minted for grace", out)
	}
	if n := issuer.exchanges.Load(); n != 2 {
		t.Fatalf("%d exchanges, want 2: grace must not be served ada's entry", n)
	}

	signInAs(t, issuer.URL, "ada")
	if out = token(); !strings.Contains(out, "for-signin-refresh-ada") || issuer.exchanges.Load() != 2 {
		t.Fatalf("ada signing back in got %q after %d exchanges, want her own cached token after 2", out, issuer.exchanges.Load())
	}
}

// The R2 broker's token is a bearer token for one audience: the same rule.
func TestR2TokenDoesNotServeThePreviousPersonsToken(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	cfg := identityConfig(t, issuer.URL)
	token := func() string {
		got, err := r2Token(context.Background(), cfg, r2Request{audience: "r2-broker"})
		if err != nil {
			t.Fatalf("r2Token: %v", err)
		}

		return got.AccessToken
	}

	signInAs(t, issuer.URL, "ada")
	if got := token(); got != "for-signin-refresh-ada" {
		t.Fatalf("ada was handed %q", got)
	}
	if got := token(); got != "for-signin-refresh-ada" || issuer.exchanges.Load() != 1 {
		t.Fatalf("ada's second call = %q after %d exchanges, want her cached token after 1", got, issuer.exchanges.Load())
	}
	signInAs(t, issuer.URL, "grace")
	if got := token(); got != "for-signin-refresh-grace" {
		t.Fatalf("after grace signed in, r2Token returned %q, want a token minted for grace", got)
	}
	signInAs(t, issuer.URL, "ada")
	if got := token(); got != "for-signin-refresh-ada" || issuer.exchanges.Load() != 2 {
		t.Fatalf("ada signing back in got %q after %d exchanges, want her own cached token after 2", got, issuer.exchanges.Load())
	}
}

// Cloudflare end to end, with the refusal marker that shares the credential's
// path: one person's refusal is not another's.
func TestCloudflareDoesNotServeThePreviousPersonsCredential(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	token := func() string {
		return captureStdout(t, func() error {
			return run([]string{"cloudflare", "token", "dns-example", "--issuer", issuer.URL})
		})
	}

	signInAs(t, issuer.URL, "ada")
	if out := token(); !strings.Contains(out, "cf-signin-refresh-ada") {
		t.Fatalf("ada was handed %q", out)
	}
	_ = token()
	if n := issuer.exchanges.Load(); n != 1 {
		t.Fatalf("%d exchanges for two calls by ada, want 1", n)
	}

	signInAs(t, issuer.URL, "grace")
	out := token()
	if strings.Contains(out, "ada") || !strings.Contains(out, "cf-signin-refresh-grace") {
		t.Fatalf("after grace signed in, cloudflare token printed %q, want a credential minted for grace", out)
	}
	if n := issuer.exchanges.Load(); n != 2 {
		t.Fatalf("%d exchanges, want 2: grace must not be served ada's entry", n)
	}
}

func TestCloudflareRefusalOfThePreviousPersonIsNotApplied(t *testing.T) {
	issuer := refusedHome(t, capRefusal)
	signInAs(t, issuer.URL, "ada")

	if err := askForR2(issuer); codeFor(err) != exitNotGranted {
		t.Fatalf("ada's first call: %v", err)
	}
	if err := askForR2(issuer); codeFor(err) != exitNotGranted || issuer.exchanges.Load() != 1 {
		t.Fatalf("ada's second call: %v after %d exchanges, want the remembered refusal after 1", err, issuer.exchanges.Load())
	}

	signInAs(t, issuer.URL, "grace")
	if err := askForR2(issuer); codeFor(err) != exitNotGranted {
		t.Fatalf("grace's call: %v", err)
	}
	if n := issuer.exchanges.Load(); n != 2 {
		t.Fatalf("%d exchanges, want 2: ada's refusal must not answer for grace", n)
	}
}

// A session that names nobody gets no cache, read or written, and still gets
// its credential.
func TestNoCacheForASessionThatNamesNobody(t *testing.T) {
	issuer := newIdentityIssuer(t)
	home := signedInHome(t, issuer.URL)
	if err := saveSession(issuer.URL, Session{RefreshToken: "refresh-anonymous"}); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		out := captureStdout(t, func() error {
			return kubeToken([]string{"--audience", "k8s:example", "--issuer", issuer.URL})
		})
		if !strings.Contains(out, "for-signin-refresh-anonymous") {
			t.Fatalf("kube-token printed %q, want a freshly minted token", out)
		}
	}
	if n := issuer.exchanges.Load(); n != 2 {
		t.Fatalf("%d exchanges for two calls, want 2: there is nobody to cache for", n)
	}
	leaks, _ := onDisk(t, home, "for-signin-refresh-anonymous")
	for _, path := range leaks {
		if strings.Contains(path, string(filepath.Separator)+"kube"+string(filepath.Separator)) {
			t.Errorf("a credential was cached with no identity: %s", path)
		}
	}
}

// A login that lands between choosing the cache file and writing it must not
// file the new person's credential under the old person's key.
func TestStillCachedForFollowsTheSession(t *testing.T) {
	issuer := newIdentityIssuer(t)
	signedInHome(t, issuer.URL)
	cfg := identityConfig(t, issuer.URL)

	signInAs(t, issuer.URL, "ada")
	asAda := cacheIdentity(cfg)
	if !stillCachedFor(cfg, asAda) {
		t.Fatal("the signed-in identity is not the one the path was keyed by")
	}
	signInAs(t, issuer.URL, "grace")
	if stillCachedFor(cfg, asAda) {
		t.Fatal("a write keyed by ada would go ahead after grace signed in")
	}
	if stillCachedFor(cfg, "") {
		t.Fatal("a write with no identity would go ahead")
	}
}
