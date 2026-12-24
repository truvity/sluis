// Package google reads a Google Workspace through the company-directory library's Google driver (atoom.id/directory/google).
//
// It is the only place in the hub that holds a directory credential and
// the only place that knows the Admin SDK exists. Everything above it
// works in the vocabulary of [backend.Account] and [backend.Group], which
// is what lets a second directory kind arrive without touching the hub.
package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"atoom.id/directory"
	workspace "atoom.id/directory/google"
	"golang.org/x/sync/errgroup"

	"github.com/truvity/sluis/backend"
)

// Scopes are the four read-only scopes the hub asks for. They are the
// same four the connect runbook tells an operator to grant and the same
// four the console shows for pasting; if this list and that one drift,
// an operator grants the wrong thing and the failure arrives later, at
// the first read, as a 403 that names nothing useful.
//
// Every read below must be covered by exactly these four: adding a scope
// is not a code change, it is asking every administrator who has already
// consented to consent again.
var Scopes = append(workspace.Scopes(), workspace.ScopeDomains)

// memberReaders is how many group-membership reads may be in flight at
// once. See [Backend.Groups] for why it is bounded rather than one per
// group.
const memberReaders = 8

// liveTimeout bounds a read somebody is waiting for: one account, its
// groups, a probe or the tenant.
const liveTimeout = 10 * time.Second

// liveLimits ask once. A sign-in waits on a live read and falls back to
// the snapshot, and the probe has retries of its own, so a second round
// of them underneath would only add waiting.
var liveLimits = directory.Limits{Attempts: 1}

// Backend reads one Google Workspace.
type Backend struct {
	// bulk reads whole listings, with the driver's retries; live answers
	// the reads somebody is waiting for.
	bulk, live *workspace.Directory
	admin      string
	cred       backend.Credential
}

var _ backend.Backend = (*Backend)(nil)

// endpoints replaces where the library sends its requests. Only tests set it.
type endpoints struct {
	api, token string
}

// Open returns a backend reading the Workspace the key belongs to, acting
// as admin.
//
// The impersonation is the whole of the authorisation story: a
// service-account key grants nothing by itself, and only becomes able to
// read a directory once that Workspace's administrator has granted the
// key's client id these scopes. So a key that works against one tenant
// says nothing about another, which is exactly the property that lets one
// installation serve several companies without any of them trusting each
// other.
//
// Only a key of type service_account is admitted: a credentials file also
// describes external accounts, which fetch a token from a URL the file
// itself names.
func Open(_ context.Context, keyJSON []byte, admin string) (*Backend, error) {
	return openKey(keyJSON, admin, endpoints{})
}

func openKey(keyJSON []byte, admin string, at endpoints) (*Backend, error) {
	admin = strings.ToLower(strings.TrimSpace(admin))
	if admin == "" {
		return nil, errors.New("google: the admin to impersonate is required")
	}
	if len(keyJSON) == 0 {
		return nil, errors.New("google: the service-account key is empty")
	}
	tokens, err := workspace.ServiceAccountKey(keyJSON, admin, workspace.TokenOptions{Scopes: Scopes, TokenURL: at.token})
	if err != nil {
		return nil, fmt.Errorf("google: read the service-account key: %w", err)
	}
	return open(tokens, admin, backend.Credential{
		Type:  backend.CredentialServiceAccountKey,
		Admin: admin,
		Data:  slices.Clone(keyJSON),
	}, at)
}

// OpenWithToken returns a backend reading the Workspace whose admin
// consented, acting as that admin.
//
// This is the other half of the same authorisation story. Where a
// service-account key is granted its scopes by an administrator inside
// the Workspace, a refresh token *is* an administrator's own grant: it
// was minted at a consent screen the admin saw and can withdraw. The hub
// therefore holds no standing power over a tenant that has not knowingly
// given it, which is the property that lets one installation serve
// companies that do not trust each other.
//
// The client id and secret belong to the installation and are needed to
// use the token at all; the token alone is not enough to read anything.
func OpenWithToken(_ context.Context, client OAuthClient, refreshToken, admin string) (*Backend, error) {
	return openRefresh(client, refreshToken, admin, endpoints{})
}

func openRefresh(client OAuthClient, refreshToken, admin string, at endpoints) (*Backend, error) {
	admin = strings.ToLower(strings.TrimSpace(admin))
	switch {
	case client.ID == "" || client.Secret == "":
		return nil, errors.New("google: the OAuth client id and secret are required to use a refresh token")
	case refreshToken == "":
		return nil, errors.New("google: the refresh token is empty")
	}
	// Nothing is stored but the refresh token: an access token would be
	// stale before the next start anyway.
	tokens, err := workspace.RefreshToken(client.ID, client.Secret, refreshToken, workspace.TokenOptions{TokenURL: at.token})
	if err != nil {
		return nil, fmt.Errorf("google: read the refresh token: %w", err)
	}
	return open(tokens, admin, backend.Credential{
		Type:  backend.CredentialOAuth,
		Admin: admin,
		Data:  []byte(refreshToken),
	}, at)
}

