package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const profileTestIssuer = "https://access.profiles.example"

// profileHome is a fresh account: an empty config directory, no profile chosen
// by the environment, and the profile flag cleared again afterwards. It returns
// <config>/sluisctl.
func profileHome(t *testing.T) string {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envIssuer, "")
	t.Setenv(envProfile, "")
	profileFlagValue = nil
	t.Cleanup(func() { profileFlagValue = nil })

	return filepath.Join(xdg, "sluisctl")
}

// withProfile runs fn with the profile chosen on the command line, as --profile
// would, and restores the choice afterwards.
func withProfile(t *testing.T, name string, fn func()) {
	t.Helper()
	saved := profileFlagValue
	profileFlagValue = &name
	defer func() { profileFlagValue = saved }()
	fn()
}

func mustPath(t *testing.T, path string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}

	return path
}

// cachePaths is one path of every kind of per-identity state, for the active
// profile, keyed by what it is.
func cachePaths(t *testing.T) map[string]string {
	t.Helper()
	const id = "sub\x00" + profileTestIssuer + "\x00someone"
	out := map[string]string{}
	var err error
	var p string
	p, err = sessionPath(profileTestIssuer)
	out["sessions"] = mustPath(t, p, err)
	p, err = awsCachePath(profileTestIssuer, id, "aws:1:role", "role")
	out["aws"] = mustPath(t, p, err)
	p, err = kubeCachePath(profileTestIssuer, "sluisctl", id, "k8s:one")
	out["kube"] = mustPath(t, p, err)
	p, err = r2CachePath(profileTestIssuer, "sluisctl", id, "r2-broker")
	out["r2"] = mustPath(t, p, err)
	p, err = cloudflareCachePath(profileTestIssuer, "sluisctl", id, "dns", 0)
	out["cloudflare"] = mustPath(t, p, err)
	p, err = baoCachePath("https://bao.example", "ns", "jwt", "roster", id)
	out["bao"] = mustPath(t, p, err)
	p, err = credentialDir("https://bao.example", "ns", "db-client")
	out["credentials"] = mustPath(t, p, err)

	return out
}

// The default profile is the layout sluisctl has always had: every path is
// exactly where it was, whether the profile is unset, empty or spelled
// `default`, by the flag or by the variable.
func TestDefaultProfilePathsAreUnchanged(t *testing.T) {
	root := profileHome(t)
	want := map[string]string{
		"sessions":    filepath.Join(root, "sessions"),
		"aws":         filepath.Join(root, "aws"),
		"kube":        filepath.Join(root, "kube"),
		"r2":          filepath.Join(root, "r2"),
		"cloudflare":  filepath.Join(root, "cloudflare"),
		"bao":         filepath.Join(root, "bao"),
		"credentials": filepath.Join(root, "credentials"),
	}
	check := func(label string) {
		t.Helper()
		got := cachePaths(t)
		for kind, dir := range want {
			path := got[kind]
			if kind == "credentials" {
				// <root>/credentials/<address hash>/<namespace>/<role>
				if rel, err := filepath.Rel(dir, path); err != nil || !strings.HasSuffix(rel, filepath.Join("ns", "db-client")) {
					t.Errorf("%s: credentials dir %s is not under %s", label, path, dir)
				}
				continue
			}
			if filepath.Dir(path) != dir {
				t.Errorf("%s: %s path = %s, want it directly in %s", label, kind, path, dir)
			}
		}
	}
	check("unset")

	sessions := filepath.Join(root, "sessions", sessionFileName(profileTestIssuer)+".json")
	if got := cachePaths(t)["sessions"]; got != sessions {
		t.Errorf("session path = %s, want %s", got, sessions)
	}
	if got, err := configPath(); err != nil || got != filepath.Join(root, "config.yaml") {
		t.Errorf("config path = %s, %v, want %s", got, err, filepath.Join(root, "config.yaml"))
	}

	t.Setenv(envProfile, "default")
	check("env default")
	t.Setenv(envProfile, "  ")
	check("env blank")
	t.Setenv(envProfile, "work")
	withProfile(t, "default", func() { check("--profile default over env work") })
}

