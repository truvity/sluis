package google

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"atoom.id/directory"
	"atoom.id/directory/directorytest"
	"atoom.id/directory/google/googletest"

	"github.com/truvity/sluis/backend"
	"github.com/truvity/sluis/internal/hub"
)

const admin = "ada@example.com"

// fixture is the library's: eng holds two people and the group ops, which
// holds two. A member standing for the whole company is added, and the
// members the directory types as neither a person nor a group are left out:
// they are the one difference between the readers, shown on its own below.
func fixture() directorytest.Fixture {
	f := directorytest.NewFixture()
	f.Members[directorytest.Mixed] = slices.DeleteFunc(f.Members[directorytest.Mixed],
		func(m directory.Member) bool { return m.Kind == directory.KindOther })
	f.Members[directorytest.Eng] = append(f.Members[directorytest.Eng],
		directory.Member{Kind: directory.KindEveryone, ID: "C0example"})
	return f
}

// tokenServer grants the simulated directory's token for any request.
func tokenServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": googletest.Token, "expires_in": 3600})
	}))
	t.Cleanup(s.Close)
	return s
}

func testKey(t *testing.T, tokenURI string) []byte {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	key, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "reader@project.example", "private_key_id": "1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"token_uri":   tokenURI,
	})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// backends opens the reader in both credential modes against api.
func backends(t *testing.T, api string) map[string]*Backend {
	t.Helper()
	token := tokenServer(t).URL
	byKey, err := openKey(testKey(t, token), admin, endpoints{api: api})
	if err != nil {
		t.Fatal(err)
	}
	byToken, err := openRefresh(OAuthClient{ID: "client", Secret: "secret"}, "refresh", admin, endpoints{api: api, token: token})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]*Backend{"service-account key": byKey, "refresh token": byToken}
}

// served is a backend over a handler of its own.
func served(t *testing.T, h http.HandlerFunc) *Backend {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return backends(t, s.URL)["refresh token"]
}

// The switch must change no answer: the old reader and the new one read one
// simulated Workspace, nested group included.
func TestTheNewReaderAnswersAsTheOldOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := googletest.New(t, fixture())
	old := newOldReader(t, server.URL)

	for mode, b := range backends(t, server.URL) {
		wantGroups, err := old.groups(ctx)
		if err != nil {
			t.Fatal(err)
		}
		groups, err := b.Groups(ctx)
		if err != nil || !reflect.DeepEqual(groups, wantGroups) {
			t.Fatalf("%s: groups = %+v, %v; the old reader gives %+v", mode, groups, err, wantGroups)
		}
		wantAccounts, err := old.accounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		accounts, err := b.Accounts(ctx)
		if err != nil || !reflect.DeepEqual(withoutIDs(t, accounts), wantAccounts) {
			t.Fatalf("%s: accounts = %+v, %v; the old reader gives %+v", mode, accounts, err, wantAccounts)
		}
		for _, email := range []string{admin, "A.Lovelace@example.com", "bob@example.com", "cy@example.com", "nobody@example.com"} {
			want, wantFound, err := old.account(ctx, email)
			if err != nil {
				t.Fatal(err)
			}
			got, found, err := b.Account(ctx, email)
			got.ID = ""
			if err != nil || found != wantFound || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: Account(%s) = %+v, %v, %v; want %+v, %v", mode, email, got, found, err, want, wantFound)
			}
			wantOf, err := old.groupsOf(ctx, email)
			if err != nil {
				t.Fatal(err)
			}
			of, err := b.GroupsOf(ctx, email)
			if err != nil || !reflect.DeepEqual(of, wantOf) {
				t.Errorf("%s: GroupsOf(%s) = %v, %v; want %v", mode, email, of, err, wantOf)
			}
		}
		wantTenant, err := old.tenant(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		tenant, err := b.Tenant(ctx)
		if err != nil || !reflect.DeepEqual(tenant, wantTenant) {
			t.Errorf("%s: tenant = %+v, %v; want %+v", mode, tenant, err, wantTenant)
		}
		if err := b.Probe(ctx); err != nil {
			t.Errorf("%s: probe: %v", mode, err)
		}
	}
}

func withoutIDs(t *testing.T, in []backend.Account) []backend.Account {
	t.Helper()
	out := slices.Clone(in)
	for i := range out {
		if out[i].ID == "" {
			t.Errorf("%s has no directory id", out[i].Email)
		}
		out[i].ID = ""
	}
	return out
}

