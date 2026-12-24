package google

// The reader as it was before the directory library, on Google's generated
// client, kept here only so that the tests can show the new one answers the
// same. Delete it once the switch has held on real tenants.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"atoom.id/directory/google/googletest"

	"github.com/truvity/sluis/backend"
)

type oldReader struct{ svc *directory.Service }

type bearer struct{}

func (bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+googletest.Token)
	return http.DefaultTransport.RoundTrip(r)
}

func newOldReader(t *testing.T, url string) oldReader {
	t.Helper()
	svc, err := directory.NewService(context.Background(),
		option.WithEndpoint(url+"/"), option.WithHTTPClient(&http.Client{Transport: bearer{}}))
	if err != nil {
		t.Fatal(err)
	}
	return oldReader{svc: svc}
}

func (o oldReader) accounts(ctx context.Context) ([]backend.Account, error) {
	var out []backend.Account
	err := o.svc.Users.List().Customer("my_customer").MaxResults(500).Projection("basic").OrderBy("email").
		Pages(ctx, func(page *directory.Users) error {
			for _, user := range page.Users {
				out = append(out, oldAccount(user))
			}
			return nil
		})
	return out, err
}

func (o oldReader) groups(ctx context.Context) ([]backend.Group, error) {
	var groups []*directory.Group
	err := o.svc.Groups.List().Customer("my_customer").MaxResults(500).OrderBy("email").
		Pages(ctx, func(page *directory.Groups) error {
			groups = append(groups, page.Groups...)
			return nil
		})
	if err != nil {
		return nil, oldReason(err)
	}
	out := make([]backend.Group, len(groups))
	for i, group := range groups {
		var members []string
		err := o.svc.Members.List(group.Email).MaxResults(200).Pages(ctx, func(page *directory.Members) error {
			for _, m := range page.Members {
				if strings.EqualFold(m.Type, "GROUP") || m.Email == "" {
					continue
				}
				members = append(members, strings.ToLower(m.Email))
			}
			return nil
		})
		if err != nil {
			return nil, oldReason(err)
		}
		out[i] = backend.Group{Email: strings.ToLower(group.Email), Members: members}
	}
	return out, nil
}

func (o oldReader) account(ctx context.Context, email string) (backend.Account, bool, error) {
	user, err := o.svc.Users.Get(strings.ToLower(email)).Projection("basic").Context(ctx).Do()
	switch {
	case oldNotFound(err), oldNotAUser(err):
		return backend.Account{Email: strings.ToLower(email)}, false, nil
	case err != nil:
		return backend.Account{}, false, oldReason(err)
	}
	return oldAccount(user), true, nil
}

func (o oldReader) groupsOf(ctx context.Context, email string) ([]string, error) {
	var out []string
	err := o.svc.Groups.List().UserKey(strings.ToLower(email)).MaxResults(500).
		Pages(ctx, func(page *directory.Groups) error {
			for _, group := range page.Groups {
				out = append(out, strings.ToLower(group.Email))
			}
			return nil
		})
	if oldNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, oldReason(err)
	}
	return out, nil
}

// The old reader's error mapping, as it was: a failure with no HTTP answer
// (which a refused token was, coming out of the transport) and a 5xx are
// "could not ask"; every other status is a refusal.

func oldNotAUser(err error) bool {
	var api *googleapi.Error
	return errors.As(err, &api) && api.Code == http.StatusBadRequest &&
		strings.Contains(api.Message, "Type not supported: userKey")
}

func oldNotFound(err error) bool {
	var api *googleapi.Error
	return errors.As(err, &api) && api.Code == http.StatusNotFound
}

func oldReason(err error) error {
	var api *googleapi.Error
	if !errors.As(err, &api) {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", backend.ErrUnavailable, err)
		}
		return err
	}
	if api.Code >= http.StatusInternalServerError {
		return fmt.Errorf("%w: %d: %s", backend.ErrUnavailable, api.Code, api.Message)
	}
	return fmt.Errorf("%d: %s", api.Code, api.Message)
}

func (o oldReader) probe(ctx context.Context) error {
	_, err := o.svc.Users.List().Customer("my_customer").MaxResults(1).Context(ctx).Do()
	return oldReason(err)
}

func (o oldReader) tenant(ctx context.Context, admin string) (backend.Tenant, error) {
	user, err := o.svc.Users.Get(admin).Context(ctx).Do()
	if err != nil {
		return backend.Tenant{}, err
	}
	domains, err := o.svc.Domains.List("my_customer").Context(ctx).Do()
	if err != nil {
		return backend.Tenant{}, err
	}
	out := backend.Tenant{ID: user.CustomerId, Domains: []string{}}
	for _, d := range domains.Domains {
		if d.Verified {
			out.Domains = append(out.Domains, strings.ToLower(d.DomainName))
		}
	}
	return out, nil
}

func oldAccount(user *directory.User) backend.Account {
	out := backend.Account{Email: strings.ToLower(user.PrimaryEmail), Live: !user.Suspended && !user.Archived}
	if user.Name != nil {
		out.GivenName, out.FamilyName = user.Name.GivenName, user.Name.FamilyName
	}
	seen := map[string]bool{out.Email: true}
	add := func(address string) {
		address = strings.ToLower(strings.TrimSpace(address))
		if strings.Contains(address, "@") && !seen[address] {
			seen[address] = true
			out.Aliases = append(out.Aliases, address)
		}
	}
	for _, a := range slices.Concat(user.Aliases, user.NonEditableAliases) {
		add(a)
	}
	if list, ok := user.Emails.([]any); ok {
		for _, item := range list {
			if entry, ok := item.(map[string]any); ok {
				address, _ := entry["address"].(string)
				add(address)
			}
		}
	}
	slices.Sort(out.Aliases)
	return out
}
