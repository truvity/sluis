package controller_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/truvity/sluis/internal/githubapp/githubfake"
	"github.com/truvity/sluis/internal/githubroster/orgconfig"
	"github.com/truvity/sluis/internal/githubroster/status"
)

// Adoption (ADR 0082): a name the document declares, GitHub holds and the
// controller did not create.

// adoptConfig is an organisation with no platform variables, so that a pass
// over a settled organisation writes nothing at all.
func adoptConfig(mode orgconfig.Mode) orgconfig.Config {
	cfg := settingsConfig(mode)
	cfg.Variables = nil

	return cfg
}

// adoptDocument declares one variable of each shape and a configuration. The
// configuration's description is the one the GitHub double gives a
// configuration somebody else made.
const adoptDocument = `
org:
  variables:
    GLOBEX_REGION: {value: eu-west-1, visibility: all}
    GLOBEX_HOSTS: {value: "a.example,b.example", visibility: selected, repositories: [shop, web]}
  security_configurations:
    baseline:
      description: made elsewhere
      settings: {secret_scanning: enabled}
      attach: {scope: selected, repositories: [shop, web]}
`

// The deploy key's declaration, with and without adopt, as the lines that follow
// adoptDocument's org section.
const (
	deployKeySecret = "  secrets:\n    GLOBEX_DEPLOY_KEY: {parameter: /globex/sluis/credentials/deploy-key, visibility: private}\n"
	deployKeyAdopt  = "  secrets:\n    GLOBEX_DEPLOY_KEY: {parameter: /globex/sluis/credentials/deploy-key, visibility: private, adopt: overwrite}\n"
	baselineConfig  = "  security_configurations:\n    baseline:\n      description: made elsewhere\n" +
		"      settings: {secret_scanning: enabled}\n      attach: {scope: selected, repositories: [shop, web]}\n"
)

// holdTheDocument puts on GitHub what adoptDocument declares, as somebody else
// would have: the selected repositories in the other order.
func holdTheDocument(r *settingsRig) {
	shop, web := r.github.RepositoryID("shop"), r.github.RepositoryID("web")

	r.github.SetVariable("GLOBEX_REGION", githubfake.Variable{Value: "eu-west-1", Visibility: "all"})
	r.github.SetVariable("GLOBEX_HOSTS", githubfake.Variable{Value: "a.example,b.example", Visibility: "selected", Selected: []int64{web, shop}})
	r.github.AddConfiguration("baseline", map[string]string{"secret_scanning": "enabled"})
	r.github.Attach("baseline", web)
	r.github.Attach("baseline", shop)
}

// wantRow fails unless the setting has exactly one row, in this state and for this reason.
func wantRow(t *testing.T, rows []status.SettingRow, kind, name, state, reason string) {
	t.Helper()

	if row := rowOf(t, rows, kind, name); row.State != state || row.Reason != reason {
		t.Errorf("%s/%s row = %+v, want %q, %q", kind, name, row, state, reason)
	}
}

func rowOf(t *testing.T, rows []status.SettingRow, kind, name string) status.SettingRow {
	t.Helper()

	var found []status.SettingRow

	for _, row := range rows {
		if row.Kind == kind && row.Name == name {
			found = append(found, row)
		}
	}

	if len(found) != 1 {
		t.Fatalf("rows = %+v, want exactly one for %s/%s", rows, kind, name)
	}

	return found[0]
}

// adoptedRecords are the audit records of an adoption, as "kind/name how".
func (r *settingsRig) adoptedRecords() []string {
	var out []string

	for _, rec := range r.audit.Records() {
		if rec.GetAction() != "roster.github_org_setting.adopted" {
			continue
		}

		d := rec.GetData().GetFields()
		out = append(out, fmt.Sprintf("%s/%s %s", d["kind"].GetStringValue(), d["name"].GetStringValue(), d["how"].GetStringValue()))
	}

	slices.Sort(out)

	return out
}

