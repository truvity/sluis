package audit

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	auditv1 "github.com/truvity/sluis/audit/sdk/gen/audit/v1"
	"github.com/truvity/sluis/audit/sdk/record"
	"google.golang.org/protobuf/types/known/structpb"
)

// This file is the whole vocabulary: one constructor per action the catalogue
// declares, each spelling its action once. A caller says what happened in Go
// types; the kinds, target types and data are chosen here, so they cannot
// drift between call sites.

// Actor is who acted.
type Actor struct {
	Kind string
	ID   string
}

// Person is a member of the organisation, by the address the directory knows
// them by.
func Person(address string) Actor {
	return Actor{Kind: "person", ID: strings.ToLower(strings.TrimSpace(address))}
}

// RecoveryIdentity is whoever signed in by recovery, by the identity it
// completes as.
func RecoveryIdentity(id string) Actor { return Actor{Kind: "recovery", ID: id} }

// CI is a CI job, by the repository it runs for.
func CI(id string) Actor { return Actor{Kind: "ci", ID: id} }

// Workload is a cluster workload, by its service account.
func Workload(id string) Actor { return Actor{Kind: "workload", ID: id} }

// System is sluis acting on its own.
func System() Actor { return Actor{Kind: "system"} }

// Identified is whoever an identity string names, where only the string is
// known: an address is a person, a service account or an AWS role a workload, a
// repository a CI job. A recovery sign-in completes as a service account,
// so what it does afterwards is recorded as that workload's; the sign-in
// itself is recorded as recovery.
func Identified(id string) Actor {
	switch {
	case id == "" || id == "system":
		return System()
	case strings.HasPrefix(id, "system:serviceaccount:"), strings.HasPrefix(id, "aws:"):
		return Workload(id)
	case strings.HasPrefix(id, "github:"):
		return CI(id)
	default:
		return Person(id)
	}
}

// Anonymous is a caller refused before it proved who it is.
func Anonymous() Actor { return Actor{Kind: "anonymous", ID: "anonymous"} }

// Outcome is how an action ended.
type Outcome struct {
	Result auditv1.Outcome_Result
	Reason string
}

// Succeeded is an action that did what it was asked.
func Succeeded() Outcome { return Outcome{Result: auditv1.Outcome_RESULT_SUCCESS} }

// Denied is an action refused on purpose: a policy, a rule, a check.
func Denied(reason string) Outcome {
	return Outcome{Result: auditv1.Outcome_RESULT_DENIED, Reason: reason}
}

// Failed is an action that was allowed and did not complete.
func Failed(reason string) Outcome {
	return Outcome{Result: auditv1.Outcome_RESULT_FAILURE, Reason: reason}
}

// Succeeded reports whether the outcome is a success.
func (o Outcome) Succeeded() bool { return o.Result == auditv1.Outcome_RESULT_SUCCESS }

// ---------------------------------------------------------------- signing in

// SignedIn is a person signing in to a client, or being refused.
func SignedIn(actor Actor, client, how string, o Outcome) *record.Record {
	return build("roster.person.signed_in", actor, o,
		subjectOf(actor), []*record.Target{targetClient(client)}, data{"how": how})
}

// SignedInSession is a person signing in to a client at the issuer, with
// the class of the chain the sign-in opens and its computed deadline
// (docs/decisions/0040-agent-class-sessions.md, decision 8): `agent` for a
// background host that keeps its own refresh token, `interactive` for a
// person at a browser. An empty class or a zero deadline is left out, as for
// a refusal that decided neither.
func SignedInSession(actor Actor, client, how, class string, deadline time.Time, o Outcome) *record.Record {
	d := data{"how": how, "class": class}
	if !deadline.IsZero() {
		d["deadline"] = deadline.UTC().Format(time.RFC3339)
	}
	return build("roster.person.signed_in", actor, o,
		subjectOf(actor), []*record.Target{targetClient(client)}, d)
}

// RecoverySignedIn is a sign-in by recovery, which bypasses the directory.
// The catalogue declares it block: it is kept before it succeeds.
func RecoverySignedIn(actor Actor, client, how string, o Outcome) *record.Record {
	return build("roster.recovery.signed_in", actor, o,
		subjectOf(actor), []*record.Target{targetClient(client)}, data{"how": how})
}

// RecoveryDisabled is an operator turning the recovery sign-in off for the
// installation from the console, with how many recovery sign-ins and client
// sessions went with it (docs/decisions/0075). repeat says the switch was
// already thrown and this only ended recovery sessions it found. The catalogue
// declares it block: it is tried durably, and the switch does not wait for it.
func RecoveryDisabled(actor Actor, installation, generation string, signIns, sessions int, repeat bool, o Outcome) *record.Record {
	d := data{"installation": installation, "generation": generation, "sign_ins_ended": signIns, "sessions_ended": sessions}
	if repeat {
		d["repeat"] = true
	}
	return build("roster.recovery.disabled", actor, o, subjectOf(actor),
		[]*record.Target{{Type: "installation", Id: installation}}, d)
}

// TokenExchanged is a token exchange for one client, by the kind of proof
// presented.
//
// by names who acted for the actor, for a delegated exchange (RFC 8693
// `actor_token`): the actor is the person whose token was minted, and by is the
// workload that presented it. At most one; none for an exchange of one's own
// proof.
func TokenExchanged(actor Actor, audience, proof string, o Outcome, by ...ActedBy) *record.Record {
	return build("roster.token.exchanged", actor, o,
		subjectOf(actor), []*record.Target{targetClient(audience)}, actedBy(data{"proof": proof}, by))
}

// ActedBy is the party that acted for a token exchange's subject: the
// actor_token's identity, and the kind of proof it was (ci or workload).
type ActedBy struct {
	ID    string
	Proof string
}

// actedBy adds the first of by to d.
func actedBy(d data, by []ActedBy) data {
	if len(by) > 0 {
		d["acted_by"] = by[0].ID
		d["acted_by_proof"] = by[0].Proof
	}
	return d
}

// Device is what the device authorization grant (RFC 8628) records about one
// device code: what the device sent when it asked, which is what the
// approval page shows the person. Never the device code or the user code.
type Device struct {
	// Ref joins the records of one device code: a short hash of the hash it
	// is kept under, the same on its issue, approval or denial and expiry.
	// It opens nothing.
	Ref string
	// Client is the client the code signs a person in to.
	Client string
	// UserAgent is the User-Agent of the device's request, already cut.
	UserAgent string
	// From is the address the device asked from.
	From string
	// Expires is when the code stops being answerable.
	Expires time.Time
}

func (d Device) data() data {
	out := data{"device": d.Ref, "user_agent": d.UserAgent, "requested_from": d.From}
	if !d.Expires.IsZero() {
		out["expires_at"] = d.Expires.UTC().Format(time.RFC3339)
	}
	return out
}

// DeviceIssued is a device code issued to a device, or refused. The device
// has proved nothing, so the actor is anonymous; its address is in the
// record's context.
func DeviceIssued(d Device, o Outcome) *record.Record {
	return build("roster.device.issued", Anonymous(), o, nil, []*record.Target{targetClient(d.Client)}, d.data())
}

