package controller

import (
	"context"
	"log/slog"

	"github.com/truvity/sluis/audit/sdk/record"
	"github.com/truvity/sluis/internal/audit"
	"github.com/truvity/sluis/internal/githubapp"
	"github.com/truvity/sluis/internal/githubroster/orgsettings"
	"github.com/truvity/sluis/internal/githubroster/status"
	"github.com/truvity/sluis/storage/logattr"
)

// SettingsReader gives the source of one organisation's settings document and
// secrets (ADR 0080), or false when the installation names none for it.
type SettingsReader interface {
	For(org string) (orgsettings.Source, bool)
}

// maxAuditReason bounds the reason an audit record carries.
const maxAuditReason = 500

// settings is one organisation's settings pass: it reads the organisation's
// document, reconciles GitHub with it in the organisation's mode, and puts
// the outcome on the report. It is a failure domain of its own: a document
// that cannot be read or fails its checks is reported and audited and never
// fails the membership tick.
func (c *Controller) settings(ctx context.Context, org string, client githubapp.Org, token string, report *status.Org) {
	cfg, configured := c.cfg.OrgSettings[org]
	if !configured {
		return
	}

	var source orgsettings.Source

	if c.deps.Settings != nil {
		if s, found := c.deps.Settings.For(org); found {
			source = s
		}
	}

	previous := c.journal.Previous(ctx, org).Settings
	out := orgsettings.Pass(ctx, orgsettings.PassInput{
		Org: org, Settings: cfg, Source: source, Target: orgsettings.Target{Org: client, Token: token},
		Previous: previous, Now: c.deps.Now(), Enabled: c.cfg.Enabled[org],
	})
	report.Settings = &out

	// changes counts the writes, and held the rows that wait on somebody: an
	// adoption by match is not a write (ADR 0082).
	c.deps.Log.InfoContext(ctx, "passed over an organisation's settings", slog.String("org", org), slog.String("mode", out.Mode),
		slog.String("document", string(out.Document.Outcome)), slog.Int("changes", out.Writes()), slog.Int("held", out.Held))

	for _, row := range out.Rows {
		c.deps.Log.InfoContext(ctx, "an organisation's setting", slog.String("org", org), slog.String("kind", row.Kind), slog.String("name", row.Name),
			slog.String("state", row.State), logattr.SafeString("reason", row.Reason), slog.Bool("adopt_stale", row.AdoptStale))
	}

	if out.Document.Outcome != status.DocumentApplied {
		c.deps.Log.WarnContext(ctx, "an organisation's settings document was not applied", slog.String("org", org),
			slog.String("outcome", string(out.Document.Outcome)), logattr.SafeString("reason", out.Document.Error))
	}

	c.report(ctx, settingsEvents(org, out, previous))
}

// settingsEvents are the audit records of a settings pass: one per change
// made (GH6), one per difference or refusal newly found, one per adoption, and
// one when the document is not applied. A difference or refusal that stands from the last
// pass is not recorded again. A record names the setting and never a value.
func settingsEvents(org string, out status.Settings, previous *status.Settings) []*record.Record {
	var events []*record.Record

	if out.Document.Outcome != status.DocumentApplied {
		if previous == nil || previous.Document != out.Document {
			events = append(events, audit.GitHubOrgSettingsRefused(org, string(out.Document.Outcome), out.Mode, reasonOf(out.Document.Error)))
		}

		return events
	}

	standing := map[status.SettingChange]bool{}

	if previous != nil && previous.Document.Outcome == status.DocumentApplied {
		for _, change := range previous.Changes {
			standing[standingKey(change)] = true
		}
	}

	for _, change := range out.Changes {
		if change.State != status.SettingApplied && standing[standingKey(change)] {
			continue
		}

		outcome := audit.Succeeded()
		if change.State == status.SettingFailed || change.State == status.SettingHeld || change.State == status.SettingConflict {
			outcome = audit.Failed(reasonOf(change.Reason))
		}

		events = append(events, audit.GitHubOrgSettingChanged(org, change.Kind, change.Name, change.Action, out.Mode, outcome))
	}

	// An adopted row is in enforce mode only, and only for the pass that
	// records the name: the next pass finds it managed.
	for _, row := range out.Rows {
		if row.State == status.RowAdopted {
			events = append(events, audit.GitHubOrgSettingAdopted(org, row.Kind, row.Name, row.Reason))
		}
	}

	return events
}

// standingKey is what makes two passes' changes the same difference. A held
// adoption is the same while it stands whatever words its reason has: the words
// name the fields that differ, and a standing conflict recorded before adoption
// has the older text. Any other change is the same only with the same reason.
func standingKey(change status.SettingChange) status.SettingChange {
	if change.State == status.SettingConflict {
		change.Reason = ""
	}

	return change
}

func reasonOf(text string) string {
	if len(text) > maxAuditReason {
		return text[:maxAuditReason] + "..."
	}

	return text
}