// A named profile keeps every kind of per-identity state under its own
// directory, and none of it at the root.
func TestNamedProfileKeepsItsStateUnderProfiles(t *testing.T) {
	root := profileHome(t)
	withProfile(t, "work", func() {
		dir := filepath.Join(root, "profiles", "work")
		for kind, path := range cachePaths(t) {
			switch kind {
			case "credentials":
				if !strings.HasPrefix(path, filepath.Join(dir, "credentials")+string(filepath.Separator)) {
					t.Errorf("credentials dir %s is not under %s/credentials", path, dir)
				}
			default:
				if want := filepath.Join(dir, kind); filepath.Dir(path) != want {
					t.Errorf("%s path = %s, want it directly in %s", kind, path, want)
				}
			}
		}
	})
	// And the layout of the default profile did not move because of it.
	if got, want := filepath.Dir(cachePaths(t)["aws"]), filepath.Join(root, "aws"); got != want {
		t.Errorf("default aws dir = %s, want %s", got, want)
	}
}

// What is written inside a profile keeps the modes the root has: 0600 files
// and 0700 directories, and the lock file of a cache entry is 0600 too.
func TestProfileStateKeepsFileModes(t *testing.T) {
	root := profileHome(t)
	withProfile(t, "work", func() {
		if err := saveSession(profileTestIssuer, Session{RefreshToken: "r", Email: "a@example.com"}); err != nil {
			t.Fatal(err)
		}
		if err := saveProfileLastIssuer(profileTestIssuer); err != nil {
			t.Fatal(err)
		}
		cache := filepath.Join(root, "profiles", "work", "aws", "entry.json")
		if err := withCacheLock(cache, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	})
	dir := filepath.Join(root, "profiles", "work")
	for path, want := range map[string]os.FileMode{
		dir:                            0o700,
		filepath.Join(dir, "sessions"): 0o700,
		filepath.Join(dir, "aws"):      0o700,
		filepath.Join(dir, "sessions", sessionFileName(profileTestIssuer)+".json"): 0o600,
		filepath.Join(dir, lastIssuerFile):                                         0o600,
		filepath.Join(dir, "aws", "entry.json.lock"):                               0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
		}
	}
}