// DeviceApproved is a signed-in person approving a device code.
func DeviceApproved(actor Actor, d Device, o Outcome) *record.Record {
	return build("roster.device.approved", actor, o, subjectOf(actor), []*record.Target{targetClient(d.Client)}, d.data())
}

// DeviceDenied is a signed-in person denying a device code.
func DeviceDenied(actor Actor, d Device, o Outcome) *record.Record {
	return build("roster.device.denied", actor, o, subjectOf(actor), []*record.Target{targetClient(d.Client)}, d.data())
}

// DeviceExpired is a device code that ran out unanswered, recorded once,
// at the first poll after it did.
func DeviceExpired(d Device) *record.Record {
	return build("roster.device.expired", System(), Succeeded(), nil, []*record.Target{targetClient(d.Client)}, d.data())
}

// Refusal is the policy's evaluation behind a refused token exchange or
// sign-in: why, for which audience, what was missing, what was held. The
// caller is told "not authorised" and a request id; this is what the record
// under that id keeps, and the trail is access-controlled where a response is
// not.
type Refusal struct {
	// Code is the reason in a word an alert can match: unknown_audience,
	// not_admitted, subject_token_refused, directory_unavailable, ...
	Code string
	// Audience is the client or audience the caller asked for.
	Audience string
	// Missing are the groups the audience requires, any of which would have
	// admitted the caller, and which the caller does not hold.
	Missing []string
	// Held are the groups the evaluation gave the caller.
	Held []string
	// Admitted says whether the evaluation admitted the caller, and AdmittedBy
	// by which of the required groups.
	Admitted   bool
	AdmittedBy []string
	// Directory is the state of what the groups were read from: live, held
	// (the last answer, kept while the directory is unreachable), unavailable,
	// or not_applicable for a proof no directory is asked about.
	Directory string
}

func (f Refusal) data(d data) data {
	d["reason_code"] = f.Code
	d["audience"] = f.Audience
	d["missing_requires"] = f.Missing
	d["held_groups"] = f.Held
	d["admitted"] = f.Admitted
	d["admitted_by"] = f.AdmittedBy
	d["directory"] = f.Directory
	return d
}

// TokenExchangeRefused is a refused token exchange with the evaluation behind
// the refusal.
// by is [TokenExchanged]'s.
func TokenExchangeRefused(actor Actor, audience, proof string, o Outcome, why Refusal, by ...ActedBy) *record.Record {
	return build("roster.token.exchanged", actor, o,
		subjectOf(actor), []*record.Target{targetClient(audience)}, why.data(actedBy(data{"proof": proof}, by)))
}

// SignInRefused is a refused sign-in with the evaluation behind the refusal.
// A recovery sign-in is its own action, as it is when it succeeds.
func SignInRefused(actor Actor, client, how string, recovery bool, o Outcome, why Refusal) *record.Record {
	action := "roster.person.signed_in"
	if recovery {
		action = "roster.recovery.signed_in"
	}
	return build(action, actor, o,
		subjectOf(actor), []*record.Target{targetClient(client)}, why.data(data{"how": how}))
}

// GitHubToken is what an installation token request asked for, or was given.
// Never the token.
type GitHubToken struct {
	Proof        string
	Org          string
	Grant        string
	Repositories []string
	Permissions  string
	Installation int64
	ExpiresAt    time.Time
}

