package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/truvity/sluis/internal/trustroots"
)

// captureOSStderr runs fn with os.Stderr redirected, and returns what it wrote.
func captureOSStderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = writer
	done := make(chan string)
	go func() {
		raw, _ := io.ReadAll(reader)
		done <- string(raw)
	}()
	func() {
		defer func() { os.Stderr = saved }()
		fn()
	}()
	_ = writer.Close()

	return <-done
}

// fileBytes is a file's content, or nil when it is not there.
func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	return raw
}

// The installation's own state that login saves (trust roots, backup
// addresses) is not shared by a named profile's login: signing in under a
// profile at another installation neither clears nor replaces what the default
// profile uses, whether that installation publishes no roots or its own.
func TestNamedLoginLeavesTheDefaultProfilesTrustAndBackupAlone(t *testing.T) {
	for name, publishes := range map[string]bool{"the other installation publishes none": false, "the other installation publishes roots": true} {
		t.Run(name, func(t *testing.T) {
			routeEnv(t, &fakeLambda{})
			t.Setenv(envProfile, "")
			_ = captureRouteStderr(t)

			// The default profile signs in at A, which publishes roots.
			a := newFakeBackupIssuer(t)
			rootA, _ := trustTestCA(t, "Estate A Root")
			withTrustRoots(t, a, a.config, rootA)
			loginHook(t, a)
			configFile, err := configPath()
			if err != nil {
				t.Fatal(err)
			}
			trustFile := savedTrustRoots()
			if trustFile == "" {
				t.Fatal("the default profile saved no roots")
			}
			configBefore, trustBefore := fileBytes(t, configFile), fileBytes(t, trustFile)

			// A named profile signs in at B.
			b := newFakeBackupIssuer(t)
			rootB, _ := trustTestCA(t, "Estate B Root")
			if publishes {
				withTrustRoots(t, b, b.config, rootB)
			} else {
				b.mu.Lock()
				b.configStatus = http.StatusNotFound
				b.mu.Unlock()
			}
			withProfile(t, "work", func() {
				if err := saveSession(b.server.URL, Session{RefreshToken: "r", AccessToken: routeToken, AccessExpires: time.Now().Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
				loginHook(t, b)
			})

			if got := fileBytes(t, configFile); !bytes.Equal(got, configBefore) {
				t.Errorf("config.yaml changed by a named login:\n%s\n--- was ---\n%s", got, configBefore)
			}
			if got := fileBytes(t, trustFile); !bytes.Equal(got, trustBefore) {
				t.Errorf("the default profile's roots changed: %q", got)
			}
			if saved, _ := readConfigFile(); saved.Trust.Issuer != a.server.URL || len(saved.Trust.Roots) != 1 {
				t.Errorf("the default profile's trust = %+v, want estate A's", saved.Trust)
			}

			withProfile(t, "work", func() {
				saved, err := readConfigFile()
				if err != nil {
					t.Fatal(err)
				}
				own := filepath.Join(filepath.Dir(configFile), "profiles", "work")
				switch {
				case publishes && (saved.Trust.Issuer != b.server.URL || !strings.HasPrefix(saved.Trust.File, own)):
					t.Errorf("work's trust = %+v, want B's, saved under %s", saved.Trust, own)
				case !publishes && saved.Trust.Issuer != a.server.URL:
					// Nothing of its own: the shared copy is still estate A's, and
					// the issuer check keeps it from B (see the next test).
					t.Errorf("work's view of the shared trust = %+v", saved.Trust)
				}
				if saved.Backup.Endpoint == "" && publishes {
					t.Errorf("work's backup addresses were not saved: %+v", saved.Backup)
				}
			})
		})
	}
}

// Private roots are used only for the issuer they were saved for. For any other
// they are not offered, and the person is told, so a connection is never made
// on the strength of another installation's roots.
func TestSavedTrustRootsApplyOnlyToTheirOwnIssuer(t *testing.T) {
	routeEnv(t, &fakeLambda{})
	t.Setenv(envOpenBAOCACert, "")
	t.Setenv(envVaultCACert, "")
	t.Setenv(envProfile, "")
	root, _ := trustTestCA(t, "Estate A Root")
	const issuerA, issuerB = "https://a.example.com", "https://b.example.com"
	if _, _, err := saveTrustRoots(issuerA, trustroots.Bundle{PEM: root}); err != nil {
		t.Fatal(err)
	}
	copyPath := savedTrustRoots()

	if path, saved := openbaoCACert("", issuerA+"/"); path != copyPath || !saved {
		t.Errorf("for its own issuer: %q %v", path, saved)
	}
	var path string
	var saved bool
	said := captureOSStderr(t, func() { path, saved = openbaoCACert("", issuerB) })
	if path != "" || saved {
		t.Errorf("for another issuer: %q %v, want none", path, saved)
	}
	for _, want := range []string{"not using the saved trust roots", issuerA, issuerB} {
		if !strings.Contains(said, want) {
			t.Errorf("the message does not say %q: %q", want, said)
		}
	}
	// No issuer to compare: none either, and nothing said.
	said = captureOSStderr(t, func() { path, saved = openbaoCACert("", "") })
	if path != "" || saved || said != "" {
		t.Errorf("no issuer: %q %v %q", path, saved, said)
	}
	// What the caller named always wins and is not compared.
	if path, _ = openbaoCACert("/mine.pem", issuerB); path != "/mine.pem" {
		t.Errorf("--ca-cert: %q", path)
	}

	// Through the commands: the issuer in use decides.
	_ = captureOSStderr(t, func() {
		bao, _, err := parseBaoFlags([]string{"--issuer", issuerB, "--address", "https://openbao.example.com", "status"})
		if err != nil || bao.caCert != "" || bao.caSaved {
			t.Errorf("bao at B: %+v %v", bao, err)
		}
		pg, _, err := parsePgFlags("pg", []string{"--issuer", issuerB, "--address", "https://openbao.example.com", "--", "pg_dump"})
		if err != nil || pg.caCert != "" || pg.caSaved {
			t.Errorf("pg at B: %+v %v", pg, err)
		}
	})
	atA := []string{"--issuer", issuerA, "--address", "https://openbao.example.com", "status"}
	if bao, _, err := parseBaoFlags(atA); err != nil || bao.caCert != copyPath || !bao.caSaved {
		t.Errorf("bao at A: %+v %v", bao, err)
	}
}

// An empty --profile is refused, so a generated command line that lost its
// name does not run as the default person; `default` says it on purpose, and
// an empty variable is the default profile.
func TestAnEmptyProfileFlagIsAUsageError(t *testing.T) {
	profileHome(t)
	t.Setenv(envProfile, "work")
	for _, args := range [][]string{
		{"--profile", "", "profiles"},
		{"--profile=", "profiles"},
		{"profiles", "--profile", ""},
		{"whoami", "--profile="},
		{"kube-token", "--audience", "k8s:x", "--profile", " "},
	} {
		err := run(args)
		if err == nil || codeFor(err) != exitUsage || !strings.Contains(err.Error(), "profile") {
			t.Errorf("%v: %v (code %d), want a usage error naming the profile", args, err, codeFor(err))
		}
	}
	if profileFlagValue != nil {
		t.Errorf("a refused flag was kept: %q", *profileFlagValue)
	}
	if err := run([]string{"--profile", "default", "profiles"}); err != nil {
		t.Errorf("--profile default: %v", err)
	}
	t.Setenv(envProfile, "")
	if name, err := activeProfile(); err != nil || name != "" {
		t.Errorf("an empty variable: %q, %v, want the default profile", name, err)
	}
}

// last-issuer is replaced in one rename: no temporary file is left, and the
// content is whole.
func TestLastIssuerIsWrittenAtomically(t *testing.T) {
	root := profileHome(t)
	withProfile(t, "work", func() {
		for _, issuer := range []string{"https://one.example", "https://two.example"} {
			if err := saveProfileLastIssuer(issuer); err != nil {
				t.Fatal(err)
			}
			if got := readProfileLastIssuer(); got != issuer {
				t.Errorf("last issuer = %q, want %q", got, issuer)
			}
		}
	})
	entries, err := os.ReadDir(filepath.Join(root, "profiles", "work"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("a temporary file was left: %s", e.Name())
		}
	}
}

// A begin marker with no end marker is refused, and the file is not touched.
func TestAWSConfigRefusesAnUnterminatedBlock(t *testing.T) {
	profileHome(t)
	server, _ := profileServer(t)
	profileSignIn(t, "", server.URL, "ada@example.com")
	file := filepath.Join(t.TempDir(), "aws-config")
	t.Setenv("AWS_CONFIG_FILE", file)
	half := "[profile mine]\nregion = eu-west-1\n# >>> sluisctl >>>\n[profile half]\n\n# >>> sluisctl (profile work) >>>\n[profile other]\n"
	if err := os.WriteFile(file, []byte(half), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := captureStdoutErr(t, func() error { return run([]string{"aws-config", "--issuer", server.URL}) })
	if err == nil || !errors.Is(err, errUnterminatedBlock) || !strings.Contains(err.Error(), file) {
		t.Fatalf("err = %v, want the refusal naming %s", err, file)
	}
	if got := readFile(t, file); got != half {
		t.Errorf("the file was changed:\n%s", got)
	}
}

// A named profile has no legacy kubeconfig users to rename, and does not run
// the rename; the default profile still does.
func TestKubeconfigRenamesLegacyUsersOnlyForTheDefaultProfile(t *testing.T) {
	profileHome(t)
	server, _ := profileServer(t)
	profileSignIn(t, "", server.URL, "ada@example.com")
	profileSignIn(t, "work", server.URL, "bo@example.com")
	legacy := []string{"--exec-command=/old", "kube-token", "--audience=k8s:old", "--issuer=" + server.URL}
	fake := &fakeKube{users: map[string][]string{"accessctl:old": legacy}, contexts: map[string]string{"old": "accessctl:old"}}
	withFakeKube(t, fake)

	if _, err := captureStdoutErr(t, func() error {
		return run([]string{"--profile", "work", "kubeconfig", "--issuer", server.URL})
	}); err != nil {
		t.Fatal(err)
	}
	for _, call := range fake.calls {
		if strings.Contains(call, "view") {
			t.Errorf("a named profile ran the legacy rename: %v", fake.calls)
		}
	}
	if _, kept := fake.users["accessctl:old"]; !kept {
		t.Error("a named profile renamed the default profile's legacy user")
	}

	if _, err := captureStdoutErr(t, func() error { return run([]string{"kubeconfig", "--issuer", server.URL}) }); err != nil {
		t.Fatal(err)
	}
	if _, still := fake.users["accessctl:old"]; still || fake.users["sluisctl:old"] == nil {
		t.Errorf("the default profile did not rename: %v", fake.users)
	}
}

// The command gets a private copy of the pair: 0600 files in a 0700 directory
// made for the run, removed when it ends, and unchanged by whatever replaces
// the cache's files meanwhile.
func TestPsqlIsGivenAPrivateCopyThatSurvivesAReMint(t *testing.T) {
	newFakeClient(t, "psql")
	testRunChild(t)
	bao := newFakeOpenBAO(t)
	issuer := newFakeIssuer(t)
	signedInHome(t, issuer)
	t.Setenv(envProfile, "")
	base := credentialBase(t, bao.URL, "staging", "db-client")

	var dir, certPath string
	child := runChildWait
	runChildWait = func(binary string, args, env []string) error {
		certPath = envValue(env, "PGSSLCERT")
		keyPath := envValue(env, "PGSSLKEY")
		dir = filepath.Dir(certPath)
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("the private directory: %v %v", info, err)
		}
		for _, p := range []string{certPath, keyPath} {
			if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", p, info, err)
			}
		}
		if certPath == base+".crt" || dir == filepath.Dir(base) {
			t.Errorf("the command was given the cache's own files: %s", certPath)
		}
		if string(fileBytes(t, certPath)) != string(fileBytes(t, base+".crt")) || string(fileBytes(t, keyPath)) != string(fileBytes(t, base+".key")) {
			t.Error("the private copy differs from the cache")
		}
		before := map[string]string{"crt": string(fileBytes(t, certPath)), "key": string(fileBytes(t, keyPath))}
		// Another run re-mints: the cache's files are replaced under it.
		_ = os.WriteFile(base+".crt", []byte("another run's certificate"), 0o600)
		_ = os.WriteFile(base+".key", []byte("another run's key"), 0o600)
		if string(fileBytes(t, certPath)) != before["crt"] || string(fileBytes(t, keyPath)) != before["key"] {
			t.Error("the private copy changed when the cache's files were replaced")
		}

		return child(binary, args, env)
	}
	t.Cleanup(func() { runChildWait = child })

	if _, err := captureStdoutErr(t, func() error {
		return run([]string{"psql", "--issuer", issuer, "--address", bao.URL, "-ns", "staging"})
	}); err != nil {
		t.Fatal(err)
	}
	if dir == "" {
		t.Fatal("the command was never run")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the private directory outlived the command: %v", err)
	}
}

// The identity record is read again after the pair: a record that no longer
// names the identity says the pair was replaced under the reader, and the read
// is a miss, not another person's certificate.
func TestCachedCertificateIsAMissWhenTheIdentityChangesDuringTheRead(t *testing.T) {
	newFakeClient(t, "psql")
	testRunChild(t)
	bao := newFakeOpenBAO(t)
	issuer := newFakeIssuer(t)
	signedInHome(t, issuer)
	t.Setenv(envProfile, "")
	if _, err := captureStdoutErr(t, func() error {
		return run([]string{"psql", "--issuer", issuer, "--address", bao.URL, "-ns", "staging"})
	}); err != nil {
		t.Fatal(err)
	}
	base := credentialBase(t, bao.URL, "staging", "db-client")
	const identity = "sub\x00x\x00ada"

	if err := writeLeafIdentity(base, identity, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := readCachedLeaf(base, theSubject, identity); !ok {
		t.Fatal("a certificate recorded for the identity was not read")
	}

	leafReadHook = func() { _ = writeLeafIdentity(base, "sub\x00x\x00bo", true) }
	t.Cleanup(func() { leafReadHook = func() {} })
	if _, ok := readCachedLeaf(base, theSubject, identity); ok {
		t.Error("a pair whose record changed during the read was used")
	}
	leafReadHook = func() { _ = writeLeafIdentity(base, "", false) }
	if err := writeLeafIdentity(base, identity, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := readCachedLeaf(base, theSubject, identity); ok {
		t.Error("a pair whose record was removed during the read was used")
	}
}

// A profile that came from $SLUISCTL_PROFILE is said on stderr, once, by the
// commands that serve a credential; stdout is byte for byte what the same run
// gives with --profile, and nothing is said when a flag chose the profile or
// for whoami and profiles.
func TestProfileFromTheEnvironmentIsSaidOnStderrOnly(t *testing.T) {
	profileHome(t)
	server, _ := profileServer(t)
	profileSignIn(t, "work", server.URL, "bo@example.com")
	const line = "sluisctl: using profile work (from SLUISCTL_PROFILE)\n"
	kubeToken := []string{"kube-token", "--audience", "k8s:prod", "--issuer", server.URL}

	var viaEnv, viaFlag, flagAfter string
	t.Setenv(envProfile, "work")
	errEnv := captureOSStderr(t, func() {
		out, err := captureStdoutErr(t, func() error { return run(kubeToken) })
		if err != nil {
			t.Fatal(err)
		}
		viaEnv = out
	})
	if errEnv != line {
		t.Errorf("stderr from the variable = %q, want exactly %q", errEnv, line)
	}
	if !strings.Contains(viaEnv, `"token"`) || strings.Contains(viaEnv, "using profile") {
		t.Errorf("stdout = %q", viaEnv)
	}
	var credential map[string]any
	if err := json.Unmarshal([]byte(viaEnv), &credential); err != nil {
		t.Errorf("stdout is not the plugin's JSON: %v", err)
	}

	for label, args := range map[string][]string{
		"before the command": append([]string{"--profile", "work"}, kubeToken...),
		"after the command":  append(append([]string{}, kubeToken...), "--profile", "work"),
	} {
		var out string
		said := captureOSStderr(t, func() {
			var err error
			if out, err = captureStdoutErr(t, func() error { return run(args) }); err != nil {
				t.Fatal(err)
			}
		})
		if said != "" {
			t.Errorf("--profile %s said %q on stderr", label, said)
		}
		if label == "before the command" {
			viaFlag = out
		} else {
			flagAfter = out
		}
	}
	if viaFlag != viaEnv || flagAfter != viaEnv {
		t.Errorf("stdout differs by how the profile was chosen:\nenv  %q\nflag %q\nflag %q", viaEnv, viaFlag, flagAfter)
	}

	for _, args := range [][]string{{"whoami", "--issuer", server.URL}, {"profiles"}, {"version"}, {"help"}} {
		if said := captureOSStderr(t, func() { _, _ = captureStdoutErr(t, func() error { return run(args) }) }); strings.Contains(said, "using profile") {
			t.Errorf("%v said %q", args, said)
		}
	}
	// The default profile, chosen by the variable, is not announced.
	t.Setenv(envProfile, "default")
	if said := captureOSStderr(t, func() { _, _ = captureStdoutErr(t, func() error { return run([]string{"profiles"}) }) }); said != "" {
		t.Errorf("default said %q", said)
	}
	// Every command that serves a credential is on the list; the quiet ones are not.
	serving := []string{"aws", "kube-token", "token", "github-token", "exchange", "cloudflare", "r2", "bao", "psql", "pg", "ssh",
		"kubeconfig", "aws-config", "setup"}
	for _, name := range serving {
		if !profileNoticeCommands[name] {
			t.Errorf("%s does not announce a profile from the variable", name)
		}
	}
	for _, name := range []string{"whoami", "profiles", "login", "version", "help", "render", "policy"} {
		if profileNoticeCommands[name] {
			t.Errorf("%s announces the profile", name)
		}
	}
}

// The child is run to the end and its exit code is passed on, with its output
// on the package's stdout.
func TestWaitChildProcessPassesTheExitCodeOn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	var code exitCodeError
	out := captureStdout(t, func() error {
		err := waitChildProcess(sh, []string{"-c", "echo $GREETING; exit 3"}, []string{"GREETING=hello"})
		if !errors.As(err, &code) {
			t.Errorf("err = %v, want an exit code", err)
		}
		return nil
	})
	if code.code != 3 || out != "hello\n" {
		t.Errorf("code %d, stdout %q, want 3 and hello", code.code, out)
	}
	if err = waitChildProcess(sh, []string{"-c", "exit 0"}, nil); err != nil {
		t.Errorf("a clean exit = %v", err)
	}
}
