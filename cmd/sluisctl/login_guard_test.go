package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// guardRun is a `login` against an issuer that knows nothing, whose sign-in
// answers with whatever session the test hands it, and whose stdout is kept.
type guardRun struct {
	issuer string
	out    string
}

// guardLogin stands in for the browser sign-in so that it returns fresh, and
// returns a function that runs `login` with the given flags and reports what
// came out.
func guardLogin(t *testing.T, fresh Session) *guardRun {
	t.Helper()
	choiceEnv(t)
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)

	savedDetect, savedBrowser, savedOut := withoutBrowser, browserLogin, stdout
	outPath := filepath.Join(t.TempDir(), "stdout")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create stdout: %v", err)
	}
	stdout = out
	withoutBrowser = func() bool { return false }
	browserLogin = func(Config) (Session, error) { return fresh, nil }
	t.Cleanup(func() {
		withoutBrowser, browserLogin, stdout = savedDetect, savedBrowser, savedOut
		_ = out.Close()
	})

	return &guardRun{issuer: server.URL, out: outPath}
}

func (g *guardRun) login(t *testing.T, extra ...string) error {
	t.Helper()
	return login(append([]string{"--issuer", g.issuer, "--client", "sluisctl"}, extra...))
}

func (g *guardRun) stdout(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(g.out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// snapshot is the bytes of config.yaml and of the issuer's session file, or
// nil for a file that is not there.
func (g *guardRun) snapshot(t *testing.T) (config, session []byte) {
	t.Helper()
	cfgPath, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	sessPath, err := sessionPath(g.issuer)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		raw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return raw
	}
	return read(cfgPath), read(sessPath)
}

func (g *guardRun) seed(t *testing.T, existing Session) {
	t.Helper()
	if err := saveSession(g.issuer, existing); err != nil {
		t.Fatalf("seed the session: %v", err)
	}
	// config.yaml with something in it, so that an overwrite shows.
	choiceConfig(t, "clientId: before\n")
}

func (g *guardRun) signedInAs(t *testing.T) Session {
	t.Helper()
	session, err := loadSession(g.issuer)
	if err != nil {
		t.Fatalf("load the session: %v", err)
	}
	return session
}

var (
	adaLive = Session{RefreshToken: "ada-rt", Subject: "sub-ada", Email: "ada@north.example"}
	boFresh = Session{RefreshToken: "bo-rt", Subject: "sub-bo", Email: "bo@north.example"}
)

// A live session of someone else is not replaced, and nothing on disk moves:
// not the session, not config.yaml.
func TestLoginRefusesToReplaceAnotherPersonsLiveSession(t *testing.T) {
	g := guardLogin(t, boFresh)
	g.seed(t, Session{RefreshToken: adaLive.RefreshToken, Subject: adaLive.Subject, Email: adaLive.Email,
		Expires: time.Now().Add(time.Hour)})
	cfgBefore, sessBefore := g.snapshot(t)

	err := g.login(t)
	if !errors.Is(err, errWouldReplaceAnother) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if codeFor(err) != 1 {
		t.Errorf("exit code = %d, want 1", codeFor(err))
	}
	for _, want := range []string{"ada@north.example", "bo@north.example", "every process", "--replace"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	cfgAfter, sessAfter := g.snapshot(t)
	if string(cfgAfter) != string(cfgBefore) {
		t.Errorf("config.yaml changed:\n%s\n--- was ---\n%s", cfgAfter, cfgBefore)
	}
	if string(sessAfter) != string(sessBefore) {
		t.Errorf("the session file changed:\n%s\n--- was ---\n%s", sessAfter, sessBefore)
	}
	if strings.Contains(g.stdout(t), "Signed in") {
		t.Errorf("a refused sign-in said it signed in: %q", g.stdout(t))
	}
}

// An existing session with no recorded end counts as live: the issuer gave
// none, which is the usual case, and the safe side is to ask.
func TestLoginTreatsASessionWithNoExpiryAsLive(t *testing.T) {
	g := guardLogin(t, boFresh)
	g.seed(t, adaLive)

	if err := g.login(t); !errors.Is(err, errWouldReplaceAnother) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if got := g.signedInAs(t); got.Subject != adaLive.Subject {
		t.Errorf("signed in as %q, want the first person still", got.Subject)
	}
}

// The same person signing in again is never asked anything.
func TestLoginSameSubjectIsSaved(t *testing.T) {
	again := Session{RefreshToken: "ada-rt-2", Subject: adaLive.Subject, Email: "ada.renamed@north.example"}
	g := guardLogin(t, again)
	g.seed(t, adaLive)

	if err := g.login(t); err != nil {
		t.Fatalf("login: %v", err)
	}
	if got := g.signedInAs(t); got.RefreshToken != "ada-rt-2" {
		t.Errorf("session = %+v, want the new one", got)
	}
	if strings.Contains(g.stdout(t), "Replaced") {
		t.Errorf("a re-login reported a replacement: %q", g.stdout(t))
	}
}

// A session whose end has passed cannot be used, so there is nobody to
// switch away from.
func TestLoginExpiredExistingSessionIsReplaced(t *testing.T) {
	g := guardLogin(t, boFresh)
	g.seed(t, Session{RefreshToken: "old", Subject: adaLive.Subject, Email: adaLive.Email,
		Expires: time.Now().Add(-time.Minute)})

	if err := g.login(t); err != nil {
		t.Fatalf("login: %v", err)
	}
	if got := g.signedInAs(t); got.Subject != "sub-bo" {
		t.Errorf("signed in as %q, want the new person", got.Subject)
	}
}

func TestLoginWithNoExistingSessionIsSaved(t *testing.T) {
	g := guardLogin(t, boFresh)

	if err := g.login(t); err != nil {
		t.Fatalf("login: %v", err)
	}
	if got := g.signedInAs(t); got.Subject != "sub-bo" {
		t.Errorf("signed in as %q, want the new person", got.Subject)
	}
	if !strings.Contains(g.stdout(t), "Signed in as bo@north.example.") {
		t.Errorf("stdout = %q", g.stdout(t))
	}
}

// An unreadable session is a cache to replace, as it is everywhere else.
func TestLoginUnreadableExistingSessionIsReplaced(t *testing.T) {
	g := guardLogin(t, boFresh)
	path, err := sessionPath(g.issuer)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = g.login(t); err != nil {
		t.Fatalf("login: %v", err)
	}
	if got := g.signedInAs(t); got.Subject != "sub-bo" {
		t.Errorf("signed in as %q, want the new person", got.Subject)
	}
}

// `--replace` is the person saying the switch is meant: it behaves as login
// always did, and says whose sign-in it replaced.
func TestLoginReplaceSwitchesPersonAndSaysSo(t *testing.T) {
	g := guardLogin(t, boFresh)
	g.seed(t, Session{RefreshToken: adaLive.RefreshToken, Subject: adaLive.Subject, Email: adaLive.Email,
		Expires: time.Now().Add(time.Hour)})

	if err := g.login(t, "--replace"); err != nil {
		t.Fatalf("login --replace: %v", err)
	}
	if got := g.signedInAs(t); got.Subject != "sub-bo" || got.RefreshToken != "bo-rt" {
		t.Errorf("session = %+v, want the new person's", got)
	}
	out := g.stdout(t)
	if !strings.Contains(out, "Replaced the sign-in of ada@north.example.") ||
		!strings.Contains(out, "Signed in as bo@north.example.") {
		t.Errorf("stdout = %q", out)
	}
}

// With no subject on one side the comparison falls back to the email, the
// order cacheIdentity uses.
func TestLoginWithoutASubjectComparesEmails(t *testing.T) {
	t.Run("different email is refused", func(t *testing.T) {
		g := guardLogin(t, Session{RefreshToken: "bo-rt", Email: "bo@north.example"})
		g.seed(t, adaLive)
		if err := g.login(t); !errors.Is(err, errWouldReplaceAnother) {
			t.Fatalf("err = %v, want the refusal", err)
		}
	})
	t.Run("same email is saved, whatever the case", func(t *testing.T) {
		g := guardLogin(t, Session{RefreshToken: "ada-rt-2", Email: "Ada@North.example"})
		g.seed(t, adaLive)
		if err := g.login(t); err != nil {
			t.Fatalf("login: %v", err)
		}
		if got := g.signedInAs(t); got.RefreshToken != "ada-rt-2" {
			t.Errorf("session = %+v, want the new one", got)
		}
	})
	t.Run("a subject on both sides decides, not the email", func(t *testing.T) {
		g := guardLogin(t, Session{RefreshToken: "bo-rt", Subject: "sub-bo", Email: adaLive.Email})
		g.seed(t, adaLive)
		err := g.login(t)
		if !errors.Is(err, errWouldReplaceAnother) {
			t.Fatalf("err = %v, want the refusal", err)
		}
		if !strings.Contains(err.Error(), "sub-ada") || !strings.Contains(err.Error(), "sub-bo") {
			t.Errorf("two people with one address are not told apart: %v", err)
		}
	})
	t.Run("a subject only, on both sides", func(t *testing.T) {
		g := guardLogin(t, Session{RefreshToken: "bo-rt", Subject: "sub-bo"})
		g.seed(t, Session{RefreshToken: "ada-rt", Subject: "sub-ada"})
		err := g.login(t)
		if !errors.Is(err, errWouldReplaceAnother) || !strings.Contains(err.Error(), "sub-ada") {
			t.Fatalf("err = %v, want the refusal naming the subjects", err)
		}
	})
	t.Run("a subject on one side and an email on the other is refused", func(t *testing.T) {
		for name, tc := range map[string]struct{ existing, fresh Session }{
			"subject only then email only": {
				Session{RefreshToken: "ada-rt", Subject: "sub-ada"}, Session{RefreshToken: "bo-rt", Email: "bo@north.example"}},
			"email only then subject only": {
				Session{RefreshToken: "bo-rt", Email: "bo@north.example"}, Session{RefreshToken: "ada-rt", Subject: "sub-ada"}},
		} {
			g := guardLogin(t, tc.fresh)
			g.seed(t, tc.existing)
			cfgBefore, sessBefore := g.snapshot(t)
			err := g.login(t)
			if !errors.Is(err, errWouldReplaceAnother) || !strings.Contains(err.Error(), "cannot tell") {
				t.Fatalf("%s: err = %v, want the refusal saying it cannot tell", name, err)
			}
			cfgAfter, sessAfter := g.snapshot(t)
			if string(cfgAfter) != string(cfgBefore) || string(sessAfter) != string(sessBefore) {
				t.Errorf("%s: a refused sign-in changed a file", name)
			}
		}
	})
	t.Run("an existing live session that names nobody is refused, and called unnamed", func(t *testing.T) {
		g := guardLogin(t, boFresh)
		g.seed(t, Session{RefreshToken: "who-rt"})
		cfgBefore, sessBefore := g.snapshot(t)
		err := g.login(t)
		if !errors.Is(err, errWouldReplaceAnother) {
			t.Fatalf("err = %v, want the refusal", err)
		}
		for _, want := range []string{"an unnamed sign-in", "bo@north.example", "cannot tell", "--replace"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal does not say %q: %v", want, err)
			}
		}
		if strings.Contains(err.Error(), ": .") {
			t.Errorf("the refusal prints an empty name: %v", err)
		}
		cfgAfter, sessAfter := g.snapshot(t)
		if string(cfgAfter) != string(cfgBefore) || string(sessAfter) != string(sessBefore) {
			t.Error("a refused sign-in changed a file")
		}
	})
	t.Run("--replace over an unnamed session is allowed and says so", func(t *testing.T) {
		g := guardLogin(t, boFresh)
		g.seed(t, Session{RefreshToken: "who-rt"})
		if err := g.login(t, "--replace"); err != nil {
			t.Fatalf("login --replace: %v", err)
		}
		if !strings.Contains(g.stdout(t), "Replaced the sign-in of an unnamed sign-in.") {
			t.Errorf("stdout = %q", g.stdout(t))
		}
	})
	t.Run("an unnamed session that has expired is replaced", func(t *testing.T) {
		g := guardLogin(t, boFresh)
		g.seed(t, Session{RefreshToken: "who-rt", Expires: time.Now().Add(-time.Minute)})
		if err := g.login(t); err != nil {
			t.Fatalf("login: %v", err)
		}
	})
}

// The device flow goes through the same check: the fake issuer signs in
// ada@north.example, so another live person is refused and the same one is not.
func TestLoginDeviceFlowIsGuardedToo(t *testing.T) {
	savedSleep := deviceSleep
	deviceSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { deviceSleep = savedSleep })

	for _, tc := range []struct {
		name     string
		existing Session
		refused  bool
	}{
		{"another person", Session{RefreshToken: "bo-rt", Subject: "sub-bo", Email: "bo@north.example"}, true},
		{"the same person", Session{RefreshToken: "old", Subject: "ada@north.example", Email: "ada@north.example"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := guardLogin(t, Session{})
			device := httptest.NewServer(&fakeDeviceIssuer{})
			t.Cleanup(device.Close)
			g.issuer = device.URL
			g.seed(t, tc.existing)
			cfgBefore, sessBefore := g.snapshot(t)

			err := g.login(t, "--device")
			if tc.refused {
				if !errors.Is(err, errWouldReplaceAnother) {
					t.Fatalf("err = %v, want the refusal", err)
				}
				cfgAfter, sessAfter := g.snapshot(t)
				if string(cfgAfter) != string(cfgBefore) || string(sessAfter) != string(sessBefore) {
					t.Error("a refused device sign-in changed a file")
				}
				return
			}
			if err != nil {
				t.Fatalf("login --device: %v", err)
			}
			if got := g.signedInAs(t); got.RefreshToken != "rt" {
				t.Errorf("session = %+v, want the new one", got)
			}
		})
	}
}