func open(tokens directory.TokenSource, admin string, cred backend.Credential, at endpoints) (*Backend, error) {
	bulk, err := workspace.New(workspace.Options{Tokens: tokens, BaseURL: at.api})
	if err != nil {
		return nil, fmt.Errorf("google: open the directory: %w", err)
	}
	live, err := workspace.New(workspace.Options{Tokens: tokens, BaseURL: at.api, Limits: liveLimits})
	if err != nil {
		return nil, fmt.Errorf("google: open the directory: %w", err)
	}
	return &Backend{bulk: bulk, live: live, admin: admin, cred: cred}, nil
}

// Credential implements [backend.Portable]: what a store writes down so
// that this backend can be opened again after a restart.
func (b *Backend) Credential() backend.Credential {
	out := b.cred
	out.Data = slices.Clone(b.cred.Data)
	return out
}

// Kind implements [backend.Backend].
func (b *Backend) Kind() string { return "google" }

// Admin is the account this backend acts as.
func (b *Backend) Admin() string { return b.admin }

// Tenant implements [backend.Backend]: the customer id and every verified
// domain of the Workspace.
//
// Both are read rather than configured. The domains especially: they are
// what the hub routes on, and a hand-maintained list is a list that is
// wrong the day a domain is added and silently answers "no opinion" about
// everyone in it. The customer id comes from the admin's own user record,
// which the user scope already covers.
func (b *Backend) Tenant(ctx context.Context) (backend.Tenant, error) {
	if b.admin == "" {
		return backend.Tenant{}, errors.New("google: no admin to read the customer id from")
	}
	var tenant workspace.Tenant
	err := bounded(ctx, func(ctx context.Context) (err error) {
		tenant, err = b.live.Tenant(ctx, b.admin)
		return err
	})
	if err != nil {
		return backend.Tenant{}, fmt.Errorf("google: read the tenant: %w", reason(err))
	}
	return backend.Tenant{ID: tenant.ID, Domains: tenant.Domains}, nil
}

// Probe implements [backend.Backend]: exercise the credential now.
//
// One page of one user is enough and is deliberately the cheapest call
// that proves the whole chain: the key parses, the impersonation is
// granted, the scopes are present and the tenant answers.
func (b *Backend) Probe(ctx context.Context) error {
	if err := bounded(ctx, b.live.Probe); err != nil {
		return fmt.Errorf("google: probe: %w", reason(err))
	}
	return nil
}

// Accounts implements [backend.Backend]: every account in the tenant. A
// partial list is worse than none, and the driver never returns one.
func (b *Backend) Accounts(ctx context.Context) ([]backend.Account, error) {
	people, err := b.bulk.People(ctx)
	if err != nil {
		return nil, fmt.Errorf("google: list the accounts: %w", reason(err))
	}
	var out []backend.Account
	for _, p := range people {
		out = append(out, account(p))
	}
	return out, nil
}

