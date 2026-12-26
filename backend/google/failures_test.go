package google

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	workspace "atoom.id/directory/google"
	"atoom.id/directory/google/googletest"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"

	atoom "atoom.id/directory"

	"github.com/truvity/sluis/backend"
	"github.com/truvity/sluis/internal/hub"
)

// The outcomes a caller can tell apart.
const (
	answered    = "answered"
	absent      = "absent"
	refused     = "refused"
	unavailable = "could not ask"
)

func outcome(err error) string {
	switch {
	case err == nil:
		return answered
	case errors.Is(err, backend.ErrUnavailable):
		return unavailable
	}
	return refused
}

// noToken is the old reader's transport when the token cannot be had.
type noToken struct{}

func (noToken) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("oauth2: cannot fetch token: 400 invalid_grant")
}

type was struct{ old, now string }

func same(o string) was { return was{o, o} }

const domainList = `{"kind":"admin#directory#domains","domains":[{"domainName":"example.com","verified":true}]}`

// The two readers against one failing directory. Where the outcome is not
// the same, both are written down, and each is what CHANGELOG.md says.
func TestTheNewReaderFailsAsTheOldOne(t *testing.T) {
	t.Parallel()
	fail := func(status int, reason, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			googletest.Error(w, status, reason, message)
		}
	}
	// One group, one member of the type given.
	member := func(typ string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/domains"):
				_, _ = io.WriteString(w, domainList)
			case strings.HasSuffix(r.URL.Path, "/members"):
				_, _ = io.WriteString(w, `{"kind":"admin#directory#members","members":[{"id":"1","email":"x@other.example","type":"`+typ+`"}]}`)
			case strings.HasSuffix(r.URL.Path, "/groups"):
				_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","groups":[{"id":"g","email":"eng@example.com"}]}`)
			default:
				_, _ = io.WriteString(w, `{"id":"1","customerId":"C1","primaryEmail":"ada@example.com"}`)
			}
		}
	}
	laterPage := func(status int, reason string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Query().Get("pageToken") != "":
				w.Header().Set("Retry-After", "0")
				googletest.Error(w, status, reason, "no")
			case strings.HasSuffix(r.URL.Path, "/domains"):
				_, _ = io.WriteString(w, domainList)
			case strings.HasSuffix(r.URL.Path, "/groups"):
				_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","nextPageToken":"2"}`)
			default:
				_, _ = io.WriteString(w, `{"id":"1","customerId":"C1","primaryEmail":"ada@example.com"}`)
			}
		}
	}
	for _, c := range []struct {
		name            string
		handler         http.HandlerFunc
		token           bool // the token is refused
		account, groups was
		groupsOf        was
		tenant, probe   was
		differ          bool // the members of the listing differ
	}{
		{
			name: "400 userKey", handler: fail(http.StatusBadRequest, "invalid", "Type not supported: userKey"),
			account: same(absent), groups: was{refused, unavailable}, groupsOf: was{refused, answered},
			tenant: was{refused, unavailable}, probe: was{refused, unavailable},
		},
		{
			name: "403", handler: fail(http.StatusForbidden, "forbidden", "no"),
			account: same(refused), groups: same(refused), groupsOf: same(refused),
			tenant: same(refused), probe: same(refused),
		},
		{
			name: "403 rate limit", handler: fail(http.StatusForbidden, "userRateLimitExceeded", "no"),
			account: was{refused, unavailable}, groups: was{refused, unavailable}, groupsOf: was{refused, unavailable},
			tenant: was{refused, unavailable}, probe: was{refused, unavailable},
		},
		{
			name: "429", handler: fail(http.StatusTooManyRequests, "rateLimitExceeded", "no"),
			account: was{refused, unavailable}, groups: was{refused, unavailable}, groupsOf: was{refused, unavailable},
			tenant: was{refused, unavailable}, probe: was{refused, unavailable},
		},
		{
			name: "500", handler: fail(http.StatusInternalServerError, "backendError", "no"),
			account: same(unavailable), groups: same(unavailable), groupsOf: same(unavailable),
			tenant: same(unavailable), probe: same(unavailable),
		},
		{
			name: "503", handler: fail(http.StatusServiceUnavailable, "backendError", "no"),
			account: same(unavailable), groups: same(unavailable), groupsOf: same(unavailable),
			tenant: same(unavailable), probe: same(unavailable),
		},
		{
			name: "404 with no reason", handler: fail(http.StatusNotFound, "", ""),
			account: was{absent, unavailable}, groups: was{refused, unavailable}, groupsOf: was{answered, unavailable},
			tenant: was{refused, unavailable}, probe: was{refused, unavailable},
		},
		{
			name: "a refused token", handler: member("USER"), token: true,
			account: was{unavailable, refused}, groups: was{unavailable, refused}, groupsOf: was{unavailable, refused},
			tenant: was{unavailable, refused}, probe: was{unavailable, refused},
		},
		{
			name: "a later page fails", handler: laterPage(http.StatusServiceUnavailable, "backendError"),
			account: same(answered), groups: same(unavailable), groupsOf: same(unavailable),
			tenant: same(answered), probe: same(answered),
		},
		{
			name: "a later page is gone", handler: laterPage(http.StatusNotFound, "notFound"),
			account: same(answered), groups: was{refused, unavailable}, groupsOf: was{answered, unavailable},
			tenant: same(answered), probe: same(answered),
		},
		{
			name: "a member of no type", handler: member(""),
			account: same(answered), groups: was{answered, unavailable}, groupsOf: was{},
			tenant: same(answered), probe: same(answered),
		},
		{
			name: "a member of an unknown type", handler: member("ROBOT"),
			account: same(answered), groups: was{answered, unavailable}, groupsOf: was{},
			tenant: same(answered), probe: same(answered),
		},
		{
			name: "an external member", handler: member("EXTERNAL"),
			account: same(answered), groups: same(answered), groupsOf: was{}, differ: true,
			tenant: same(answered), probe: same(answered),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			server := httptest.NewServer(c.handler)
			t.Cleanup(server.Close)

			old := newOldReader(t, server.URL)
			now := backends(t, server.URL)["refresh token"]
			if c.token {
				svc, err := directory.NewService(ctx, option.WithEndpoint(server.URL+"/"),
					option.WithHTTPClient(&http.Client{Transport: noToken{}}))
				if err != nil {
					t.Fatal(err)
				}
				old = oldReader{svc: svc}
				token := httptest.NewServer(fail(http.StatusBadRequest, "", ""))
				t.Cleanup(token.Close)
				now, err = openRefresh(OAuthClient{ID: "client", Secret: "secret"}, "refresh", admin,
					endpoints{api: server.URL, token: token.URL})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				// The listing's retries, without their seconds of waiting.
				bulk, err := workspace.New(workspace.Options{
					Tokens:  func(context.Context) (string, error) { return googletest.Token, nil },
					BaseURL: server.URL, Limits: atoom.Limits{BaseDelay: time.Millisecond},
				})
				if err != nil {
					t.Fatal(err)
				}
				now.bulk = bulk
			}

			_, oldFound, err := old.account(ctx, admin)
			got := was{old: outcome(err)}
			if err == nil && !oldFound {
				got.old = absent
			}
			_, found, err := now.Account(ctx, admin)
			got.now = outcome(err)
			if err == nil && !found {
				got.now = absent
			}
			if got != c.account {
				t.Errorf("account: %+v, want %+v (%v)", got, c.account, err)
			}

			oldGroups, oldErr := old.groups(ctx)
			groups, err := now.Groups(ctx)
			if got := (was{outcome(oldErr), outcome(err)}); got != c.groups {
				t.Errorf("groups: %+v, want %+v (%v)", got, c.groups, err)
			}
			if c.differ && (len(oldGroups) != 1 || len(oldGroups[0].Members) != 1 || len(groups) != 1 || len(groups[0].Members) != 0) {
				t.Errorf("members: %+v then, %+v now", oldGroups, groups)
			}

			_, oldErr = old.tenant(ctx, admin)
			_, err = now.Tenant(ctx)
			if got := (was{outcome(oldReason(oldErr)), outcome(err)}); got != c.tenant {
				t.Errorf("tenant: %+v, want %+v (%v)", got, c.tenant, err)
			}
			if got := (was{outcome(old.probe(ctx)), outcome(now.Probe(ctx))}); got != c.probe {
				t.Errorf("probe: %+v, want %+v", got, c.probe)
			}

			if c.groupsOf == (was{}) {
				return
			}
			_, oldErr = old.groupsOf(ctx, admin)
			_, err = now.GroupsOf(ctx, admin)
			if got := (was{outcome(oldErr), outcome(err)}); got != c.groupsOf {
				t.Errorf("groups of: %+v, want %+v (%v)", got, c.groupsOf, err)
			}
		})
	}
}

