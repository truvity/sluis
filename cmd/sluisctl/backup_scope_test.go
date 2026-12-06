package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/truvity/sluis/internal/backup/job"
	"github.com/truvity/sluis/internal/backup/restorejob"
)

const (
	scopeIssuerA = "https://a.example.com"
	scopeIssuerB = "https://b.example.com"
	scopeARNA    = routeBackupARN
	scopeARNB    = routeBackupARN + "-other"
)

func scopeFake() *fakeLambda {
	return &fakeLambda{results: map[string]func() (any, error){"backup.status": func() (any, error) { return job.Status{}, nil }}}
}

// statusFor runs `backup status --direct --issuer issuer` and reports the
// function it invoked ("" when none was, with the error).
func statusFor(t *testing.T, l *fakeLambda, issuer string, args ...string) (string, error) {
	t.Helper()
	l.calls = nil
	_, err := runBackupCmd(t, append([]string{"status", "--direct", "--issuer", issuer}, args...)...)
	if len(l.calls) == 0 {
		return "", err
	}

	return *l.calls[0].FunctionName, err
}

// The backup addresses a login saved are the installation's they came from: a
// sign-in at another issuer never invokes them, and says why.
func TestSavedBackupAddressesApplyOnlyToTheIssuerTheyWereSavedFor(t *testing.T) {
	l := scopeFake()
	routeEnv(t, l)
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+scopeIssuerA+"\nbackup:\n  issuer: "+scopeIssuerA+"\n  endpoint: "+scopeARNA+"\n", 0o600)
	stderr := captureRouteStderr(t)

	if got, err := statusFor(t, l, scopeIssuerA); err != nil || got != scopeARNA {
		t.Errorf("for its own issuer: %q, %v", got, err)
	}
	if got, err := statusFor(t, l, scopeIssuerA+"/"); err != nil || got != scopeARNA {
		t.Errorf("a trailing slash: %q, %v", got, err)
	}

	stderr.Reset()
	got, err := statusFor(t, l, scopeIssuerB)
	var usage usageError
	if got != "" || !errors.As(err, &usage) {
		t.Fatalf("for another issuer: invoked %q, err %v; want no call and a usage error", got, err)
	}
	if !strings.Contains(stderr.String(), scopeIssuerA) || !strings.Contains(stderr.String(), scopeIssuerB) {
		t.Errorf("it was not said whose addresses were left out: %q", stderr.String())
	}
}

// What a person names still wins over whatever is saved, for any issuer.
func TestFlagsAndEnvironmentStillNameTheEndpointForAnotherIssuer(t *testing.T) {
	l := scopeFake()
	routeEnv(t, l)
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+scopeIssuerA+"\nbackup:\n  issuer: "+scopeIssuerA+"\n  endpoint: "+scopeARNA+"\n", 0o600)
	_ = captureRouteStderr(t)

	if got, err := statusFor(t, l, scopeIssuerB, "--endpoint", scopeARNB); err != nil || got != scopeARNB {
		t.Errorf("flag: %q, %v", got, err)
	}
	t.Setenv(envBackupEndpoint, scopeARNB)
	if got, err := statusFor(t, l, scopeIssuerB); err != nil || got != scopeARNB {
		t.Errorf("environment: %q, %v", got, err)
	}
	t.Setenv(envBackupEndpoint, "")
	t.Setenv(envBackupFunction, "backup-env-function")
	if got, err := statusFor(t, l, scopeIssuerB); err != nil || got != "backup-env-function" {
		t.Errorf("the older environment name: %q, %v", got, err)
	}
}

// The restore side is held to the same: another issuer's restore function,
// instance name and region are not used for a start, so --confirm is never
// checked against an installation that is not the one in use.
func TestSavedRestoreSettingsApplyOnlyToTheirIssuer(t *testing.T) {
	l := &fakeLambda{status: func() restorejob.Status { return restorejob.Status{} }}
	routeEnv(t, l)
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+scopeIssuerA+"\nbackup:\n  issuer: "+scopeIssuerA+
		"\n  restoreEndpoint: "+routeRestoreARN+"\n  instance: example\n", 0o600)
	_ = captureRouteStderr(t)

	_, err := runRestore(t, "start", testBackup, "--issuer", scopeIssuerB, "--confirm", "example")
	var usage usageError
	if !errors.As(err, &usage) || len(l.calls) != 0 {
		t.Errorf("another issuer's restore function was used: err %v, %d calls", err, len(l.calls))
	}
	if _, err = runRestore(t, "start", testBackup, "--issuer", scopeIssuerA, "--confirm", "example"); err != nil {
		t.Errorf("its own issuer: %v", err)
	}
}