// Through the reader and the hub's resolver together, a group inside a group
// gives nothing to the inner group's members.
func TestANestedGroupGrantsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := googletest.New(t, fixture())

	h := hub.New(hub.NewMemoryStore(), hub.NewMemorySnapshots(), hub.Config{}, slog.New(slog.DiscardHandler))
	if _, err := h.Adopt(ctx, hub.Workspace{Admin: admin}, backends(t, server.URL)["refresh token"]); err != nil {
		t.Fatal(err)
	}
	h.Wait()

	groups, err := h.ResolveGroups(ctx, []string{"eng@example.com"}, 8, 500)
	if err != nil || len(groups) != 1 || !groups[0].Found {
		t.Fatal(groups, err)
	}
	var members []string
	for _, m := range groups[0].Members {
		members = append(members, m.Email)
	}
	if want := []string{admin, "bob@example.com"}; !slices.Equal(members, want) || len(groups[0].Nested) != 0 {
		t.Errorf("eng = %v, nested %v; want %v and no nested group", members, groups[0].Nested, want)
	}
	cy, err := h.ResolveUser(ctx, "cy@example.com", nil)
	if err != nil || !slices.Equal(cy.Groups, []string{"ops@example.com"}) || cy.DirectoryID != directorytest.Another {
		t.Errorf("cy = %+v, %v; want ops alone and the directory id", cy, err)
	}
}

// One deliberate difference: a member from outside the Workspace that the
// directory types as such was listed before and is not now.
func TestAnExternalMemberIsDropped(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/members") {
			_, _ = io.WriteString(w, `{"kind":"admin#directory#members","members":[`+
				`{"id":"1","email":"Ada@example.com","type":"USER"},{"id":"2","email":"x@other.example","type":"EXTERNAL"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","groups":[{"id":"g","email":"Eng@example.com"}]}`)
	})
	groups, err := b.Groups(context.Background())
	want := []backend.Group{{Email: "eng@example.com", Members: []string{admin}}}
	if err != nil || !reflect.DeepEqual(groups, want) {
		t.Fatal(groups, err)
	}
}

// A group inside a group gives no access: the adapter drops a member of type
// GROUP, address and all. Passing it up would let the hub's resolver expand
// it, so whatever reader lies underneath must keep this.
func TestAMemberThatIsAGroupIsDropped(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/members") {
			_, _ = io.WriteString(w, `{"kind":"admin#directory#members","members":[`+
				`{"id":"1","email":"ada@example.com","type":"USER"},{"id":"g2","email":"inner@example.com","type":"GROUP"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","groups":[{"id":"g1","email":"outer@example.com"}]}`)
	})
	groups, err := b.Groups(context.Background())
	want := []backend.Group{{Email: "outer@example.com", Members: []string{admin}}}
	if err != nil || !reflect.DeepEqual(groups, want) {
		t.Fatal(groups, err)
	}
}