// Groups implements [backend.Backend]: every group with its members.
func (b *Backend) Groups(ctx context.Context) ([]backend.Group, error) {
	groups, err := b.bulk.Groups(ctx)
	if err != nil {
		return nil, fmt.Errorf("google: list the groups: %w", reason(err))
	}

	// One round trip per group, overlapped and bounded: the Admin SDK's
	// quota is per tenant, not per reader.
	//
	// The pass stays atomic: the first failure cancels the rest and the
	// whole read fails, because a snapshot short of one group would drop
	// people out of their access without anything having changed. A group
	// that is gone by the time its members are read fails the pass too.
	// Positions are assigned before the reads start, so the result is in
	// the directory's order however the reads finish.
	out := make([]backend.Group, len(groups))
	readers, rctx := errgroup.WithContext(ctx)
	readers.SetLimit(memberReaders)
	for i, group := range groups {
		readers.Go(func() error {
			members, err := b.membersOf(rctx, group.Email)
			if err != nil {
				return err
			}
			out[i] = backend.Group{Email: group.Email, Members: members}
			return nil
		})
	}
	if err = readers.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// membersOf reads one group's flat membership.
//
// Only people with an address are members. A nested group is not: the
// hub's model is flat addresses, and passing a group's address up would
// let the resolver above expand it and grant access nobody has today.
func (b *Backend) membersOf(ctx context.Context, groupEmail string) ([]string, error) {
	members, err := b.bulk.Members(ctx, groupEmail)
	if err != nil {
		return nil, fmt.Errorf("google: list the members of %s: %w", groupEmail, reason(err))
	}
	var out []string
	for _, m := range members {
		if m.Kind == directory.KindPerson && m.Email != "" {
			out = append(out, m.Email)
		}
	}
	return out, nil
}

// Account implements [backend.Backend]. A not-found is authoritative and
// is reported as found=false with no error; anything else is an error,
// from which nothing may be concluded.
func (b *Backend) Account(ctx context.Context, email string) (backend.Account, bool, error) {
	var person directory.Person
	err := bounded(ctx, func(ctx context.Context) (err error) {
		person, err = b.live.Person(ctx, strings.ToLower(email))
		return err
	})
	switch {
	case errors.Is(err, directory.ErrNoSuchPerson):
		return backend.Account{Email: strings.ToLower(email)}, false, nil
	case err != nil:
		return backend.Account{}, false, fmt.Errorf("google: read %s: %w", email, reason(err))
	}
	return account(person), true, nil
}

// GroupsOf implements [backend.Backend]: the groups one account is in. An
// address the tenant does not have is in no group here.
func (b *Backend) GroupsOf(ctx context.Context, email string) ([]string, error) {
	var groups []directory.Group
	err := bounded(ctx, func(ctx context.Context) (err error) {
		groups, err = b.live.GroupsOf(ctx, strings.ToLower(email))
		return err
	})
	switch {
	case errors.Is(err, directory.ErrNoSuchPerson):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("google: list the groups of %s: %w", email, reason(err))
	}
	var out []string
	for _, g := range groups {
		out = append(out, g.Email)
	}
	return out, nil
}

// Revoke implements [backend.Backend].
//
// A refresh token can be handed back, and is: the grant an administrator
// made is the grant this hub gives up, in one call, at disconnect. A
// service-account key cannot be revoked from here — it belongs to a cloud
// project, and what makes it able to read this Workspace is a grant in
// that Workspace's admin console — so that case says so rather than
// pretending, and the hub reports it as "deleted locally, retire the
// credential yourself".
func (b *Backend) Revoke(ctx context.Context) error {
	if b.cred.Type != backend.CredentialOAuth || len(b.cred.Data) == 0 {
		return fmt.Errorf("%w: a service-account key is retired in the cloud project and the Workspace's admin console",
			backend.ErrUnsupported)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, revokeURL,
		strings.NewReader(url.Values{"token": {string(b.cred.Data)}}.Encode()))
	if err != nil {
		return fmt.Errorf("google: build the revocation: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("google: revoke the refresh token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	// A token Google has already forgotten answers 400. That is the state
	// being asked for, so it is a success, not a failure to report.
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusBadRequest {
		return fmt.Errorf("google: revoke the refresh token: %s", resp.Status)
	}
	return nil
}

// account maps one person of the directory. A suspended or archived
// account is not live.
func account(p directory.Person) backend.Account {
	return backend.Account{
		ID:         p.ID,
		Email:      p.Email,
		Live:       !p.Suspended,
		GivenName:  p.GivenName,
		FamilyName: p.FamilyName,
		Aliases:    p.Aliases,
	}
}

// bounded gives a read somebody is waiting for its own deadline. When
// that deadline passes and the caller's has not, the directory could not
// be asked; a caller's own context error is left as it is.
func bounded(ctx context.Context, read func(context.Context) error) error {
	short, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	err := read(short)
	if err != nil && ctx.Err() == nil && errors.Is(short.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", backend.ErrUnavailable, err)
	}
	return err
}

// reason marks what a retry may help with and says what a human can act
// on. The kinds are looked at before anything else: a request that timed
// out carries a context error inside and is still a directory that did
// not answer.
func reason(err error) error {
	if errors.Is(err, directory.ErrRateLimited) || errors.Is(err, directory.ErrUnavailable) {
		return fmt.Errorf("%w: %w", backend.ErrUnavailable, err)
	}
	var refused *directory.Error
	if !errors.As(err, &refused) {
		return err
	}
	switch refused.Status {
	case http.StatusUnauthorized:
		return fmt.Errorf("unauthorized (401): the Workspace has not granted this key's client id the directory scopes, "+
			"or the impersonated admin does not exist in this tenant: %w", err)
	case http.StatusForbidden:
		return fmt.Errorf("forbidden (403): the impersonated admin lacks the Admin console privileges to read "+
			"users and groups, or the Admin SDK API is not enabled: %w", err)
	default:
		return err
	}
}