// The flag wins over the variable, in each place it can be given.
func TestProfileFlagBeatsTheEnvironment(t *testing.T) {
	profileHome(t)
	t.Setenv(envProfile, "from-env")

	if got, err := activeProfile(); err != nil || got != "from-env" {
		t.Fatalf("env alone: %q, %v", got, err)
	}

	rest, err := leadingProfile([]string{"--profile", "from-flag", "whoami", "--issuer", "x"})
	if err != nil || strings.Join(rest, " ") != "whoami --issuer x" {
		t.Fatalf("leading --profile: %v, %v", rest, err)
	}
	if got, err := activeProfile(); err != nil || got != "from-flag" {
		t.Errorf("--profile over env: %q, %v", got, err)
	}

	profileFlagValue = nil
	if _, err = leadingProfile([]string{"--profile=eq-form", "whoami"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := activeProfile(); got != "eq-form" {
		t.Errorf("--profile=: %q", got)
	}

	// After the command name: a command's own flag set.
	profileFlagValue = nil
	flags := flag.NewFlagSet("x", flag.ContinueOnError)
	addProfileFlag(flags)
	if err = flags.Parse([]string{"--profile", "after"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := activeProfile(); got != "after" {
		t.Errorf("--profile after the command: %q", got)
	}

	// run() starts every invocation clean: a flag left by an earlier one does not leak.
	profileFlagValue = nil
	if err = run([]string{"profiles"}); err != nil {
		t.Fatal(err)
	}
	if profileFlagValue != nil {
		t.Errorf("run left the profile flag set: %q", *profileFlagValue)
	}
}

// A name outside [a-z0-9-]{1,32}, or starting with a hyphen, is a usage error,
// from the flag and from the variable alike, and nothing is written.
func TestInvalidProfileNamesAreRefused(t *testing.T) {
	root := profileHome(t)
	bad := []string{"Work", "a_b", "a b", "a/b", "..", "../x", "x.y", "-x", "--x", "é", strings.Repeat("a", 33)}
	for _, name := range bad {
		profileFlagValue = nil
		err := run([]string{"--profile=" + name, "profiles"})
		if err == nil || codeFor(err) != exitUsage {
			t.Errorf("--profile=%q: err = %v (code %d), want a usage error", name, err, codeFor(err))
		}

		profileFlagValue = nil
		t.Setenv(envProfile, name)
		err = run([]string{"profiles"})
		if err == nil || codeFor(err) != exitUsage || !strings.Contains(err.Error(), envProfile) {
			t.Errorf("$%s=%q: err = %v (code %d), want a usage error naming the variable", envProfile, name, err, codeFor(err))
		}
		t.Setenv(envProfile, "")
	}
	for _, name := range []string{"a", "0", "work-2", "a-", strings.Repeat("a", 32)} {
		if got, err := checkProfile(name); err != nil || got != name {
			t.Errorf("%q: %q, %v, want it accepted", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "profiles")); !os.IsNotExist(err) {
		t.Errorf("a refused name created %s: %v", filepath.Join(root, "profiles"), err)
	}
	// A flag with no value.
	if err := run([]string{"--profile"}); err == nil || codeFor(err) != exitUsage {
		t.Errorf("--profile with no name: %v", err)
	}
}

// profileServer is an issuer that refreshes, lists two grants and counts every
// request, so a test can say that nothing was asked of it.
func profileServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + r.Form.Get("refresh_token"), "refresh_token": r.Form.Get("refresh_token"), "expires_in": 600,
			})
		case "/.access/grants":
			_ = json.NewEncoder(w).Encode(map[string]any{"grants": []map[string]any{
				{"audience": "k8s:prod", "kind": "exchange", "through": []string{"all:infra"}},
				{"audience": "aws:1111:power", "kind": "exchange", "through": []string{"all:infra"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	return server, &requests
}

func profileSignIn(t *testing.T, profile, issuer, email string) {
	t.Helper()
	withProfile(t, profile, func() {
		if err := saveSession(issuer, Session{RefreshToken: "rt-" + email, Subject: "sub-" + email, Email: email}); err != nil {
			t.Fatal(err)
		}
	})
}

// A profile with no sign-in is not signed in, in the profile's own words, and
// is never answered from the default profile's: not from its session, not from
// the old single-file session.json, and with no request to the issuer.
func TestUnknownProfileIsNotSignedInAndNeverFallsBackToTheDefault(t *testing.T) {
	root := profileHome(t)
	server, requests := profileServer(t)
	profileSignIn(t, "", server.URL, "ada@example.com")
	choiceConfig(t, "lastIssuer: "+server.URL+"\n")

	// The default profile answers.
	if _, err := captureStdoutErr(t, func() error { return run([]string{"whoami", "--issuer", server.URL}) }); err != nil {
		t.Fatalf("the default profile is signed in: %v", err)
	}
	requests.Store(0)

	for _, args := range [][]string{
		{"--profile", "ghost", "whoami", "--issuer", server.URL},
		{"whoami", "--profile", "ghost", "--issuer", server.URL},
		{"--profile", "ghost", "whoami"}, // the issuer is only the installation's last one
		{"--profile", "ghost", "kube-token", "--audience", "k8s:prod", "--issuer", server.URL},
		{"--profile", "ghost", "token", "--audience", "openbao", "--issuer", server.URL},
		{"--profile", "ghost", "aws", "--audience", "aws:1111:power", "--issuer", server.URL},
	} {
		out, err := captureStdoutErr(t, func() error { return run(args) })
		if !errors.Is(err, errNotSignedIn) || codeFor(err) != exitNotSignedIn {
			t.Errorf("%v: err = %v (code %d), want not signed in", args, err, codeFor(err))
			continue
		}
		if !strings.Contains(err.Error(), "profile ghost") || !strings.Contains(err.Error(), "login --profile ghost") {
			t.Errorf("%v: the message does not name the profile: %v", args, err)
		}
		if out != "" {
			t.Errorf("%v: wrote %q to stdout", args, out)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("an unknown profile sent %d requests to the issuer, want none", n)
	}

	// The default profile's message is the one it always was.
	if got := errNotSignedIn.Error(); got != "not signed in — run `sluisctl login`" {
		t.Errorf("the default message changed: %q", got)
	}

	// The old session.json belongs to the default profile alone.
	if err := os.Remove(mustSessionPath(t, server.URL)); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(root, "session.json")
	if err := os.WriteFile(legacy, []byte(`{"refresh_token":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if session, err := loadSession(server.URL); err != nil || session.RefreshToken != "old" {
		t.Fatalf("the default profile no longer adopts session.json: %+v, %v", session, err)
	}
	withProfile(t, "ghost", func() {
		if _, err := loadSession(server.URL); !errors.Is(err, errNotSignedIn) {
			t.Errorf("a named profile adopted the legacy session: %v", err)
		}
	})
}

// Two profiles hold two sign-ins at the same issuer at once, each answering as
// its own person, and neither sees the other's issuers when choosing one.
func TestProfilesHoldSeparateSignInsAtOneIssuer(t *testing.T) {
	profileHome(t)
	server, _ := profileServer(t)
	other := "https://access.elsewhere.example"
	profileSignIn(t, "", server.URL, "ada@example.com")
	profileSignIn(t, "work", server.URL, "bo@example.com")
	profileSignIn(t, "work", other, "bo@example.com")

	for profile, want := range map[string]string{"": "ada@example.com", "work": "bo@example.com"} {
		args := []string{"whoami", "--issuer", server.URL}
		if profile != "" {
			args = append([]string{"--profile", profile}, args...)
		}
		out, err := captureStdoutErr(t, func() error { return run(args) })
		if err != nil {
			t.Fatalf("whoami in %q: %v", profile, err)
		}
		if first, _, _ := strings.Cut(out, "\n"); first != want {
			t.Errorf("whoami in %q starts %q, want %q", profile, first, want)
		}
		if profile != "" && !strings.Contains(out, "profile: work\n") {
			t.Errorf("whoami in %q does not name the profile:\n%s", profile, out)
		}
		if profile == "" && strings.Contains(out, "profile") {
			t.Errorf("whoami in the default profile mentions a profile:\n%s", out)
		}
	}

	// Two live issuers in `work` are ambiguous there; the default has one.
	if _, err := loadConfig("", ""); err != nil {
		t.Errorf("the default profile has one live issuer: %v", err)
	}
	withProfile(t, "work", func() {
		if _, err := loadConfig("", ""); err == nil {
			t.Error("two live issuers in a profile were not ambiguous")
		}
	})
}

// kubeconfig under a profile bakes the profile into the plugin, names the
// context and the user apart from the default profile's, and leaves the
// default profile's alone; without a profile the output is what it was.
func TestKubeconfigBakesTheProfileAndKeepsNamesApart(t *testing.T) {
	profileHome(t)
	server, _ := profileServer(t)
	profileSignIn(t, "", server.URL, "ada@example.com")
	profileSignIn(t, "work", server.URL, "bo@example.com")
	fake := &fakeKube{users: map[string][]string{}, contexts: map[string]string{}}
	withFakeKube(t, fake)

	if _, err := captureStdoutErr(t, func() error { return run([]string{"kubeconfig", "--issuer", server.URL}) }); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The golden: exactly the arguments the default profile has always had.
	golden := []string{
		"--exec-api-version=client.authentication.k8s.io/v1",
		"--exec-command=" + binary,
		"--exec-arg=kube-token",
		"--exec-arg=--audience=k8s:prod",
		"--exec-arg=--issuer=" + server.URL,
		"--exec-interactive-mode=Never",
	}
	if got := fake.users["sluisctl:prod"]; strings.Join(got, "\n") != strings.Join(golden, "\n") {
		t.Errorf("default user args:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(golden, "\n"))
	}
	if fake.contexts["prod"] != "sluisctl:prod" || len(fake.contexts) != 1 || len(fake.users) != 1 {
		t.Errorf("default contexts %v users %v, want only prod -> sluisctl:prod", fake.contexts, fake.users)
	}

	out, err := captureStdoutErr(t, func() error { return run([]string{"--profile", "work", "kubeconfig", "--issuer", server.URL}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "context prod+work\n") {
		t.Errorf("the output does not name the context it wrote:\n%s", out)
	}
	workArgs := fake.users["sluisctl:prod+work"]
	if strings.Join(workArgs, "\n") != strings.Join(append(golden[:5:5], "--exec-arg=--profile=work", golden[5]), "\n") {
		t.Errorf("work user args:\n%s", strings.Join(workArgs, "\n"))
	}
	if fake.contexts["prod+work"] != "sluisctl:prod+work" {
		t.Errorf("work context -> %q", fake.contexts["prod+work"])
	}
	if strings.Join(fake.users["sluisctl:prod"], "\n") != strings.Join(golden, "\n") || fake.contexts["prod"] != "sluisctl:prod" {
		t.Errorf("the default profile's entries changed: %v %v", fake.users["sluisctl:prod"], fake.contexts)
	}
	if len(fake.users) != 2 || len(fake.contexts) != 2 {
		t.Errorf("users %v contexts %v, want one of each per profile", fake.users, fake.contexts)
	}
}

// aws-config under a profile writes a block of its own, with its own names and
// the profile on every credential_process line; neither profile's run removes
// the other's block, and the default profile's lines are unchanged.
func TestAWSConfigWritesABlockPerProfile(t *testing.T) {
	profileHome(t)
	server, _ := profileServer(t)
	profileSignIn(t, "", server.URL, "ada@example.com")
	profileSignIn(t, "work", server.URL, "bo@example.com")
	file := filepath.Join(t.TempDir(), "aws-config")
	t.Setenv("AWS_CONFIG_FILE", file)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	if _, err = captureStdoutErr(t, func() error { return run([]string{"aws-config", "--issuer", server.URL}) }); err != nil {
		t.Fatal(err)
	}
	defaultBlock := "# >>> sluisctl >>>\n[profile power@1111]\ncredential_process = " + binary +
		" aws --audience aws:1111:power --issuer " + server.URL + "\n# <<< sluisctl <<<\n"
	if got := readFile(t, file); got != defaultBlock {
		t.Fatalf("the default profile's block changed:\n%s\nwant:\n%s", got, defaultBlock)
	}

	if _, err = captureStdoutErr(t, func() error { return run([]string{"--profile", "work", "aws-config", "--issuer", server.URL}) }); err != nil {
		t.Fatal(err)
	}
	workBlock := "# >>> sluisctl (profile work) >>>\n[profile power@1111+work]\ncredential_process = " + binary +
		" aws --audience aws:1111:power --issuer " + server.URL + " --profile work\n# <<< sluisctl (profile work) <<<\n"
	if got := readFile(t, file); got != defaultBlock+workBlock {
		t.Fatalf("after the work profile:\n%s\nwant both blocks:\n%s", got, defaultBlock+workBlock)
	}

	// Again, each: replaced in place, never duplicated, never one over the other.
	for _, args := range [][]string{
		{"--profile", "work", "aws-config", "--issuer", server.URL},
		{"aws-config", "--issuer", server.URL},
	} {
		if _, err = captureStdoutErr(t, func() error { return run(args) }); err != nil {
			t.Fatal(err)
		}
	}
	got := readFile(t, file)
	if strings.Count(got, "[profile power@1111]") != 1 || strings.Count(got, "[profile power@1111+work]") != 1 {
		t.Errorf("a second run duplicated or lost a profile:\n%s", got)
	}
}

func TestR2ProfilesCarryTheProfile(t *testing.T) {
	grants := []cloudflareGrant{{Preset: "uploads", R2: true, Endpoint: "https://r2.example"}}
	plain, names := r2AWSProfiles("sluisctl", "https://issuer.example", grants)
	same, _ := r2AWSProfilesFor("sluisctl", "https://issuer.example", "", grants)
	if plain != same || strings.Contains(plain, "--profile") || names[0] != "uploads@r2" {
		t.Errorf("the default profile's R2 entry changed:\n%s %v", plain, names)
	}
	named, names := r2AWSProfilesFor("sluisctl", "https://issuer.example", "work", grants)
	if names[0] != "uploads@r2+work" || !strings.Contains(named, "[profile uploads@r2+work]") ||
		!strings.Contains(named, "cloudflare r2 uploads --issuer https://issuer.example --profile work\n") {
		t.Errorf("the named profile's R2 entry:\n%s %v", named, names)
	}
}

func TestShowClaimsNamesTheProfileWhenItIsNotTheDefault(t *testing.T) {
	profileHome(t)
	jwt := fixtureJWT(t, map[string]any{"iss": "https://issuer.example", "sub": "a", "aud": "openbao"})
	var plain, named bytes.Buffer
	if err := showClaims(&plain, jwt, "yaml"); err != nil {
		t.Fatal(err)
	}
	withProfile(t, "work", func() {
		if err := showClaims(&named, jwt, "yaml"); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(plain.String(), "profile") {
		t.Errorf("the default profile's claims mention a profile:\n%s", plain.String())
	}
	if !strings.Contains(named.String(), "profile: work\n") {
		t.Errorf("the named profile's claims do not name it:\n%s", named.String())
	}
}

// The login guard is asked of the profile's own session. A different person
// signing in under `work` neither touches nor is stopped by the default
// profile's session, and the other way round; and it leaves config.yaml alone.
func TestLoginGuardRunsPerProfile(t *testing.T) {
	g := guardLogin(t, boFresh)
	t.Cleanup(func() { profileFlagValue = nil })
	g.seed(t, Session{RefreshToken: adaLive.RefreshToken, Subject: adaLive.Subject, Email: adaLive.Email,
		Expires: time.Now().Add(time.Hour)})
	cfgBefore, sessBefore := g.snapshot(t)

	// Bo signs in under a profile while Ada is signed in at the default one: no refusal.
	err := g.login(t, "--profile", "work")
	profileFlagValue = nil
	if err != nil {
		t.Fatalf("a different person in another profile was refused: %v", err)
	}
	if !strings.Contains(g.stdout(t), "Signed in as bo@north.example (profile work).") {
		t.Errorf("stdout = %q", g.stdout(t))
	}
	cfgAfter, sessAfter := g.snapshot(t)
	if string(cfgAfter) != string(cfgBefore) || string(sessAfter) != string(sessBefore) {
		t.Errorf("signing in under a profile touched the default profile:\nconfig %s\nsession %s", cfgAfter, sessAfter)
	}
	if got := g.signedInAs(t); got.Email != adaLive.Email {
		t.Errorf("the default profile is now %s, want %s", got.Email, adaLive.Email)
	}
	withProfile(t, "work", func() {
		if got := g.signedInAs(t); got.Email != boFresh.Email {
			t.Errorf("work is %s, want %s", got.Email, boFresh.Email)
		}
		if got := readProfileLastIssuer(); got != g.issuer {
			t.Errorf("work's last issuer = %q, want %q", got, g.issuer)
		}
	})
	if cfg, err := readConfigFile(); err != nil || cfg.LastIssuer != "" {
		t.Errorf("a profile sign-in wrote lastIssuer %q into config.yaml (%v)", cfg.LastIssuer, err)
	}

	// Bo in `work` again is the same person: fine. Ada, another person, in `work`: refused,
	// told about profiles, and `work` is unchanged.
	err = g.login(t, "--profile", "work")
	profileFlagValue = nil
	if err != nil {
		t.Fatalf("the same person in the same profile was refused: %v", err)
	}
	ada := guardLoginAs(t, g, Session{RefreshToken: "ada-rt2", Subject: adaLive.Subject, Email: adaLive.Email})
	err = ada.login(t, "--profile", "work")
	profileFlagValue = nil
	if !errors.Is(err, errWouldReplaceAnother) {
		t.Fatalf("another person in `work` = %v, want the refusal", err)
	}
	for _, want := range []string{"in profile work", "login --profile <name>", "--replace"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	withProfile(t, "work", func() {
		if got := g.signedInAs(t); got.Email != boFresh.Email {
			t.Errorf("a refused sign-in changed work to %s", got.Email)
		}
	})

	// Bo at the default profile is refused there (Ada is live), and the default message names no profile.
	guardLoginAs(t, g, boFresh)
	err = g.login(t)
	if !errors.Is(err, errWouldReplaceAnother) || strings.Contains(err.Error(), "in profile") ||
		!strings.Contains(err.Error(), "login --profile <name>") {
		t.Errorf("the default profile's refusal = %v", err)
	}
}

// guardLoginAs makes the stubbed browser sign-in answer as someone else on the
// same issuer.
func guardLoginAs(t *testing.T, g *guardRun, fresh Session) *guardRun {
	t.Helper()
	saved := browserLogin
	browserLogin = func(Config) (Session, error) { return fresh, nil }
	t.Cleanup(func() { browserLogin = saved })

	return g
}

// `sluisctl profiles` lists the default profile and every directory under
// profiles/, the person signed in per issuer where a session is live, from
// local files alone, and marks the active one.
func TestProfilesCommandListsWhoIsSignedInWithoutTheNetwork(t *testing.T) {
	root := profileHome(t)
	profileSignIn(t, "", profileTestIssuer, "ada@example.com")
	profileSignIn(t, "work", profileTestIssuer, "bo@example.com")
	profileSignIn(t, "work", "https://access.elsewhere.example", "bo@example.com")
	// An expired session does not count; an empty profile and a stray file do not break the listing.
	withProfile(t, "lapsed", func() {
		if err := saveSession(profileTestIssuer, Session{RefreshToken: "r", Email: "cy@example.com", Expires: time.Now().Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.MkdirAll(filepath.Join(root, "profiles", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "profiles", "stray.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "profiles", "Not_A_Profile"), 0o700); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdoutErr(t, func() error { return run([]string{"--profile", "work", "profiles"}) })
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"  default                            " + profileTestIssuer + "  ada@example.com",
		"  empty                              not signed in",
		"  lapsed                             not signed in",
		"* work                               https://access.elsewhere.example  bo@example.com",
		"                                     " + profileTestIssuer + "  bo@example.com",
		"",
	}, "\n")
	if out != want {
		t.Errorf("profiles:\n%s\nwant:\n%s", out, want)
	}

	if err = run([]string{"profiles", "extra"}); err == nil || codeFor(err) != exitUsage {
		t.Errorf("profiles takes no arguments: %v", err)
	}
}

// A named profile signs in without writing config.yaml, so the client it
// signed in as is its session's, and a refresh uses that one.
func TestNamedProfileClientComesFromItsSession(t *testing.T) {
	profileHome(t)
	choiceConfig(t, "clientId: installation-wide\n")
	profileSignIn(t, "work", profileTestIssuer, "bo@example.com")
	withProfile(t, "work", func() {
		session, err := loadSession(profileTestIssuer)
		if err != nil {
			t.Fatal(err)
		}
		session.Client = "work-client"
		if err = saveSession(profileTestIssuer, session); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(profileTestIssuer, "")
		if err != nil || cfg.ClientID != "work-client" {
			t.Errorf("work's client = %q, %v, want its session's", cfg.ClientID, err)
		}
		if cfg, err = loadConfig(profileTestIssuer, "explicit"); err != nil || cfg.ClientID != "explicit" {
			t.Errorf("--client = %q, %v, want it to win", cfg.ClientID, err)
		}
	})
	if cfg, err := loadConfig(profileTestIssuer, ""); err != nil || cfg.ClientID != "installation-wide" {
		t.Errorf("the default profile's client = %q, %v", cfg.ClientID, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

// The Postgres client-certificate cache is keyed by who is signed in as well
// as by the common name: with an explicit --common-name, a certificate minted
// under another person's sign-in is never handed to the next person, and one
// from before the identity was recorded is minted again.
func TestPsqlDoesNotReuseAnotherPersonsCertificateForTheSameCommonName(t *testing.T) {
	newFakeClient(t, "psql")
	testRunChild(t)
	bao := newFakeOpenBAO(t)
	issuer := newFakeIssuer(t)
	signedInHome(t, issuer) // ada
	t.Setenv(envProfile, "")
	run1 := func() error {
		return run([]string{"psql", "--issuer", issuer, "--address", bao.URL, "-ns", "staging", "--common-name", "shared-service"})
	}
	signs := func() int { return count(bao.calls, "pki/sign/db-client") }
	mustRun := func(want int, why string) {
		t.Helper()
		if _, err := captureStdoutErr(t, run1); err != nil {
			t.Fatal(err)
		}
		if got := signs(); got != want {
			t.Fatalf("signs = %d, want %d: %s", got, want, why)
		}
	}

	mustRun(1, "the first mint")
	mustRun(1, "the same person reuses their certificate")

	if err := saveSession(issuer, Session{RefreshToken: "b-refresh", Email: "bo@north.example"}); err != nil {
		t.Fatal(err)
	}
	mustRun(2, "another person asking for the same common name must not be handed ada's certificate")
	mustRun(2, "and bo reuses their own")

	// The record is what decides: without it, even the same person mints again.
	if err := os.Remove(leafIdentityFile(credentialBase(t, bao.URL, "staging", "db-client"))); err != nil {
		t.Fatal(err)
	}
	mustRun(3, "a certificate with no recorded identity is a miss")
	mustRun(3, "and is recorded again")
}

// The certificate cache is a profile's own: the same person signed in under two
// profiles has two certificates, each under its profile's directory, and
// neither run touches the other's.
func TestPsqlCertificateCacheIsPerProfile(t *testing.T) {
	newFakeClient(t, "psql")
	testRunChild(t)
	bao := newFakeOpenBAO(t)
	issuer := newFakeIssuer(t)
	home := signedInHome(t, issuer)
	t.Setenv(envProfile, "")
	profileSignIn(t, "work", issuer, theSubject)
	runIn := func(profile string) {
		t.Helper()
		args := []string{"psql", "--issuer", issuer, "--address", bao.URL, "-ns", "staging", "--common-name", "shared-service"}
		if profile != "" {
			args = append([]string{"--profile", profile}, args...)
		}
		if _, err := captureStdoutErr(t, func() error { return run(args) }); err != nil {
			t.Fatalf("psql in %q: %v", profile, err)
		}
	}
	signs := func() int { return count(bao.calls, "pki/sign/db-client") }

	runIn("")
	runIn("work")
	if got := signs(); got != 2 {
		t.Fatalf("signs = %d, want one per profile (2)", got)
	}
	runIn("")
	runIn("work")
	if got := signs(); got != 2 {
		t.Errorf("signs = %d after a second run in each, want both reused (2)", got)
	}

	root := filepath.Join(home, ".config", "sluisctl")
	var inDefault, inWork int
	if err := filepath.WalkDir(filepath.Join(root, "credentials"), func(path string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, "client.crt") {
			inDefault++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(filepath.Join(root, "profiles", "work", "credentials"), func(path string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, "client.crt") {
			inWork++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if inDefault != 1 || inWork != 1 {
		t.Errorf("certificates: %d in the default profile and %d in work, want one each", inDefault, inWork)
	}
}