// A variable or a configuration that equals the document's is adopted with no
// write to GitHub, one audit record each. The selected repositories are
// compared as a set of ids, so GitHub's order is no difference.
func TestAnExistingSettingThatEqualsTheDocumentIsAdoptedWithoutAWrite(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce), adoptDocument)
	holdTheDocument(r)

	r.pass()

	if did := r.settingActions(); len(did) != 0 {
		t.Fatalf("adopting wrote to GitHub: %v", did)
	}

	got := r.settings(t)

	for kind, name := range map[string]string{
		status.KindVariable: "GLOBEX_REGION", status.KindSecurityConfiguration: "baseline",
	} {
		if row := rowOf(t, got.Rows, kind, name); row.State != status.RowAdopted || row.Reason != status.AdoptedMatched {
			t.Errorf("%s/%s row = %+v, want adopted, matched", kind, name, row)
		}
	}

	if row := rowOf(t, got.Rows, status.KindVariable, "GLOBEX_HOSTS"); row.State != status.RowAdopted {
		t.Errorf("GLOBEX_HOSTS row = %+v, want adopted: the repositories are the same set in another order", row)
	}

	if len(got.Changes) != 0 || got.Held != 0 || got.Writes() != 0 {
		t.Errorf("changes = %+v, held = %d: an adoption is neither a change nor held", got.Changes, got.Held)
	}

	if !slices.Equal(got.Managed.Variables, []string{"GLOBEX_HOSTS", "GLOBEX_REGION"}) || !slices.Equal(got.Managed.SecurityConfigurations, []string{"baseline"}) {
		t.Errorf("managed = %+v, want the adopted names recorded", got.Managed)
	}

	want := []string{"security_configuration/baseline matched", "variable/GLOBEX_HOSTS matched", "variable/GLOBEX_REGION matched"}
	if records := r.adoptedRecords(); !slices.Equal(records, want) {
		t.Errorf("adopted records = %v, want %v", records, want)
	}

	// The audit trail holds the adoption and no change: nothing was written.
	for _, rec := range r.settingRecords() {
		if strings.HasPrefix(rec, "roster.github_org_setting.changed") {
			t.Errorf("an adoption by match was audited as a change: %q", rec)
		}
	}

	// The pass log line counts writes, and the held rows have their own count.
	if logs := r.logs.String(); !strings.Contains(logs, "changes=0 held=0") || !strings.Contains(logs, "state=adopted") {
		t.Errorf("logs do not say 0 changes, 0 held and the adopted rows:\n%s", logs)
	}

	// From the next pass the names are managed: in sync, and not adopted again.
	r.pass()

	if again := r.adoptedRecords(); len(again) != len(want) {
		t.Errorf("a managed name was adopted again: %v", again)
	}

	for _, row := range r.settings(t).Rows {
		if row.State != status.RowInSync {
			t.Errorf("row = %+v, want in sync once managed", row)
		}
	}
}

// Report mode says what it would adopt and records and audits nothing.
func TestReportModeSaysWhatItWouldAdoptAndRecordsNothing(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(""), adoptDocument)
	holdTheDocument(r)

	r.pass()

	got := r.settings(t)
	for _, row := range got.Rows {
		if row.State != status.RowWouldAdopt || row.Reason != status.AdoptedMatched {
			t.Errorf("row = %+v, want would adopt, matched", row)
		}
	}

	if len(got.Rows) != 3 || len(got.Managed.Variables) != 0 || len(got.Managed.SecurityConfigurations) != 0 {
		t.Errorf("rows = %+v, managed = %+v: report mode records nothing", got.Rows, got.Managed)
	}

	if records := r.settingRecords(); len(records) != 0 {
		t.Errorf("report mode audited %v", records)
	}

	if did := r.settingActions(); len(did) != 0 {
		t.Errorf("report mode wrote %v", did)
	}
}

