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
	v1 "atoom.id/directory/gen/atoom/directory/v1alpha1"
	workspace "atoom.id/directory/google"
	"connectrpc.com/connect"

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

// liveTimeout bounds a read somebody is waiting for: one account, its
// groups, a probe or the tenant. It covers the whole read, the wait for a
// free request included.
const liveTimeout = 10 * time.Second

// liveLimits ask once. A sign-in waits on a live read and falls back to
// the snapshot, and the probe has retries of its own, so a second round
// of them underneath would only add waiting.
//
// Concurrency is how many live requests of one Workspace are in flight at
// once; the rest wait, inside their own deadline. It bounds what is in
// flight and NOT the rate: at 100 ms an answer, 40 in flight are about
// 24,000 requests a minute, ten times the 2400 Directory API queries a
// minute Google documents per user and project. Nothing here limits the
// rate. Google also has a concurrent-requests limit per account, without a
// number; past either it answers 403 or 429.
// https://developers.google.com/workspace/admin/directory/v1/limits
var liveLimits = directory.Limits{Attempts: 1, Concurrency: 40}

// Backend reads one Google Workspace.
type Backend struct {
	// bulk reads whole listings, with the driver's retries; live answers
	// the reads somebody is waiting for.
	bulk, live *workspace.Directory
	admin      string
	cred       backend.Credential
	// timeout is liveTimeout; only tests shorten it.
	timeout time.Duration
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
	options := workspace.Options{Tokens: tokens, BaseURL: at.api, Account: admin, Domains: true,
		HTTPClient: &http.Client{Transport: inTime{http.DefaultTransport}}}
	bulk, err := workspace.New(options)
	if err != nil {
		return nil, fmt.Errorf("google: open the directory: %w", err)
	}
	options.Limits = liveLimits
	live, err := workspace.New(options)
	if err != nil {
		return nil, fmt.Errorf("google: open the directory: %w", err)
	}
	return &Backend{bulk: bulk, live: live, admin: admin, cred: cred, timeout: liveTimeout}, nil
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
	tenant, err := b.tenant(ctx)
	if err != nil {
		return backend.Tenant{}, fmt.Errorf("google: read the tenant: %w", reason(err))
	}
	return backend.Tenant{ID: tenant.GetId(), Domains: tenant.GetDomains()}, nil
}

// Probe implements [backend.Backend]: exercise the credential now.
//
// Reading the tenant is the port's way of it, and proves the whole chain:
// the key parses, the impersonation is granted, the scopes are present and
// the tenant answers.
func (b *Backend) Probe(ctx context.Context) error {
	if _, err := b.tenant(ctx); err != nil {
		return fmt.Errorf("google: probe: %w", reason(err))
	}
	return nil
}

func (b *Backend) tenant(ctx context.Context) (tenant *v1.GetTenantResponse, err error) {
	err = b.bounded(ctx, func(ctx context.Context) error {
		port, stop := serve(&held{Directory: b.live, caller: ctx})
		defer stop()
		response, err := port.GetTenant(ctx, connect.NewRequest(&v1.GetTenantRequest{}))
		if err == nil {
			tenant = response.Msg
		}
		return err
	})
	return tenant, err
}

// Accounts implements [backend.Backend]: every account in the tenant. A
// partial list is worse than none, and a stream that does not end cleanly
// gives none.
func (b *Backend) Accounts(ctx context.Context) ([]backend.Account, error) {
	port, stop := serve(&held{Directory: b.bulk, caller: ctx})
	defer stop()
	accounts, err := directory.ReadAccounts(ctx, port)
	if err != nil {
		return nil, fmt.Errorf("google: list the accounts: %w", reason(err))
	}
	var out []backend.Account
	for _, a := range accounts {
		out = append(out, account(a))
	}
	return out, nil
}