// A group that is gone by the time its members are read fails the whole
// pass, and so does any other failing group: a snapshot short of one group
// would take access away.
func TestAGroupThatDisappearsFailsTheSnapshot(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/groups"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","groups":[`+
				`{"id":"1","email":"a@example.com"},{"id":"2","email":"gone@example.com"}]}`)
		case strings.HasSuffix(r.URL.Path, "/groups/2/members"):
			googletest.Error(w, http.StatusNotFound, "notFound", "Resource Not Found: groupKey")
		default:
			_, _ = io.WriteString(w, `{"kind":"admin#directory#members"}`)
		}
	})
	groups, err := b.Groups(context.Background())
	// The port says the directory gave no full answer: a group that went away is not an absence of anything asked about.
	if groups != nil || !errors.Is(err, backend.ErrUnavailable) || directory.IsAbsent(err) {
		t.Fatal(groups, err)
	}
}

// The four scopes are read-only, and the console shows this same list for an
// operator to paste into a cloud console.
func TestScopesAreReadOnlyAndComplete(t *testing.T) {
	t.Parallel()
	want := []string{
		"https://www.googleapis.com/auth/admin.directory.user.readonly",
		"https://www.googleapis.com/auth/admin.directory.group.readonly",
		"https://www.googleapis.com/auth/admin.directory.group.member.readonly",
		"https://www.googleapis.com/auth/admin.directory.domain.readonly",
	}
	if !slices.Equal(Scopes, want) {
		t.Errorf("scopes = %v, want %v", Scopes, want)
	}
}

// What a retry may help with is marked unavailable; a refusal is not, and
// says what to check.
func TestErrorsAreMarkedAndExplained(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status      int
		reason      string
		unavailable bool
		says        string
	}{
		{http.StatusUnauthorized, "authError", false, "client id"},
		{http.StatusForbidden, "forbidden", false, "privileges"},
		{http.StatusForbidden, "userRateLimitExceeded", true, "userRateLimitExceeded"},
		{http.StatusTooManyRequests, "rateLimitExceeded", true, ""},
		{http.StatusServiceUnavailable, "backendError", true, "backendError"},
		{http.StatusNotFound, "", true, ""},
		{http.StatusBadRequest, "invalid", false, ""},
	} {
		b := served(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			googletest.Error(w, c.status, c.reason, "no")
		})
		probe := b.Probe(context.Background())
		account := second(b.Account(context.Background(), admin))
		for name, err := range map[string]error{"probe": probe, "account": account} {
			// The probe names nothing, so a request the provider calls
			// wrong there is a directory that could not be asked.
			unavailable := c.unavailable || (name == "probe" && c.status == http.StatusBadRequest)
			if err == nil || errors.Is(err, backend.ErrUnavailable) != unavailable || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%d %s, %s: %v", c.status, c.reason, name, err)
			}
		}
	}
}

// A refused token request says which refusal it was, and is nothing to retry.
func TestARefusedTokenSaysWhy(t *testing.T) {
	t.Parallel()
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	t.Cleanup(token.Close)
	server := googletest.New(t, fixture())
	b, err := openRefresh(OAuthClient{ID: "client", Secret: "secret"}, "refresh", admin, endpoints{api: server.URL, token: token.URL})
	if err != nil {
		t.Fatal(err)
	}
	err = b.Probe(context.Background())
	if err == nil || errors.Is(err, backend.ErrUnavailable) || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatal(err)
	}
}

func second(_ backend.Account, _ bool, err error) error { return err }

// A caller that stops waiting has learned nothing about the directory.
func TestACancellationIsNotUnavailable(t *testing.T) {
	t.Parallel()
	server := googletest.New(t, fixture())
	b := backends(t, server.URL)["refresh token"]
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := b.Probe(ctx)
	if !errors.Is(err, context.Canceled) || errors.Is(err, backend.ErrUnavailable) {
		t.Fatal(err)
	}
}

// users.get answers 400 "Type not supported: userKey" for an address that is
// a group. That is "not an account", not a failure.
func TestAGroupKeyIsNotAnAccount(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, _ *http.Request) {
		googletest.Error(w, http.StatusBadRequest, "invalid", "Type not supported: userKey")
	})
	got, found, err := b.Account(context.Background(), "Team@example.com")
	if err != nil || found || got.Email != "team@example.com" {
		t.Fatal(got, found, err)
	}
}

// Opening refuses what cannot work, before any network call.
func TestOpenRefusesIncompleteCredentials(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		key   string
		admin string
	}{
		"no admin":   {`{"type":"service_account"}`, ""},
		"no key":     {"", admin},
		"not JSON":   {"not json", admin},
		"not a key":  {`{"type":"external_account","token_url":"https://example.invalid/token"}`, admin},
		"no private": {`{"type":"service_account","client_email":"a@example.com"}`, admin},
	} {
		if _, err := Open(ctx, []byte(c.key), c.admin); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := OpenWithToken(ctx, OAuthClient{}, "refresh", admin); err == nil {
		t.Error("a refresh token with no client was accepted")
	}
}

// A service-account key cannot be retired from here.
func TestRevokeIsUnsupported(t *testing.T) {
	t.Parallel()
	if err := (&Backend{}).Revoke(context.Background()); !errors.Is(err, backend.ErrUnsupported) {
		t.Errorf("revoke = %v, want ErrUnsupported", err)
	}
}

func TestTheTenantNeedsAnAdmin(t *testing.T) {
	t.Parallel()
	if _, err := (&Backend{}).Tenant(context.Background()); err == nil {
		t.Error("a backend with no admin read a tenant")
	}
}