// A name that differs, and a secret without adopt, stay held as a conflict was:
// nothing written, one audit record while it stands, and the row says which
// fields differ.
func TestAMismatchWithoutAdoptIsHeldAndNeverWritten(t *testing.T) {
	// The configuration states a setting GitHub's copy does not have.
	doc := strings.Replace(adoptDocument, "settings: {secret_scanning: enabled}", "settings: {secret_scanning: disabled}", 1) +
		deployKeySecret

	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce), doc)
	holdTheDocument(r)
	// A value and a visibility differ, and the secret exists.
	r.github.SetVariable("GLOBEX_REGION", githubfake.Variable{Value: "us-east-1", Visibility: "private"})
	r.github.SetSecret("GLOBEX_DEPLOY_KEY", "all")

	r.pass()

	got := r.settings(t)

	if row := rowOf(t, got.Rows, status.KindVariable, "GLOBEX_REGION"); row.State != status.RowAdoptHeld || row.Reason != "differs value, visibility" {
		t.Errorf("GLOBEX_REGION row = %+v", row)
	}

	wantRow(t, got.Rows, status.KindSecurityConfiguration, "baseline", status.RowAdoptHeld, "differs settings.secret_scanning")

	if row := rowOf(t, got.Rows, status.KindSecret, "GLOBEX_DEPLOY_KEY"); row.State != status.RowAdoptHeld || row.Reason != "cannot compare a secret" {
		t.Errorf("the secret row = %+v", row)
	}

	// The one that matches is adopted; the three that do not are held.
	if row := rowOf(t, got.Rows, status.KindVariable, "GLOBEX_HOSTS"); row.State != status.RowAdopted {
		t.Errorf("GLOBEX_HOSTS row = %+v, want adopted beside the held ones", row)
	}

	if got.Held != 3 || got.Writes() != 0 {
		t.Errorf("held = %d, writes = %d, want 3 and 0", got.Held, got.Writes())
	}

	if did := r.settingActions(); len(did) != 0 {
		t.Errorf("a held adoption wrote to GitHub: %v", did)
	}

	if v := r.github.Variable("GLOBEX_REGION"); v == nil || v.Value != "us-east-1" || v.Visibility != "private" {
		t.Errorf("GLOBEX_REGION = %+v, want it untouched", v)
	}

	if sec := r.github.Secret("GLOBEX_DEPLOY_KEY"); sec == nil || sec.Writes != 0 {
		t.Errorf("the secret = %+v, want it untouched", sec)
	}

	if slices.Contains(got.Managed.Variables, "GLOBEX_REGION") || len(got.Managed.Secrets) != 0 || len(got.Managed.SecurityConfigurations) != 0 {
		t.Errorf("managed = %+v: a held name is not recorded", got.Managed)
	}

	held := 0

	for _, rec := range r.settingRecords() {
		if strings.Contains(rec, "failure enforce") {
			held++
		}
	}

	if held != 3 || len(r.adoptedRecords()) != 1 {
		t.Errorf("records = %v: want 3 held records and 1 adoption", r.settingRecords())
	}

	if !strings.Contains(r.logs.String(), "changes=0 held=3") {
		t.Errorf("the pass line does not count 0 writes and 3 held rows:\n%s", r.logs.String())
	}

	// A standing held row is audited once.
	before := len(r.settingRecords())
	r.pass()

	if after := len(r.settingRecords()); after != before {
		t.Errorf("a standing held adoption was audited again: %d records, then %d", before, after)
	}

	// Once the operator makes GitHub match, the next pass adopts it.
	r.github.SetVariable("GLOBEX_REGION", githubfake.Variable{Value: "eu-west-1", Visibility: "all"})
	r.pass()

	if row := rowOf(t, r.settings(t).Rows, status.KindVariable, "GLOBEX_REGION"); row.State != status.RowAdopted {
		t.Errorf("GLOBEX_REGION row = %+v after GitHub matched, want adopted", row)
	}
}

// A secret with `adopt: overwrite` is written over once, with the value its
// parameter holds, and then adopted; report mode says it would first.
func TestASecretWithAdoptOverwriteIsWrittenOverOnceAndAdopted(t *testing.T) {
	const doc = "org:\n  secrets:\n    GLOBEX_DEPLOY_KEY: {parameter: /globex/sluis/credentials/deploy-key, visibility: private, adopt: overwrite}\n"

	report := newSettingsRig(t, adoptConfig(""), doc)
	report.github.SetSecret("GLOBEX_DEPLOY_KEY", "all")
	report.pass()

	wantRow(t, report.settings(t).Rows, status.KindSecret, "GLOBEX_DEPLOY_KEY", status.RowWouldAdopt, status.AdoptedOverwrite)

	if sec := report.github.Secret("GLOBEX_DEPLOY_KEY"); sec.Writes != 0 || len(report.settings(t).Managed.Secrets) != 0 || len(report.adoptedRecords()) != 0 {
		t.Errorf("report mode wrote, recorded or audited an adoption: %+v, %+v, %v", sec, report.settings(t).Managed, report.adoptedRecords())
	}

	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce), doc)
	r.github.SetSecret("GLOBEX_DEPLOY_KEY", "all")
	r.pass()

	if sec := r.github.Secret("GLOBEX_DEPLOY_KEY"); sec == nil || sec.Writes != 1 || sec.Visibility != "private" {
		t.Fatalf("the secret = %+v, want one write with the declared visibility", sec)
	}

	if opened, err := r.github.OpenSecret("GLOBEX_DEPLOY_KEY"); err != nil || opened != deployKey {
		t.Errorf("the value written over it was %q, %v: want the one the parameter resolves to", opened, err)
	}

	got := r.settings(t)
	wantRow(t, got.Rows, status.KindSecret, "GLOBEX_DEPLOY_KEY", status.RowAdopted, status.AdoptedOverwrite)

	if rowOf(t, got.Rows, status.KindSecret, "GLOBEX_DEPLOY_KEY").AdoptStale {
		t.Error("the adoption's own row is flagged stale")
	}

	if got.Managed.Secrets["GLOBEX_DEPLOY_KEY"] != 1 || got.Writes() != 1 {
		t.Errorf("managed = %+v, writes = %d, want the version recorded and one write", got.Managed, got.Writes())
	}

	if records := r.adoptedRecords(); !slices.Equal(records, []string{"secret/GLOBEX_DEPLOY_KEY overwrite"}) {
		t.Errorf("adopted records = %v", records)
	}

	// It is managed now: no second write, and the field is reported stale.
	r.pass()

	if sec := r.github.Secret("GLOBEX_DEPLOY_KEY"); sec.Writes != 1 {
		t.Errorf("the secret was written %d times, want once: adopt: overwrite is one-shot", sec.Writes)
	}

	row := rowOf(t, r.settings(t).Rows, status.KindSecret, "GLOBEX_DEPLOY_KEY")
	if row.State != status.RowInSync || !row.AdoptStale {
		t.Errorf("row = %+v, want in sync with the field stale", row)
	}

	if len(r.adoptedRecords()) != 1 {
		t.Errorf("adopted records = %v, want the one", r.adoptedRecords())
	}

	r.nowhereButSealed(t)
}