func sessionFile(t *testing.T, issuer string) string {
	t.Helper()
	path, err := sessionPath(issuer)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func liveSession() Session {
	return Session{RefreshToken: "refresh", AccessToken: "access", AccessExpires: time.Now().Add(time.Hour)}
}

// An unstamped set (saved before the issuer was recorded, or by hand) is not
// read as the last issuer's: a later login at another issuer moves lastIssuer,
// and the set would follow it. Old login at A saved A's set; a later login at B
// whose document named no backup moved lastIssuer to B.
func TestAnUnstampedSetDoesNotFollowTheLastIssuer(t *testing.T) {
	l := scopeFake()
	l.status = func() restorejob.Status { return restorejob.Status{} }
	routeEnv(t, l)
	iss := newFakeBackupIssuer(t) // B: signed in, and publishes no backup
	iss.mu.Lock()
	iss.config = `{"issuer":"` + iss.server.URL + `"}`
	iss.mu.Unlock()
	if err := saveSession(scopeIssuerA, liveSession()); err != nil {
		t.Fatal(err)
	}
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+iss.server.URL+"\nbackup:\n  endpoint: "+scopeARNA+
		"\n  restoreEndpoint: "+routeRestoreARN+"\n  instance: example\n", 0o600)
	stderr := captureRouteStderr(t)

	got, err := statusFor(t, l, iss.server.URL)
	var usage usageError
	if got != "" || !errors.As(err, &usage) {
		t.Fatalf("B invoked %q (err %v): A's backup function", got, err)
	}
	if !strings.Contains(stderr.String(), "sign in again") {
		t.Errorf("the person is not told what to do: %q", stderr.String())
	}
	_, err = runRestore(t, "start", testBackup, "--issuer", iss.server.URL, "--confirm", "example")
	if !errors.As(err, &usage) || len(l.calls) != 0 {
		t.Errorf("a restore at B used A's function or instance: err %v, %d calls", err, len(l.calls))
	}
}

// An unstamped set applies only when one issuer is all that is in play in the
// profile: any session file (live or not) at another issuer, an unreadable
// one, or another issuer pinned, leaves it out.
func TestAnUnstampedSetAppliesOnlyWhenOneIssuerIsInPlay(t *testing.T) {
	l := scopeFake()
	routeEnv(t, l)
	path, _ := configPath()
	writeTestFile(t, path, "backup:\n  endpoint: "+scopeARNA+"\n", 0o600)
	_ = captureRouteStderr(t)

	// No session anywhere: a hand-written address on a laptop that never signed in.
	if got, err := statusFor(t, l, scopeIssuerA); err != nil || got != scopeARNA {
		t.Errorf("no session: %q, %v", got, err)
	}
	// Only A's session (here expired: a file, not live): used for A, not for B.
	expired := liveSession()
	expired.Expires = time.Now().Add(-time.Hour)
	if err := saveSession(scopeIssuerA, expired); err != nil {
		t.Fatal(err)
	}
	if got, err := statusFor(t, l, scopeIssuerA); err != nil || got != scopeARNA {
		t.Errorf("one session: %q, %v", got, err)
	}
	if got, _ := statusFor(t, l, scopeIssuerB); got != "" {
		t.Errorf("B used a set that only A could own: %q", got)
	}
	// A second issuer's session file, even an expired one, ends it.
	if err := saveSession(scopeIssuerB, expired); err != nil {
		t.Fatal(err)
	}
	if got, _ := statusFor(t, l, scopeIssuerA); got != "" {
		t.Errorf("two session files: %q", got)
	}
	// So does another issuer pinned.
	if err := os.Remove(sessionFile(t, scopeIssuerB)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, "issuer: "+scopeIssuerB+"\nbackup:\n  endpoint: "+scopeARNA+"\n", 0o600)
	if got, _ := statusFor(t, l, scopeIssuerA); got != "" {
		t.Errorf("another issuer pinned: %q", got)
	}
	// And a session file that cannot be read counts as another issuer.
	writeTestFile(t, path, "backup:\n  endpoint: "+scopeARNA+"\n", 0o600)
	writeTestFile(t, filepath.Join(filepath.Dir(sessionFile(t, scopeIssuerA)), "garbage.json"), "{", 0o600)
	if got, _ := statusFor(t, l, scopeIssuerA); got != "" {
		t.Errorf("an unreadable session file: %q", got)
	}
}