// What a listing leaves out is counted, and the hub says it, by number.
func TestMembershipsLeftOutAreCounted(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/members"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#members","members":[`+
				`{"id":"1","email":"ada@example.com","type":"USER"},{"id":"2","type":"USER"},`+
				`{"id":"3","email":"x@other.example","type":"EXTERNAL"},{"id":"4","email":"y@other.example","type":"EXTERNAL"},`+
				`{"id":"g2","email":"inner@example.com","type":"GROUP"},{"id":"C1","type":"CUSTOMER"}]}`)
		case strings.HasSuffix(r.URL.Path, "/groups"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","groups":[{"id":"g","email":"eng@example.com"}]}`)
		case strings.HasSuffix(r.URL.Path, "/domains"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#domains","domains":[{"domainName":"example.com","verified":true}]}`)
		case strings.HasSuffix(r.URL.Path, "/users"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#users","users":[{"id":"1","primaryEmail":"ada@example.com"}]}`)
		default:
			_, _ = io.WriteString(w, `{"id":"1","customerId":"C1","primaryEmail":"ada@example.com"}`)
		}
	})
	ctx, omitted := backend.CountOmissions(context.Background())
	groups, err := b.Groups(ctx)
	if err != nil || len(groups) != 1 || !slices.Equal(groups[0].Members, []string{admin}) {
		t.Fatal(groups, err)
	}
	if want := (backend.Omissions{External: 2, WithoutAddress: 1}); *omitted != want {
		t.Errorf("omitted %+v, want %+v", *omitted, want)
	}

	var log lockedBuffer
	h := hub.New(hub.NewMemoryStore(), hub.NewMemorySnapshots(), hub.Config{}, slog.New(slog.NewTextHandler(&log, nil)))
	if _, err := h.Adopt(context.Background(), hub.Workspace{Admin: admin}, b); err != nil {
		t.Fatal(err)
	}
	h.Wait()
	said := log.String()
	if !strings.Contains(said, "external=2 without_address=1") || strings.Contains(said, "other.example") {
		t.Error(said)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Forty sign-ins at once against a slow directory are all answered: none is
// lost waiting for a free request inside its own deadline.
func TestManySlowReadsAtOnceAreAllAnswered(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Second)
		_, _ = io.WriteString(w, `{"id":"1","primaryEmail":"ada@example.com"}`)
	})
	var all sync.WaitGroup
	for range 40 {
		all.Go(func() {
			if _, found, err := b.Account(context.Background(), admin); err != nil || !found {
				t.Error(found, err)
			}
		})
	}
	all.Wait()
}