// Groups implements [backend.Backend]: every group with its members, all
// of it or an error. A snapshot short of one group would drop people out
// of their access without anything having changed.
//
// Only accounts with an address are members. A nested group is not: the
// hub's model is flat addresses, and passing a group's address up would
// let the resolver above expand it and grant access nobody has today. Nor
// is a member the directory types as external, or an account it lists
// with no address: both are counted ([backend.NoteOmissions]). A member of
// no known type fails the read, in the library's driver.
//
// A group or an account without an id or an address fails the read too,
// rather than being skipped: a list that is short takes access away with
// nothing having changed, and the last good snapshot takes none. When one
// group's members are what failed, the error names it by the directory's
// id of it.
func (b *Backend) Groups(ctx context.Context) ([]backend.Group, error) {
	reader := &held{Directory: b.bulk, caller: ctx}
	port, stop := serve(reader)
	defer stop()
	groups, err := directory.ReadGroups(ctx, port)
	if err != nil {
		err = reason(err)
		if id := reader.failedGroup(); id != "" {
			err = fmt.Errorf("the members of group %s: %w", id, err)
		}
		return nil, fmt.Errorf("google: list the groups: %w", err)
	}
	out := make([]backend.Group, len(groups))
	var omitted backend.Omissions
	for i, group := range groups {
		var members []string
		for _, m := range group.GetMembers() {
			switch kind := m.GetKind(); {
			case kind == v1.MemberKind_MEMBER_KIND_OTHER:
				omitted.External++
			case kind == v1.MemberKind_MEMBER_KIND_ACCOUNT && m.GetAddress() == "":
				omitted.WithoutAddress++
			case kind == v1.MemberKind_MEMBER_KIND_ACCOUNT:
				members = append(members, m.GetAddress())
			case kind != v1.MemberKind_MEMBER_KIND_GROUP && kind != v1.MemberKind_MEMBER_KIND_EVERYONE:
				return nil, fmt.Errorf("%w: google: list the groups: a member of a kind this hub does not know in group %q",
					backend.ErrUnavailable, group.GetId())
			}
		}
		out[i] = backend.Group{Email: group.GetAddress(), Members: members}
	}
	backend.NoteOmissions(ctx, omitted)
	return out, nil
}

// Account implements [backend.Backend]. A refusal that says absent is
// authoritative and is reported as found=false with no error; anything
// else is an error, from which nothing may be concluded.
func (b *Backend) Account(ctx context.Context, email string) (backend.Account, bool, error) {
	var found *v1.Account
	err := b.bounded(ctx, func(ctx context.Context) error {
		port, stop := serve(&held{Directory: b.live, caller: ctx})
		defer stop()
		response, err := port.GetAccount(ctx, connect.NewRequest(&v1.GetAccountRequest{Account: byAddress(email)}))
		if err == nil {
			found = response.Msg.GetAccount()
		}
		return err
	})
	switch {
	case directory.IsAbsent(err):
		return backend.Account{Email: strings.ToLower(email)}, false, nil
	case err != nil:
		return backend.Account{}, false, fmt.Errorf("google: read %s: %w", email, reason(err))
	}
	return account(found), true, nil
}

// GroupsOf implements [backend.Backend]: the groups one account is in. An
// address the tenant does not have is in no group here.
func (b *Backend) GroupsOf(ctx context.Context, email string) ([]string, error) {
	var groups []*v1.Group
	err := b.bounded(ctx, func(ctx context.Context) error {
		port, stop := serve(&held{Directory: b.live, caller: ctx})
		defer stop()
		response, err := port.ListGroupsOf(ctx, connect.NewRequest(&v1.ListGroupsOfRequest{Account: byAddress(email)}))
		if err == nil {
			groups = response.Msg.GetGroups()
		}
		return err
	})
	switch {
	case directory.IsAbsent(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("google: list the groups of %s: %w", email, reason(err))
	}
	var out []string
	for _, g := range groups {
		out = append(out, g.GetAddress())
	}
	return out, nil
}

func byAddress(email string) *v1.Ref {
	return &v1.Ref{By: &v1.Ref_Address{Address: strings.ToLower(email)}}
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

// account maps one account of the port. Only an active one is live: a
// suspended or archived one is not.
func account(a *v1.Account) backend.Account {
	return backend.Account{
		ID:         a.GetId(),
		Email:      a.GetAddress(),
		Live:       a.GetState() == v1.AccountState_ACCOUNT_STATE_ACTIVE,
		GivenName:  a.GetGivenName(),
		FamilyName: a.GetFamilyName(),
		Aliases:    a.GetAliases(),
	}
}

// bounded gives a read somebody is waiting for its own deadline. When
// that deadline passes and the caller's has not, the directory could not
// be asked; a caller's own context error is left as it is.
func (b *Backend) bounded(ctx context.Context, read func(context.Context) error) error {
	short, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	err := read(short)
	// The port's handler hears of the deadline from the request and may
	// answer "deadline exceeded" before this side's own timer has fired.
	expired := errors.Is(short.Err(), context.DeadlineExceeded) || connect.CodeOf(err) == connect.CodeDeadlineExceeded
	if err != nil && ctx.Err() == nil && expired {
		return fmt.Errorf("%w: %w", backend.ErrUnavailable, err)
	}
	return err
}