// With no issuer in use (two live sessions and none chosen) no saved set
// matches, stamped or not: the empty issuer is not equal to "no issuer
// recorded".
func TestNoIssuerInUseMatchesNoSavedSet(t *testing.T) {
	routeEnv(t, scopeFake())
	_ = captureRouteStderr(t)
	for _, issuer := range []string{scopeIssuerA, scopeIssuerB} {
		if err := saveSession(issuer, liveSession()); err != nil {
			t.Fatal(err)
		}
	}
	for name, set := range map[string]BackupConfig{
		"stamped":   {Issuer: scopeIssuerA, Instance: "example", Region: "eu-west-1"},
		"unstamped": {Instance: "example", Region: "eu-west-1"},
	} {
		if got := savedBackup(Config{Backup: set}, ""); !got.empty() {
			t.Errorf("%s: %+v", name, got)
		}
	}

	// recovery password asks for no issuer: the saved instance is not used.
	params := &fakeParameters{values: map[string]string{"/sluis/example/internal/oidc/recovery-password": recoveryDocument("secret")}}
	withRecovery(t, params, false)
	path, _ := configPath()
	writeTestFile(t, path, "backup:\n  instance: example\n", 0o600)
	var out bytes.Buffer
	err := recoveryPassword(nil, &out)
	var usage usageError
	if !errors.As(err, &usage) || out.Len() != 0 || len(params.asked) != 0 {
		t.Errorf("recovery password used an unowned instance with two live sessions: err %v, out %q, asked %v", err, out.String(), params.asked)
	}
}

// Login records the issuer. Signing in at another installation drops the
// previous one's settings, hand-written keys included, whether the previous
// set was stamped for another issuer or recorded none; the same issuer again
// keeps what a person wrote.
func TestLoginDropsAnotherInstallationsBackupKeys(t *testing.T) {
	prior := map[string]string{
		"stamped for another": "issuer: " + scopeIssuerA + "\n  endpoint: " + scopeARNA + "\n",
		"no issuer recorded":  "endpoint: " + scopeARNA + "\n",
	}
	for name, head := range prior {
		t.Run(name, func(t *testing.T) {
			routeEnv(t, &fakeLambda{})
			iss := newFakeBackupIssuer(t)
			path, _ := configPath()
			writeTestFile(t, path, "backup:\n  "+head+"  instance: other\n  region: us-east-1\n  function: by-hand\n  restoreFunction: by-hand-restore\n", 0o600)
			iss.mu.Lock()
			iss.config = `{"issuer":"` + iss.server.URL + `","backup":{"endpoint":"` + routeBackupARN + `"}}`
			iss.mu.Unlock()

			loginHook(t, iss)
			saved, err := readScopedConfig()
			if err != nil {
				t.Fatal(err)
			}
			want := BackupConfig{Issuer: iss.server.URL, Endpoint: routeBackupARN}
			if saved.Backup != want {
				t.Errorf("saved = %+v, want %+v", saved.Backup, want)
			}
		})
	}

	routeEnv(t, &fakeLambda{})
	iss := newFakeBackupIssuer(t)
	path, _ := configPath()
	writeTestFile(t, path, "backup:\n  issuer: "+iss.server.URL+"\n  function: by-hand\n  restoreFunction: by-hand-restore\n", 0o600)
	loginHook(t, iss)
	saved, _ := readScopedConfig()
	if saved.Backup.Issuer != iss.server.URL || saved.Backup.Function != "by-hand" || saved.Backup.RestoreFunction != "by-hand-restore" ||
		saved.Backup.Instance != "example" || saved.Backup.Endpoint != routeBackupARN {
		t.Errorf("the same issuer's login lost something: %+v", saved.Backup)
	}
	// An instance the later document omits stays for the same issuer.
	iss.mu.Lock()
	iss.config = `{"issuer":"` + iss.server.URL + `","backup":{"endpoint":"` + routeBackupARN + `"}}`
	iss.mu.Unlock()
	loginHook(t, iss)
	if saved, _ = readScopedConfig(); saved.Backup.Instance != "example" {
		t.Errorf("the same issuer's instance was dropped: %+v", saved.Backup)
	}
}

// A profile never reads another profile's set, field by field or at all: its
// own set is used whole, and a set the default profile's login saved is not
// laid under it.
func TestAProfileNeverOverlaysTheDefaultProfilesBackupAddresses(t *testing.T) {
	routeEnv(t, scopeFake())
	t.Setenv(envProfile, "")
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+scopeIssuerA+"\nbackup:\n  issuer: "+scopeIssuerA+
		"\n  endpoint: "+scopeARNA+"\n  restoreEndpoint: "+routeRestoreARN+"\n  instance: example\n  region: eu-west-1\n", 0o600)
	dir := filepath.Join(filepath.Dir(path), "profiles", "work")

	withProfile(t, "work", func() {
		saved, err := readConfigFile()
		if err != nil {
			t.Fatal(err)
		}
		if !saved.Backup.empty() {
			t.Errorf("a profile with no set of its own was given the default profile's: %+v", saved.Backup)
		}

		// Its own set, for issuer B, with fewer keys than the default's: none is filled in.
		writeTestFile(t, filepath.Join(dir, "config.yaml"), "backup:\n  issuer: "+scopeIssuerB+"\n  endpoint: "+scopeARNB+"\n", 0o600)
		if saved, err = readConfigFile(); err != nil {
			t.Fatal(err)
		}
		want := BackupConfig{Issuer: scopeIssuerB, Endpoint: scopeARNB}
		if saved.Backup != want {
			t.Errorf("backup = %+v, want %+v", saved.Backup, want)
		}
		if use, _ := saved.Backup.forIssuer(scopeIssuerA, true); !use.empty() {
			t.Errorf("A's use of B's set: %+v", use)
		}
	})

	// The default profile is unchanged by any of it.
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), scopeARNA) {
		t.Errorf("config.yaml changed:\n%s", raw)
	}
}