// A read that runs out of its own deadline is "could not ask" every time,
// whichever of the two sides of the port notices first.
func TestAnExpiredReadIsAlwaysCouldNotAsk(t *testing.T) {
	t.Parallel()
	b := served(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	})
	b.timeout = 20 * time.Millisecond
	var all sync.WaitGroup
	slots := make(chan struct{}, 20)
	for range 400 {
		slots <- struct{}{}
		all.Go(func() {
			defer func() { <-slots }()
			if err := b.Probe(context.Background()); !errors.Is(err, backend.ErrUnavailable) {
				t.Error(err)
			}
		})
	}
	all.Wait()
}

func TestTheCauseIsSaid(t *testing.T) {
	t.Parallel()
	b := backends(t, "http://127.0.0.1:1")["refresh token"]
	err := b.Probe(context.Background())
	if !errors.Is(err, backend.ErrUnavailable) || !strings.Contains(err.Error(), "connection refused") {
		t.Fatal(err)
	}
}

// The account the backend acts as is gone: a fault to fix, named, and not
// an outage to retry.
func TestAnAdminThatIsNotThereIsNamed(t *testing.T) {
	t.Parallel()
	b := served(t, func(w http.ResponseWriter, _ *http.Request) {
		googletest.Error(w, http.StatusNotFound, "notFound", "Resource Not Found: userKey")
	})
	for name, err := range map[string]error{"probe": b.Probe(context.Background()), "tenant": second2(b.Tenant(context.Background()))} {
		if err == nil || errors.Is(err, backend.ErrUnavailable) || !strings.Contains(err.Error(), "admin account this key acts as was not found") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func second2(_ backend.Tenant, err error) error { return err }