// GitHubTokenMinted is one installation token request, minted or refused.
func GitHubTokenMinted(actor Actor, app string, t GitHubToken, o Outcome) *record.Record {
	d := data{
		"proof": t.Proof, "org": t.Org, "grant": t.Grant,
		"repositories": t.Repositories, "permissions": t.Permissions,
	}
	if t.Installation != 0 {
		d["installation"] = strconv.FormatInt(t.Installation, 10)
	}
	if !t.ExpiresAt.IsZero() {
		d["expires_at"] = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return build("roster.github_token.minted", actor, o,
		subjectOf(actor), []*record.Target{{Type: "github_app", Id: app}}, d)
}

// ------------------------------------------------------- backup and restore

func targetBackup(id string) *record.Target { return &record.Target{Type: "backup", Id: id} }

// BackupRun is what a finished backup run holds, or how a failed one ended.
// Counts and words only: never a record, a key or a name inside the archive.
type BackupRun struct {
	Installation string
	// Trigger is what started the run: schedule, run or cli.
	Trigger string
	Modules int
	Records int64
	Chunks  int
	Resumed bool
	// Reason is a short word for a failure: export, archive, key, maintenance
	// or canceled.
	Reason string
	// ObjectKey, ObjectSize and ObjectSHA256 describe the encrypted object,
	// SidecarSHA256 the sidecar as written, and Recipients are the SHA-256 of
	// each age recipient it was encrypted to (backup.Fingerprints). A restore
	// requires the backup it fetched to match them. Set on a completed run.
	ObjectKey     string
	ObjectSize    int64
	ObjectSHA256  string
	SidecarSHA256 string
	Recipients    []string
}

func (b BackupRun) data() data {
	d := data{"installation": b.Installation, "trigger": b.Trigger, "modules": b.Modules, "records": b.Records,
		"chunks": b.Chunks, "reason": b.Reason}
	if b.Resumed {
		d["resumed"] = true
	}
	if b.ObjectSHA256 != "" {
		d["object_key"], d["object_size"], d["object_sha256"] = b.ObjectKey, b.ObjectSize, b.ObjectSHA256
		d["sidecar_sha256"], d["recipients"] = b.SidecarSHA256, b.Recipients
	}
	return d
}

// BackupCompleted is a backup written and its manifest sealed.
func BackupCompleted(actor Actor, id string, b BackupRun) *record.Record {
	return build("roster.backup.completed", actor, Succeeded(), subjectOf(actor), []*record.Target{targetBackup(id)}, b.data())
}

// BackupFailed is a backup that could not be completed.
func BackupFailed(actor Actor, id string, b BackupRun, detail string) *record.Record {
	return build("roster.backup.failed", actor, Failed(detail), subjectOf(actor), []*record.Target{targetBackup(id)}, b.data())
}

// BackupPruned is the retention pass deleting backups. removed are the ids of
// backups, orphans the ids of runs that left chunks and no manifest, kept what
// remains, rule the retention in force.
func BackupPruned(actor Actor, removed, orphans []string, kept int, rule string) *record.Record {
	targets := make([]*record.Target, 0, len(removed)+len(orphans))
	for _, id := range append(append([]string{}, removed...), orphans...) {
		targets = append(targets, targetBackup(id))
	}
	return build("roster.backup.pruned", actor, Succeeded(), subjectOf(actor), targets,
		data{"removed": removed, "orphans": orphans, "kept": kept, "rule": rule})
}

// Restore is what a restore record carries.
type Restore struct {
	Installation string
	Modules      int
	// Reason is a short word for a failure.
	Reason string
	// Unverified is set when the restore went ahead without the sealed record
	// of its backup, and Verification says why (backup.Verification).
	Unverified   bool
	Verification string
	// By is who asked, in their own words (the caller declares it).
	By string
}

func (r Restore) data() data {
	d := data{"installation": r.Installation, "role": "restore", "modules": r.Modules, "reason": r.Reason}
	if r.Unverified {
		d["unverified"], d["verification"] = true, r.Verification
	}
	if r.By != "" {
		d["by"] = r.By
	}
	return d
}

// RestoreStarted is a restore beginning.
func RestoreStarted(actor Actor, backupID string, r Restore) *record.Record {
	return build("roster.restore.started", actor, Succeeded(), subjectOf(actor), []*record.Target{targetBackup(backupID)}, r.data())
}

// RestoreUnverified is the decision to restore a backup the sealed audit trail
// does not vouch for. It is declared `block`: it is kept before the restore
// begins, or the restore is refused.
func RestoreUnverified(actor Actor, backupID string, r Restore) *record.Record {
	return build("roster.restore.unverified", actor, Succeeded(), subjectOf(actor), []*record.Target{targetBackup(backupID)}, r.data())
}

// RestoreCompleted is a restore that verified.
func RestoreCompleted(actor Actor, backupID string, r Restore) *record.Record {
	return build("roster.restore.completed", actor, Succeeded(), subjectOf(actor), []*record.Target{targetBackup(backupID)}, r.data())
}

// RestoreFailed is a restore that did not complete or did not verify.
func RestoreFailed(actor Actor, backupID string, r Restore, detail string) *record.Record {
	return build("roster.restore.failed", actor, Failed(detail), subjectOf(actor), []*record.Target{targetBackup(backupID)}, r.data())
}

// ------------------------------------------------------------- maintenance

// Maintenance is what a change of the maintenance flag carries.
type Maintenance struct {
	Installation string
	// State is the state set (migration), or MaintenanceCleared when lifted.
	State string
	// Modules is how many tables carry the flag after (set) or before (lifted).
	Modules int
	Reason  string
	// Forced is set when the flag lifted was a restore's.
	Forced bool
}

// MaintenanceCleared is [Maintenance.State] of a flag that was lifted.
const MaintenanceCleared = "cleared"

// MaintenanceChanged is an operator setting or lifting the migration freeze.
func MaintenanceChanged(actor Actor, m Maintenance) *record.Record {
	d := data{"installation": m.Installation, "state": m.State, "modules": m.Modules, "reason": m.Reason}
	if m.Forced {
		d["forced"] = true
	}
	return build("roster.maintenance.changed", actor, Succeeded(), subjectOf(actor),
		[]*record.Target{{Type: "installation", Id: m.Installation}}, d)
}

// MaintenanceFailed is a change of the maintenance flag that was recorded and
// then did not happen, or did not complete.
func MaintenanceFailed(actor Actor, m Maintenance, detail string) *record.Record {
	d := data{"installation": m.Installation, "state": m.State, "modules": m.Modules, "reason": m.Reason}
	return build("roster.maintenance.changed", actor, Failed(detail), subjectOf(actor),
		[]*record.Target{{Type: "installation", Id: m.Installation}}, d)
}

// ------------------------------------------------------- operator migration

// The phases of a record an operator's command keeps twice.
const (
	// PhaseStarted is kept before the command's first write.
	PhaseStarted = "started"
	// PhaseCompleted is kept after its last one.
	PhaseCompleted = "completed"
)

// SecretsPrune is what `sluis migrate v5 prune` recorded (v1.77.0 and
// earlier): names and counts, never a value. The action stays in the catalogue
// so that the archived records still read.
type SecretsPrune struct {
	// Installation is the layout v5 side, From the layout v4 one.
	Installation, From string
	Phase              string
	// Plan is the confirmed plan hash.
	Plan string
	// Planned, Deleted and Kept are counts of parameters.
	Planned, Deleted, Kept int
	// Names are the parameters to delete.
	Names []string
}

// SecretsPruned is an operator deleting the layout v4 parameters a migration
// carried. The catalogue declares it block: the started record is kept before
// the first delete.
func SecretsPruned(actor Actor, p SecretsPrune, o Outcome) *record.Record {
	return build("roster.secrets.pruned", actor, o, subjectOf(actor),
		[]*record.Target{{Type: "installation", Id: p.Installation}},
		data{"installation": p.Installation, "from": p.From, "phase": p.Phase, "plan": p.Plan,
			"planned": p.Planned, "deleted": p.Deleted, "kept": p.Kept, "names": p.Names})
}

// MigrationCopy is what `sluis migrate v5 copy` recorded (v1.77.0 and
// earlier): counts and names. The action stays in the catalogue so that the
// archived records still read.
type MigrationCopy struct {
	// Installation is the layout v5 side, From the layout v4 one.
	Installation, From string
	Phase              string
	Overwrite          bool
	// Written counts the items written, Replaced those of them that replace a
	// destination value that differed, ReplacedNames their names.
	Written, Replaced int
	ReplacedNames     []string
}

// MigrationCopied is an operator copying a layout v4 installation into a
// layout v5 one. The catalogue declares it block.
func MigrationCopied(actor Actor, c MigrationCopy, o Outcome) *record.Record {
	return build("roster.migration.copied", actor, o, subjectOf(actor),
		[]*record.Target{{Type: "installation", Id: c.Installation}},
		data{"installation": c.Installation, "from": c.From, "phase": c.Phase, "overwrite": c.Overwrite,
			"written": c.Written, "replaced": c.Replaced, "replaced_names": c.ReplacedNames})
}

// ---------------------------------------------------------------- Cloudflare

// The variants of a minted Cloudflare token.
const (
	// CloudflareStored is the token sluis mints on its schedule and keeps at
	// external/cloudflare/<preset>.
	CloudflareStored = "stored"
	// CloudflareOnDemand is a token minted for one caller.
	CloudflareOnDemand = "on_demand"
)

// CloudflareToken is what a mint did. Never the value.
type CloudflareToken struct {
	// Variant is [CloudflareStored] or [CloudflareOnDemand].
	Variant string
	// R2 says the preset hands out R2 (S3) credentials.
	R2        bool
	Account   string
	TokenID   string
	ExpiresOn time.Time
}

func targetCloudflarePreset(preset string) *record.Target {
	return &record.Target{Type: "cloudflare_preset", Id: preset}
}

func cloudflareKind(r2 bool) string {
	if r2 {
		return "r2"
	}
	return "token"
}

// CloudflareTokenMinted is a Cloudflare token minted from a preset's prototype:
// for the preset's stored document by sluis (System), or on demand for a
// caller.
func CloudflareTokenMinted(actor Actor, preset string, t CloudflareToken) *record.Record {
	d := data{"variant": t.Variant, "kind": cloudflareKind(t.R2), "account": t.Account, "credential_id": t.TokenID}
	if !t.ExpiresOn.IsZero() {
		d["expires_on"] = rfc3339(t.ExpiresOn)
	}
	return build("roster.cloudflare.token.minted", actor, Succeeded(), subjectOf(actor),
		[]*record.Target{targetCloudflarePreset(preset)}, d)
}

// CloudflareTokenRefused is a token not minted. reason is a short word
// (not_granted, lifetime_too_long, unknown_preset, prototype_active,
// prototype_forbidden, prototype_missing, minter_missing, cloudflare_error,
// store_error, and for an on-demand limit caller_cap, preset_cap,
// rate_limited or record_full); detail says what the check found, never a
// value. A caller who was not granted the preset is Denied, anything else
// Failed.
func CloudflareTokenRefused(actor Actor, preset, variant, reason, detail string, denied bool) *record.Record {
	o := Failed(reason)
	if denied {
		o = Denied(reason)
	}
	return build("roster.cloudflare.token.refused", actor, o, subjectOf(actor),
		[]*record.Target{targetCloudflarePreset(preset)}, data{"variant": variant, "reason": reason, "detail": detail})
}

// CloudflareTokensSwept is sluis deleting the expired tokens it minted for a
// preset: only names that carry its own prefix.
func CloudflareTokensSwept(preset, account string, ids []string) *record.Record {
	return build("roster.cloudflare.tokens.swept", System(), Succeeded(), nil,
		[]*record.Target{targetCloudflarePreset(preset)}, data{"account": account, "credential_ids": ids})
}

// CloudflareTokenRevoked is somebody deleting a live token of a preset.
func CloudflareTokenRevoked(actor Actor, preset, account, tokenID string) *record.Record {
	return build("roster.cloudflare.token.revoked", actor, Succeeded(), subjectOf(actor),
		[]*record.Target{targetCloudflarePreset(preset)}, data{"account": account, "credential_id": tokenID})
}

// ------------------------------------------------------------------ sessions

// SessionEnded is a person signing out, ending their sessions. spared are
// the client ids of the agent-class sessions the sign-out left running
// (docs/decisions/0040-agent-class-sessions.md, decision 7), one per
// session, sorted; none is left out of the record.
func SessionEnded(actor Actor, ended int, spared []string) *record.Record {
	return build("roster.session.ended", actor, Succeeded(), subjectOf(actor), nil, data{"ended": ended, "spared": spared})
}

// SessionRevoked is somebody revoking a person's sessions: at one client, or
// all of them when client is empty.
func SessionRevoked(actor Actor, person, client, scope string, ended int) *record.Record {
	var targets []*record.Target
	if client != "" {
		targets = []*record.Target{targetClient(client)}
	}
	return build("roster.session.revoked", actor, Succeeded(),
		personParty(person), targets, data{"scope": scope, "ended": ended})
}

// The scopes of a person's sessions revoked everywhere: every class and
// every sign-in ("Sign out everything", and every operator's revoke of a
// person), or one class of a person's own (docs/decisions/0040-agent-class-sessions.md,
// decision 7).
const (
	ScopeEverywhere         = "everywhere"
	ScopeEveryBrowserAndApp = "every_browser_and_app"
	ScopeEveryAgent         = "every_agent"
	// ScopeClientEveryIdentity is an operator ending one client's sessions
	// for every person: the record names the client and no subject.
	ScopeClientEveryIdentity = "client_every_identity"
)

// SessionsRevokedByClass is a person ending one class of their own
// sessions everywhere: ScopeEveryBrowserAndApp ends the interactive class
// and every browser sign-in and keeps the agent one, ScopeEveryAgent ends
// the agent class and keeps the rest.
func SessionsRevokedByClass(actor Actor, person, scope string, ended int, endedClass, keptClass string) *record.Record {
	return build("roster.session.revoked", actor, Succeeded(), personParty(person), nil,
		data{"scope": scope, "ended": ended, "ended_class": endedClass, "kept_class": keptClass})
}

// ScopeRefreshTokenReuse is the scope of a [SessionRevoked] record the
// issuer writes when it ends a session because one of its spent refresh
// tokens was presented after the grace window.
const ScopeRefreshTokenReuse = "refresh_token_reuse"

// ScopePreUpgradeCookie is the scope of a [SessionRevoked] record the
// issuer writes when a browser signs out with a cookie set before the
// cookie had a secret of its own: the cookie held the sign-in's id, which
// proves nothing about who presented it, so the actor is [Anonymous]
// rather than the person. It goes when that sign-out path does, one
// release after it was added.
const ScopePreUpgradeCookie = "pre_upgrade_cookie"

// ScopeSignInReplaced is the scope of a [SessionRevoked] record the
// issuer writes when another person signs in in a browser that held a
// live sign-in: the earlier person's sign-in and the sessions opened
// under it are ended, with the new person as the actor.
const ScopeSignInReplaced = "sign_in_replaced"

// SessionReuseRevoked is the issuer ending one of a person's sessions at a
// client because a refresh token already spent in it was presented again
// (RFC 9700 section 4.14.2).
//
// It names no browser sign-in: a sign-in's id is the value of its cookie,
// and nothing that is a credential goes into an audit record.
func SessionReuseRevoked(person, client string) *record.Record {
	return SessionRevoked(System(), person, client, ScopeRefreshTokenReuse, 1)
}

// SessionRefreshRefused is a session refused a refresh.
func SessionRefreshRefused(person, client, reason string) *record.Record {
	return build("roster.session.refresh_refused", System(), Denied(reason),
		personParty(person), []*record.Target{targetClient(client)}, nil)
}

// ------------------------------------------------------------ client secrets

// None of these holds a secret's value: the client, the times and the
// overlap.

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// ClientSecretCreated is the issuer making the secret of a generated client.
func ClientSecretCreated(client string, created time.Time) *record.Record {
	return build("roster.client.secret.created", System(), Succeeded(), nil,
		[]*record.Target{targetClient(client)}, data{"created": rfc3339(created)})
}

// ClientSecretAdopted is the issuer taking a secret that already existed as the
// client's stored secret, unchanged: source is `input` (the secret the
// installation delivers) or `record` (a stored record that came back).
func ClientSecretAdopted(client, source string, created time.Time) *record.Record {
	return build("roster.client.secret.adopted", System(), Succeeded(), nil,
		[]*record.Target{targetClient(client)}, data{"source": source, "created": rfc3339(created)})
}

// ClientSecretRotated is somebody replacing the secret of a generated client.
// overlap is how long the old one stays accepted; discardedPrevious is set when
// that cut an earlier overlap short.
func ClientSecretRotated(
	actor Actor, client string, rotated time.Time, overlap time.Duration, previousValidUntil time.Time, discardedPrevious bool,
) *record.Record {
	return build("roster.client.secret.rotated", actor, Succeeded(), nil,
		[]*record.Target{targetClient(client)}, data{
			"rotated":              rfc3339(rotated),
			"overlap_seconds":      int(overlap / time.Second),
			"previous_valid_until": rfc3339(previousValidUntil),
			"discarded_previous":   discardedPrevious,
		})
}

// ClientSecretOrphaned is the issuer finding a stored secret with no generated
// client of that id in the policy. It is reported once.
func ClientSecretOrphaned(client string, orphaned time.Time) *record.Record {
	return build("roster.client.secret.orphaned", System(), Succeeded(), nil,
		[]*record.Target{targetClient(client)}, data{"orphaned": rfc3339(orphaned)})
}

// ClientSecretDeleted is somebody deleting the stored secret of a client that
// is no longer in the policy.
func ClientSecretDeleted(actor Actor, client string) *record.Record {
	return build("roster.client.secret.deleted", actor, Succeeded(), nil,
		[]*record.Target{targetClient(client)}, nil)
}

// ClientSecretDenied is a verified caller refused when managing a generated
// client's secret: action is rotate, show or purge, reason one of forbidden,
// wrong_audience, busy, not_generated, still_declared, no_record or bad_overlap.
// client is empty when the refusal came before the body was read. overlap is
// the requested overlap in seconds, where the request had one.
func ClientSecretDenied(actor Actor, client, action, reason string, overlap *int64) *record.Record {
	var targets []*record.Target
	if client != "" {
		targets = []*record.Target{targetClient(client)}
	}
	d := data{"action": action, "reason": reason}
	if overlap != nil {
		d["overlap_seconds"] = int(*overlap)
	}
	return build("roster.client.secret.denied", actor, Denied(reason), subjectOf(actor), targets, d)
}

// --------------------------------------------------------------- directories

// WorkspaceConnected is a directory connected, by consent or by key.
func WorkspaceConnected(actor Actor, workspace, backend, via string) *record.Record {
	return build("roster.workspace.connected", actor, Succeeded(), nil,
		[]*record.Target{targetWorkspace(workspace)}, data{"backend": backend, "via": via})
}

// WorkspaceReconnected is a connected directory given a new consent.
func WorkspaceReconnected(actor Actor, workspace, backend, via string) *record.Record {
	return build("roster.workspace.reconnected", actor, Succeeded(), nil,
		[]*record.Target{targetWorkspace(workspace)}, data{"backend": backend, "via": via})
}

// WorkspaceDisconnected is a directory disconnected.
func WorkspaceDisconnected(actor Actor, workspace string) *record.Record {
	return build("roster.workspace.disconnected", actor, Succeeded(), nil,
		[]*record.Target{targetWorkspace(workspace)}, nil)
}

// WorkspaceDomainsChanged is a change to the domains a directory answers for.
// No domains means every domain the tenant owns.
func WorkspaceDomainsChanged(actor Actor, workspace string, domains []string) *record.Record {
	return build("roster.workspace.domains_changed", actor, Succeeded(), nil,
		[]*record.Target{targetWorkspace(workspace)}, data{"domains": domains, "every": len(domains) == 0})
}

// WorkspaceGroupsChanged is a change to the groups served from a directory.
func WorkspaceGroupsChanged(actor Actor, workspace string, groups int) *record.Record {
	return build("roster.workspace.groups_changed", actor, Succeeded(), nil,
		[]*record.Target{targetWorkspace(workspace)}, data{"groups": groups})
}

// ------------------------------------------------------ GitHub organisations

// App is a GitHub App as the records name it: by the id sluis
// catalogues it under where it has one, its slug otherwise, with GitHub's
// id and, for a runner App, its tier in data.
type App struct {
	Name string
	ID   int64
	Slug string
	Tier string
}

func (a App) target() *record.Target {
	id := a.Name
	if id == "" {
		id = a.Slug
	}
	if id == "" {
		id = strconv.FormatInt(a.ID, 10)
	}
	return &record.Target{Type: "github_app", Id: id}
}

func (a App) created() data {
	return data{"app": strconv.FormatInt(a.ID, 10), "slug": a.Slug, "tier": a.Tier}
}

func (a App) installed(installation int64) data {
	return data{"app": strconv.FormatInt(a.ID, 10), "installation": strconv.FormatInt(installation, 10), "tier": a.Tier}
}

// GitHubAppCreated is the organisation App created for an organisation.
func GitHubAppCreated(actor Actor, org string, app App) *record.Record {
	return build("roster.github_app.created", actor, Succeeded(), nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.created())
}

// GitHubOrgConnected is an organisation connected by installing its App.
// owner is the directory workspace id recorded as its owner, empty when
// only the installation-wide roles operate it.
func GitHubOrgConnected(actor Actor, org string, app, installation int64, owner string) *record.Record {
	return build("roster.github_org.connected", actor, Succeeded(), nil,
		[]*record.Target{targetOrg(org)},
		data{"app": strconv.FormatInt(app, 10), "installation": strconv.FormatInt(installation, 10), "owner": ownerWord(owner)})
}

// ownerWord spells an empty owner, which is a decision, as "none".
func ownerWord(owner string) string {
	if owner == "" {
		return "none"
	}
	return owner
}

// GitHubPassRequested is an operator asking the controller to pass over an
// organisation now rather than at its next interval.
func GitHubPassRequested(actor Actor, org string) *record.Record {
	return build("roster.github_org.pass_requested", actor, Succeeded(), nil, []*record.Target{targetOrg(org)}, nil)
}

// GitHubOrgOwnerChanged is an organisation's recorded owner changed by the
// installation-wide operator. from and to are directory workspace ids, empty
// for none.
func GitHubOrgOwnerChanged(actor Actor, org, from, to string) *record.Record {
	return build("roster.github_org.owner_changed", actor, Succeeded(), nil,
		[]*record.Target{targetOrg(org)}, data{"from": ownerWord(from), "to": ownerWord(to)})
}

// GitHubOrgAppSwitched is an organisation moved by the controller from the App
// its record named to the App the installation declares for it
// (`controllers.github.appRefs`), once the declared App is created under the
// organisation and installed there. from and to are catalogue App ids; the
// App it leaves is neither uninstalled nor removed.
func GitHubOrgAppSwitched(org, from, to string) *record.Record {
	return build("roster.github_org.app_switched", System(), Succeeded(), nil,
		[]*record.Target{targetOrg(org)}, data{"from": from, "to": to})
}

// GitHubOrgDisconnected is an organisation disconnected; reason is what the
// disconnect had to say, if anything.
func GitHubOrgDisconnected(actor Actor, org string, uninstalled bool, reason string) *record.Record {
	o := Succeeded()
	o.Reason = reason
	return build("roster.github_org.disconnected", actor, o, nil,
		[]*record.Target{targetOrg(org)}, data{"uninstalled": uninstalled})
}

// GitHubRemovalsConfirmed is an operator confirming removals the safety
// breaker held.
func GitHubRemovalsConfirmed(actor Actor, org, fingerprint string, affected, members int) *record.Record {
	return build("roster.github_removals.confirmed", actor, Succeeded(), nil,
		[]*record.Target{targetOrg(org)},
		data{"fingerprint": fingerprint, "affected": affected, "members": members})
}

// ---------------------------------------------------- GitHub: the other Apps

// LinkAppConnected is the account-linking App connected.
func LinkAppConnected(actor Actor, app App, owner string) *record.Record {
	return build("roster.link_app.connected", actor, Succeeded(), nil,
		[]*record.Target{app.target()}, data{"app": strconv.FormatInt(app.ID, 10), "owner": owner})
}

// LinkAppDisconnected is the account-linking App disconnected.
func LinkAppDisconnected(actor Actor, app App, invalidated int) *record.Record {
	return build("roster.link_app.disconnected", actor, Succeeded(), nil,
		[]*record.Target{app.target()}, data{"invalidated": invalidated})
}

// CatalogueAppCreated is a catalogued App created.
func CatalogueAppCreated(actor Actor, org string, app App) *record.Record {
	return build("roster.catalogue_app.created", actor, Succeeded(), nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.created())
}

// CatalogueAppInstalled is a catalogued App installed.
func CatalogueAppInstalled(actor Actor, org string, app App, installation int64) *record.Record {
	return build("roster.catalogue_app.installed", actor, Succeeded(), nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.installed(installation))
}

// InstallationFoundByRecheck is the reason of an installed record written
// when a re-check, not the setup redirect, found the installation: the owner
// installed the App on GitHub directly, outside the console's Install flow.
const InstallationFoundByRecheck = "found by re-check"

// CatalogueAppInstallationFound is a catalogued App's installation found by a
// re-check and recorded: the same action as CatalogueAppInstalled, with the
// reason saying how it came to be known.
func CatalogueAppInstallationFound(actor Actor, org string, app App, installation int64) *record.Record {
	o := Succeeded()
	o.Reason = InstallationFoundByRecheck
	return build("roster.catalogue_app.installed", actor, o, nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.installed(installation))
}

// CatalogueAppDisconnected is a catalogued App disconnected.
func CatalogueAppDisconnected(actor Actor, org string, app App, uninstalled bool, reason string) *record.Record {
	o := Succeeded()
	o.Reason = reason
	return build("roster.catalogue_app.disconnected", actor, o, nil,
		[]*record.Target{app.target(), targetOrg(org)}, data{"uninstalled": uninstalled})
}

// The steps of setting or rotating a catalogued App's webhook secret, in the
// order a rotation takes them.
const (
	// WebhookConfigured is the webhook's URL and first secret set on GitHub,
	// right after the App was created.
	WebhookConfigured = "configured"
	// WebhookStaged is a new secret kept where the consumers read it, before
	// GitHub is told.
	WebhookStaged = "staged"
	// WebhookVerified is the new target answering a signed ping with the new
	// secret: the consumer holds it.
	WebhookVerified = "verified"
	// WebhookRotated is GitHub told to sign with the new secret.
	WebhookRotated = "rotated"
	// WebhookRestored is the previous secret put back after a rotation
	// stopped before GitHub was told.
	WebhookRestored = "restored"
)

// CatalogueAppWebhookChanged is one step of setting or rotating a catalogued
// App's webhook secret; a step that did not complete is Failed, with its
// reason. Neither the secret nor the target URL is recorded: a Kargo
// receiver's path is derived from the secret.
func CatalogueAppWebhookChanged(actor Actor, org string, app App, step string, o Outcome) *record.Record {
	return build("roster.catalogue_app.webhook_changed", actor, o, nil,
		[]*record.Target{app.target(), targetOrg(org)}, data{"step": step})
}

// RunnerAppCreated is a runner App created.
func RunnerAppCreated(actor Actor, org string, app App) *record.Record {
	return build("roster.runner_app.created", actor, Succeeded(), nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.created())
}

// RunnerAppInstalled is a runner App installed.
func RunnerAppInstalled(actor Actor, org string, app App, installation int64) *record.Record {
	return build("roster.runner_app.installed", actor, Succeeded(), nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.installed(installation))
}

// RunnerAppInstallationFound is a runner App's installation found by a
// re-check and recorded: the same action as RunnerAppInstalled, with the
// reason saying how it came to be known.
func RunnerAppInstallationFound(actor Actor, org string, app App, installation int64) *record.Record {
	o := Succeeded()
	o.Reason = InstallationFoundByRecheck
	return build("roster.runner_app.installed", actor, o, nil,
		[]*record.Target{app.target(), targetOrg(org)}, app.installed(installation))
}

// RunnerAppDisconnected is a runner App disconnected.
func RunnerAppDisconnected(actor Actor, org string, app App, uninstalled bool, reason string) *record.Record {
	o := Succeeded()
	o.Reason = reason
	return build("roster.runner_app.disconnected", actor, o, nil,
		[]*record.Target{app.target(), targetOrg(org)}, data{"uninstalled": uninstalled, "tier": app.Tier})
}

// ---------------------------------------------------------- GitHub: accounts

// GitHubLinkCreated is a person linking their own GitHub account.
func GitHubLinkCreated(person, login string) *record.Record {
	return build("roster.github_link.created", Person(person), Succeeded(),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// GitHubLinkMatched is an account linked because its profile publishes the
// person's work address.
func GitHubLinkMatched(person, login, reason string) *record.Record {
	return build("roster.github_link.matched", System(), withReason(reason),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// GitHubLinkImported is an operator importing a link.
func GitHubLinkImported(actor Actor, person, login, reason string) *record.Record {
	return build("roster.github_link.imported", actor, withReason(reason),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// GitHubLinkMoved is a link moved to another address of the same person.
func GitHubLinkMoved(person, login, reason string) *record.Record {
	return build("roster.github_link.moved", System(), withReason(reason),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// GitHubLinkNarrowed is a link that lost some of its addresses.
func GitHubLinkNarrowed(person, login, reason string) *record.Record {
	return build("roster.github_link.narrowed", System(), withReason(reason),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// GitHubLinkUnverifiable is a link that can no longer be verified.
func GitHubLinkUnverifiable(person, login, reason string) *record.Record {
	return build("roster.github_link.unverifiable", System(), withReason(reason),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// GitHubLinkLost is a link lost.
func GitHubLinkLost(person, login, reason string) *record.Record {
	return build("roster.github_link.lost", System(), withReason(reason),
		personParty(person), []*record.Target{targetAccount(login)}, nil)
}

// ----------------------------------------------------------- GitHub: members

// Member is one person on a GitHub organisation or team, as the controller
// sees them: the address the directory knows, the login GitHub knows, either
// of which may be missing.
type Member struct {
	Person string
	Org    string
	Team   string
	Login  string
	Role   string
}

func (m Member) targets() []*record.Target {
	place := targetOrg(m.Org)
	if m.Team != "" {
		place = &record.Target{Type: "team", Id: m.Org + "/" + m.Team}
	}
	out := []*record.Target{place}
	if m.Login != "" {
		out = append(out, targetAccount(m.Login))
	}
	return out
}

// GitHubMemberInvited is a person invited to an organisation or team.
func GitHubMemberInvited(m Member, o Outcome) *record.Record {
	return build("roster.github_member.invited", System(), o, personParty(m.Person), m.targets(), data{"role": m.Role})
}

// GitHubMemberAdded is a person added to a team.
func GitHubMemberAdded(m Member, o Outcome) *record.Record {
	return build("roster.github_member.added", System(), o, personParty(m.Person), m.targets(), data{"role": m.Role})
}

// GitHubMemberRoleSet is a person's role on a team changed.
func GitHubMemberRoleSet(m Member, o Outcome) *record.Record {
	return build("roster.github_member.role_set", System(), o, personParty(m.Person), m.targets(), data{"role": m.Role})
}

// GitHubMemberRemoved is a person removed from an organisation or team.
func GitHubMemberRemoved(m Member, o Outcome) *record.Record {
	return build("roster.github_member.removed", System(), o, personParty(m.Person), m.targets(), data{"role": m.Role})
}

// GitHubMemberHeld is a change to a person's membership that is held for an
// operator. It is a failure with the reason it is held: the change the
// directory asked for has not happened.
func GitHubMemberHeld(m Member, change, reason string) *record.Record {
	return build("roster.github_member.held", System(), Failed(reason),
		personParty(m.Person), m.targets(), data{"change": change})
}

// GitHubOwnerReported is an organisation owner reported rather than removed.
func GitHubOwnerReported(m Member, change, reason string) *record.Record {
	o := Succeeded()
	o.Reason = reason
	return build("roster.github_owner.reported", System(), o,
		personParty(m.Person), m.targets(), data{"change": change})
}

// ------------------------------------------------ GitHub: organisation settings

// GitHubOrgSettingChanged is one change to a GitHub organisation's Actions
// variable, Actions secret or code security configuration: made by the
// controller in enforce mode, or found and not made in report mode, which the
// mode says. kind is `variable`, `secret` or `security_configuration` and
// action one of `create`, `update`, `delete`, `attach` and `detach`. The
// record names the setting and never carries a value.
func GitHubOrgSettingChanged(org, kind, name, action, mode string, o Outcome) *record.Record {
	return build("roster.github_org_setting.changed", System(), o, nil, []*record.Target{targetOrg(org)},
		data{"kind": kind, "name": name, "action": action, "mode": mode})
}

// GitHubOrgSettingAdopted is a GitHub organisation's setting the controller did
// not create, taken into its record in enforce mode (ADR 0082): kind is
// `variable`, `secret` or `security_configuration`, and how is `matched` (it
// equalled the document's, and nothing was written to GitHub) or `overwrite` (a
// secret, written over with the document's value). The record names the setting
// and never carries a value.
func GitHubOrgSettingAdopted(org, kind, name, how string) *record.Record {
	return build("roster.github_org_setting.adopted", System(), Succeeded(), nil, []*record.Target{targetOrg(org)},
		data{"kind": kind, "name": name, "how": how})
}

// GitHubOrgSettingsRefused is an organisation's settings document not applied:
// outcome is `unreadable`, `refused` or `failed`, and reason says why.
func GitHubOrgSettingsRefused(org, outcome, mode, reason string) *record.Record {
	return build("roster.github_org_settings.refused", System(), Failed(reason), nil, []*record.Target{targetOrg(org)},
		data{"outcome": outcome, "mode": mode})
}

// ------------------------------------------------------------------- helpers

type data map[string]any

// unsupportedData is told of a data value whose type [data.proto] does not
// handle. It logs an error; a test replaces it with a failure.
var unsupportedData atomic.Pointer[func(key string, v any)]

func init() {
	f := func(key string, v any) {
		slog.Default().ErrorContext(context.Background(), "an audit record carries a value of a type its builder does not handle; it is recorded as text",
			slog.String("key", key), slog.String("type", fmt.Sprintf("%T", v)))
	}
	unsupportedData.Store(&f)
}

func build(action string, actor Actor, o Outcome, subject *record.Party, targets []*record.Target, d data) *record.Record {
	r := &record.Record{
		Action:   action,
		TenantId: Tenant,
		Actor:    &record.Actor{Kind: actor.Kind, Id: actor.ID},
		Subject:  subject,
		Targets:  targets,
		Outcome:  &record.Outcome{Result: o.Result, Reason: o.Reason},
	}
	if s := d.proto(); s != nil {
		r.Data = s
	}
	return r
}

// proto is the data as a record carries it, leaving out what is empty: an
// absent property says "not known", an empty one would say "known to be
// nothing".
func (d data) proto() *structpb.Struct {
	fields := map[string]*structpb.Value{}
	for k, v := range d {
		switch v := v.(type) {
		case string:
			if v != "" {
				fields[k] = structpb.NewStringValue(v)
			}
		case bool:
			fields[k] = structpb.NewBoolValue(v)
		case int:
			fields[k] = structpb.NewNumberValue(float64(v))
		case int64:
			fields[k] = structpb.NewNumberValue(float64(v))
		case []string:
			if len(v) > 0 {
				list := make([]*structpb.Value, 0, len(v))
				for _, s := range v {
					list = append(list, structpb.NewStringValue(s))
				}
				fields[k] = structpb.NewListValue(&structpb.ListValue{Values: list})
			}
		default:
			// A value of a type this builder does not know used to vanish
			// from the record without a word (an int64 did, and a backup's
			// record count with it). Say so, loudly, and keep the line.
			(*unsupportedData.Load())(k, v)
			fields[k] = structpb.NewStringValue(fmt.Sprint(v))
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &structpb.Struct{Fields: fields}
}

// subjectOf is the subject of an action a party does to itself: signing in,
// exchanging its own token. Nobody else is concerned, and the subject is
// named so that a reader asking "what concerned this person" finds it.
func subjectOf(a Actor) *record.Party {
	if a.ID == "" || a.Kind == "system" {
		return nil
	}
	return &record.Party{Kind: a.Kind, Id: a.ID}
}

func personParty(address string) *record.Party {
	address = strings.ToLower(strings.TrimSpace(address))
	if address == "" {
		return nil
	}
	return &record.Party{Kind: "person", Id: address}
}

func withReason(reason string) Outcome {
	o := Succeeded()
	o.Reason = reason
	return o
}

func targetClient(id string) *record.Target    { return &record.Target{Type: "client", Id: id} }
func targetWorkspace(id string) *record.Target { return &record.Target{Type: "workspace", Id: id} }
func targetOrg(login string) *record.Target    { return &record.Target{Type: "organisation", Id: login} }
func targetAccount(login string) *record.Target {
	// Trimmed the way Person is: under externalIdentifiersAreOpaque the writer
	// refuses an is_person target with whitespace in it, as one that reads as
	// something typed rather than minted.
	return &record.Target{Type: "github_account", Id: strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))}
}

// ----------------------------------------------------------------- Slack
//
// Everything below is recorded by the Slack controller and the console's
// Slack connect flow.

// SlackWorkspace is a Slack workspace as the records name it: by the key the
// policy gives it, with the Slack team id and App id where known.
type SlackWorkspace struct {
	Key  string
	Team string
	App  string
	// Owner is the directory workspace id recorded as the workspace's owner,
	// empty for none.
	Owner string
}

func targetSlackWorkspace(key string) *record.Target {
	return &record.Target{Type: "slack_workspace", Id: key}
}

func targetSlackChannel(key, name string) *record.Target {
	return &record.Target{Type: "slack_channel", Id: key + "/" + strings.TrimPrefix(strings.TrimSpace(name), "#")}
}

func targetSlackUser(id string) *record.Target {
	return &record.Target{Type: "slack_user", Id: strings.TrimSpace(id)}
}

// SlackWorkspaceConnected is a workspace connected from the console.
func SlackWorkspaceConnected(actor Actor, w SlackWorkspace) *record.Record {
	return build("roster.slack_workspace.connected", actor, Succeeded(), nil,
		[]*record.Target{targetSlackWorkspace(w.Key), {Type: "slack_app", Id: w.App}}, data{"team": w.Team, "app": w.App, "owner": ownerWord(w.Owner)})
}

// SlackWorkspaceOwnerChanged is a workspace's recorded owner changed by the
// installation-wide operator. from and to are directory workspace ids, empty
// for none.
func SlackWorkspaceOwnerChanged(actor Actor, key, from, to string) *record.Record {
	return build("roster.slack_workspace.owner_changed", actor, Succeeded(), nil,
		[]*record.Target{targetSlackWorkspace(key)}, data{"from": ownerWord(from), "to": ownerWord(to)})
}

// SlackWorkspaceConnectRefused is an install that Slack completed for a
// workspace other than the one recorded at its first install. The token it handed over
// was revoked and dropped, never kept.
func SlackWorkspaceConnectRefused(actor Actor, w SlackWorkspace, reason string) *record.Record {
	return build("roster.slack_workspace.connect_refused", actor, Denied(reason), nil,
		[]*record.Target{targetSlackWorkspace(w.Key), {Type: "slack_app", Id: w.App}}, data{"team": w.Team, "app": w.App})
}

// SlackWorkspaceDisconnected is a workspace disconnected from the console;
// revoked says whether the bot token was revoked at Slack.
func SlackWorkspaceDisconnected(actor Actor, w SlackWorkspace, revoked bool, reason string) *record.Record {
	return build("roster.slack_workspace.disconnected", actor, withReason(reason), nil,
		[]*record.Target{targetSlackWorkspace(w.Key), {Type: "slack_app", Id: w.App}}, data{"revoked": revoked})
}

// SlackChannel is a channel as the controller sees it: the workspace key, the
// channel's name and its Slack id.
type SlackChannel struct {
	Workspace string
	Name      string
	ID        string
	Private   bool
}

func (c SlackChannel) targets() []*record.Target {
	return []*record.Target{targetSlackWorkspace(c.Workspace), targetSlackChannel(c.Workspace, c.Name)}
}

func (c SlackChannel) data() data { return data{"id": c.ID, "private": c.Private} }

// SlackChannelCreated is a channel the Slack controller created.
func SlackChannelCreated(c SlackChannel, o Outcome) *record.Record {
	return build("roster.slack_channel.created", System(), o, nil, c.targets(), c.data())
}

// SlackChannelAdopted is an existing channel the Slack controller took over
// by id.
func SlackChannelAdopted(c SlackChannel, o Outcome) *record.Record {
	return build("roster.slack_channel.adopted", System(), o, nil, c.targets(), c.data())
}

// SlackChannelArchived is a channel archived in Slack by an operator who
// forgot its console record and asked for it; the outcome says whether Slack
// did it.
func SlackChannelArchived(actor Actor, c SlackChannel, o Outcome) *record.Record {
	return build("roster.slack_channel.archived", actor, o, nil, c.targets(), c.data())
}

// SlackMember is one person in one Slack channel: the address the directory
// knows, the Slack user id (which may be missing), the groups bound to the
// channel that admit them and the reason for the change.
type SlackMember struct {
	Person  string
	Channel SlackChannel
	User    string
	Groups  []string
	Reason  string
}

func (m SlackMember) targets() []*record.Target {
	out := m.Channel.targets()
	if m.User != "" {
		out = append(out, targetSlackUser(m.User))
	}
	return out
}

func (m SlackMember) data() data { return data{"reason": m.Reason, "groups": m.Groups} }

// SlackMemberInvited is a person invited to a channel.
func SlackMemberInvited(m SlackMember, o Outcome) *record.Record {
	return build("roster.slack_member.invited", System(), o, personParty(m.Person), m.targets(), m.data())
}

// SlackMemberRemoved is a person removed from a private channel.
func SlackMemberRemoved(m SlackMember, o Outcome) *record.Record {
	return build("roster.slack_member.removed", System(), o, personParty(m.Person), m.targets(), m.data())
}

// SlackShared is a Slack Connect shared channel between two of the
// installation's own workspaces: the host, the guest, the channel on the host
// side and the invite.
type SlackShared struct {
	Host    string
	Guest   string
	Channel string
	ID      string
	Invite  string
}

func (s SlackShared) targets() []*record.Target {
	return []*record.Target{targetSlackWorkspace(s.Host), targetSlackWorkspace(s.Guest), targetSlackChannel(s.Host, s.Channel)}
}

func (s SlackShared) data() data {
	return data{"invite": s.Invite, "guest": s.Guest, "channel": s.ID}
}

// SlackSharedInvited is the host inviting another workspace's bot to a shared
// channel.
func SlackSharedInvited(s SlackShared, o Outcome) *record.Record {
	return build("roster.slack_shared.invited", System(), o, nil, s.targets(), s.data())
}

// SlackSharedAccepted is the guest side accepting a shared-channel invite.
func SlackSharedAccepted(s SlackShared, o Outcome) *record.Record {
	return build("roster.slack_shared.accepted", System(), o, nil, s.targets(), s.data())
}

// SlackActionHeld is a Slack change held for an operator, recorded once when
// it becomes held. It is a failure with the reason: what was asked for has not
// happened. The person and channel are optional.
func SlackActionHeld(workspace string, channel *SlackChannel, m *SlackMember, change, reason string) *record.Record {
	var subject *record.Party
	targets := []*record.Target{targetSlackWorkspace(workspace)}
	switch {
	case m != nil:
		subject, targets = personParty(m.Person), m.targets()
	case channel != nil:
		targets = channel.targets()
	}
	return build("roster.slack_action.held", System(), Failed(reason), subject, targets, data{"change": change})
}

// SlackRemovalsConfirmed is an operator confirming held removals; channel is
// empty when the confirmation covers the whole workspace.
func SlackRemovalsConfirmed(actor Actor, workspace, channel, fingerprint string, affected int) *record.Record {
	targets := []*record.Target{targetSlackWorkspace(workspace)}
	scope := "workspace"
	if channel != "" {
		targets = append(targets, targetSlackChannel(workspace, channel))
		scope = "channel"
	}
	return build("roster.slack_removals.confirmed", actor, Succeeded(), nil, targets,
		data{"fingerprint": fingerprint, "scope": scope, "affected": affected})
}

// SlackLeaverReported is a person gone from the directory who is still an
// active Slack member, reported rather than acted on.
func SlackLeaverReported(workspace, person, user, reason string) *record.Record {
	return build("roster.slack_leaver.reported", System(), withReason(reason), personParty(person),
		[]*record.Target{targetSlackWorkspace(workspace), targetSlackUser(user)}, data{"change": "remove"})
}

// AccessExplained is a look-up of what a proof would effectively be
// granted: an operator's, which succeeds, or a refused caller's, which is
// denied. The subject is the proof looked up (kind person, ci or workload);
// groups, clients and admitted are counts and never names. A refused look-up
// carries zero counts.
func AccessExplained(actor Actor, o Outcome, subjectKind, subjectID string, groups, clients, admitted int) *record.Record {
	var subject *record.Party
	if subjectID != "" {
		subject = &record.Party{Kind: subjectKind, Id: strings.ToLower(subjectID)}
	}
	return build("roster.access.explained", actor, o, subject, nil,
		data{"proof": subjectKind, "groups": groups, "clients": clients, "admitted": admitted})
}