// An unstamped set in the shared config.yaml is never handed to a named
// profile: the profile's own sessions say nothing about the default profile's.
// Here the default profile signed in at A and saved an unstamped set; the
// profile `work` is signed in at B only, and would have been given A's.
func TestAnUnstampedSharedSetIsNeverGivenToANamedProfile(t *testing.T) {
	routeEnv(t, scopeFake())
	t.Setenv(envProfile, "")
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+scopeIssuerA+"\nbackup:\n  endpoint: "+scopeARNA+"\n  instance: inst-a\n", 0o600)
	if err := saveSession(scopeIssuerA, liveSession()); err != nil {
		t.Fatal(err)
	}
	_ = captureRouteStderr(t)

	withProfile(t, "work", func() {
		if err := saveSession(scopeIssuerB, liveSession()); err != nil {
			t.Fatal(err)
		}
		file, err := readConfigFile()
		if err != nil {
			t.Fatal(err)
		}
		if !file.Backup.empty() {
			t.Errorf("the profile was given the shared config.yaml's set: %+v", file.Backup)
		}
		if got := savedBackup(file, scopeIssuerB); !got.empty() {
			t.Errorf("the profile signed in at B used %+v", got)
		}
	})

	// The default profile still reads it, for A, which is all that is in play there.
	file, err := readConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if got := savedBackup(file, scopeIssuerA); got.Endpoint != scopeARNA || got.Instance != "inst-a" {
		t.Errorf("the default profile lost its own set: %+v", got)
	}
}

// A named profile's own set, which its own login stamps, works for its issuer.
func TestANamedProfileUsesItsOwnStampedSet(t *testing.T) {
	routeEnv(t, scopeFake())
	t.Setenv(envProfile, "")
	path, _ := configPath()
	writeTestFile(t, path, "lastIssuer: "+scopeIssuerA+"\nbackup:\n  issuer: "+scopeIssuerA+"\n  endpoint: "+scopeARNA+"\n", 0o600)
	_ = captureRouteStderr(t)

	withProfile(t, "work", func() {
		writeTestFile(t, filepath.Join(filepath.Dir(path), "profiles", "work", "config.yaml"),
			"backup:\n  issuer: "+scopeIssuerB+"\n  endpoint: "+scopeARNB+"\n  instance: inst-b\n", 0o600)
		file, err := readConfigFile()
		if err != nil {
			t.Fatal(err)
		}
		if got := savedBackup(file, scopeIssuerB); got.Endpoint != scopeARNB || got.Instance != "inst-b" {
			t.Errorf("its own set for its own issuer: %+v", got)
		}
		if got := savedBackup(file, scopeIssuerA); !got.empty() {
			t.Errorf("its set for another issuer: %+v", got)
		}
	})
}

func TestForIssuer(t *testing.T) {
	stamped := BackupConfig{Endpoint: scopeARNA, Issuer: scopeIssuerA}
	unstamped := BackupConfig{Endpoint: scopeARNA}
	for name, tc := range map[string]struct {
		set       BackupConfig
		issuer    string
		single    bool
		wantUse   bool
		wantWhose string
	}{
		"own issuer":                {stamped, scopeIssuerA, false, true, ""},
		"slash and spaces":          {stamped, " " + scopeIssuerA + "/ ", false, true, ""},
		"another issuer":            {stamped, scopeIssuerB, true, false, scopeIssuerA},
		"no issuer in use":          {stamped, "", true, false, scopeIssuerA},
		"unstamped, one in play":    {unstamped, scopeIssuerA, true, true, ""},
		"unstamped, none in use":    {unstamped, "", true, true, ""},
		"unstamped, more than one":  {unstamped, scopeIssuerA, false, false, ""},
		"unstamped, none, several":  {unstamped, "", false, false, ""},
		"nothing saved":             {BackupConfig{}, scopeIssuerB, false, true, ""},
		"only an issuer is nothing": {BackupConfig{Issuer: scopeIssuerA}, scopeIssuerB, false, true, ""},
	} {
		use, whose := tc.set.forIssuer(tc.issuer, tc.single)
		if got := !use.empty() || tc.set.empty(); got != tc.wantUse || whose != tc.wantWhose {
			t.Errorf("%s: use %+v whose %q", name, use, whose)
		}
	}
}