// adopt: overwrite on a secret GitHub does not hold changes nothing: the
// secret is created as any other.
func TestAdoptOverwriteOnASecretGitHubDoesNotHoldCreatesIt(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce),
		"org:\n  secrets:\n    GLOBEX_DEPLOY_KEY: {parameter: /globex/sluis/credentials/deploy-key, visibility: private, adopt: overwrite}\n")
	r.pass()

	if row := rowOf(t, r.settings(t).Rows, status.KindSecret, "GLOBEX_DEPLOY_KEY"); row.State != status.RowCreate {
		t.Errorf("row = %+v, want create", row)
	}

	if len(r.adoptedRecords()) != 0 {
		t.Errorf("a created secret was audited as adopted: %v", r.adoptedRecords())
	}
}

// A repository renamed since the document was rendered is the same repository:
// the comparison is by id, after the names are resolved in the pass.
func TestARenamedRepositoryIsNoDifference(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce),
		"org:\n  variables:\n    GLOBEX_DOCS: {value: x, visibility: selected, repositories: [manual]}\n")
	r.github.SetVariable("GLOBEX_DOCS", githubfake.Variable{Value: "x", Visibility: "selected", Selected: []int64{r.github.RepositoryID("docs")}})
	r.github.Rename("docs", "manual")

	r.pass()

	if row := rowOf(t, r.settings(t).Rows, status.KindVariable, "GLOBEX_DOCS"); row.State != status.RowAdopted {
		t.Errorf("row = %+v, want adopted: the repository kept its id", row)
	}

	if did := r.settingActions(); len(did) != 0 {
		t.Errorf("wrote %v", did)
	}
}

// A different set of repositories is a difference, and the row names it.
func TestADifferentSetOfRepositoriesIsHeld(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce),
		"org:\n  variables:\n    GLOBEX_HOSTS: {value: x, visibility: selected, repositories: [shop, web]}\n")
	r.github.SetVariable("GLOBEX_HOSTS", githubfake.Variable{Value: "x", Visibility: "selected", Selected: []int64{r.github.RepositoryID("shop")}})

	r.pass()

	if row := rowOf(t, r.settings(t).Rows, status.KindVariable, "GLOBEX_HOSTS"); row.State != status.RowAdoptHeld || row.Reason != "differs repositories" {
		t.Errorf("row = %+v", row)
	}
}

// An adopted name is fully managed: dropped from the document, it is removed
// from GitHub, and a name the controller never adopted is not.
func TestAnAdoptedNameDroppedFromTheDocumentIsRemoved(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce), adoptDocument+deployKeyAdopt)
	holdTheDocument(r)
	r.github.SetSecret("GLOBEX_DEPLOY_KEY", "all")
	r.github.SetVariable("FOREIGN", githubfake.Variable{Value: "theirs", Visibility: "all"})
	r.pass()

	if len(r.settings(t).Managed.Variables) != 2 || len(r.settings(t).Managed.Secrets) != 1 {
		t.Fatalf("managed = %+v", r.settings(t).Managed)
	}

	// One of four managed names goes: under half.
	r.account.SetDocument(strings.Replace(adoptDocument, "    GLOBEX_REGION: {value: eu-west-1, visibility: all}\n", "", 1) +
		deployKeyAdopt)
	r.pass()

	if r.github.Variable("GLOBEX_REGION") != nil {
		t.Error("an adopted variable dropped from the document is still on GitHub")
	}

	if row := rowOf(t, r.settings(t).Rows, status.KindVariable, "GLOBEX_REGION"); row.State != status.RowRemove {
		t.Errorf("row = %+v, want remove", row)
	}

	// The same rule as a created name: the mass-removal guard holds the rest.
	r.account.SetDocument("org:\n  variables:\n    GLOBEX_KEPT: {value: k, visibility: all}\n")
	r.pass()

	got := r.settings(t)
	for _, kind := range []struct{ kind, name string }{
		{status.KindVariable, "GLOBEX_HOSTS"}, {status.KindSecret, "GLOBEX_DEPLOY_KEY"}, {status.KindSecurityConfiguration, "baseline"},
	} {
		if row := rowOf(t, got.Rows, kind.kind, kind.name); row.State != status.RowRemovalHeld {
			t.Errorf("%s row = %+v, want removal held", kind.name, row)
		}
	}

	if r.github.Variable("FOREIGN") == nil {
		t.Error("a name nobody adopted was removed")
	}

	// Restored, and then the secret alone dropped: one of three, so it goes.
	r.account.SetDocument(adoptDocument + deployKeySecret)
	r.pass()

	if r.github.Variable("GLOBEX_HOSTS") == nil || r.github.Secret("GLOBEX_DEPLOY_KEY") == nil {
		t.Error("restoring the document removed what it names")
	}

	r.account.SetDocument("org:\n  variables:\n    GLOBEX_HOSTS: {value: x, visibility: all}\n" + baselineConfig)
	r.pass()

	if r.github.Secret("GLOBEX_DEPLOY_KEY") != nil {
		t.Error("an adopted secret dropped from the document is still on GitHub")
	}
}

// Every pass puts one row on each declared setting, in report and in enforce
// mode, and the rows say what the pass did.
func TestEveryDeclaredSettingHasOneRow(t *testing.T) {
	declared := []struct{ kind, name string }{
		{status.KindVariable, "GLOBEX_REGION"}, {status.KindVariable, "GLOBEX_HOSTS"}, {status.KindVariable, "ACCESS_ROSTER_ISSUER"},
		{status.KindVariable, "CI_RUNNER_LABEL_DEFAULT"}, {status.KindSecret, "GLOBEX_DEPLOY_KEY"},
		{status.KindSecurityConfiguration, "baseline"},
	}

	for _, mode := range []orgconfig.Mode{"", orgconfig.ModeEnforce} {
		r := newSettingsRig(t, settingsConfig(mode), settingsDocument)
		r.pass()

		got := r.settings(t)
		if len(got.Rows) != len(declared) {
			t.Errorf("mode %q: %d rows for %d declared settings: %+v", mode, len(got.Rows), len(declared), got.Rows)
		}

		for _, d := range declared {
			if row := rowOf(t, got.Rows, d.kind, d.name); row.State != status.RowCreate {
				t.Errorf("mode %q: %s row = %+v, want create", mode, d.name, row)
			}
		}

		if mode != orgconfig.ModeEnforce {
			continue
		}

		r.pass()

		for _, d := range declared {
			if row := rowOf(t, r.settings(t).Rows, d.kind, d.name); row.State != status.RowInSync {
				t.Errorf("%s row = %+v on a settled pass, want in sync", d.name, row)
			}
		}

		// One service log line for each row.
		if n := strings.Count(r.logs.String(), "adopt_stale="); n != 2*len(declared) {
			t.Errorf("%d row lines in the log for two passes over %d settings", n, len(declared))
		}
	}
}

// A repository the document names and the organisation lacks is a held row,
// and is counted as one.
func TestAMissingRepositoryIsAHeldRow(t *testing.T) {
	r := newSettingsRig(t, adoptConfig(orgconfig.ModeEnforce),
		"org:\n  variables:\n    GLOBEX_LOST: {value: x, visibility: selected, repositories: [gone]}\n")
	r.pass()

	row := rowOf(t, r.settings(t).Rows, status.KindVariable, "GLOBEX_LOST")
	if row.State != status.RowHeld || r.settings(t).Held != 1 {
		t.Errorf("row = %+v, held = %d", row, r.settings(t).Held)
	}
}
