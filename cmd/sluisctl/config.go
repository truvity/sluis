package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// Config is what `login` writes and every other command reads.
type Config struct {
	// Issuer PINS the issuer every command talks to when no --issuer is
	// given: set by hand (or by $SLUISCTL_ISSUER, which wins), never by
	// `login`. Releases before the ambiguity refusal had `login` write it,
	// so a config.yaml from then holds the last login here and counts as a
	// pin until that line is removed.
	Issuer string `yaml:"issuer,omitempty"`
	// LastIssuer is the issuer `login` signed in at most recently. It is a
	// convenience for `login` itself and the fallback when no session is
	// live; it is NOT a pin, and with two live sessions it decides nothing.
	LastIssuer string `yaml:"lastIssuer,omitempty"`
	// ClientID is the public client the flow runs as.
	ClientID string `yaml:"clientId"`
	// SSHKnownHosts is this laptop's own list of SSH host certificate
	// authorities to trust -- see ssh_known_hosts.go and
	// docs/reference/sluis/sluisctl.md#ssh-known-hosts. Nobody's estate names
	// ship in this binary; this list (or $SLUISCTL_SSH_KNOWN_HOSTS, read
	// the same way when this is empty) is the only thing that decides
	// what `sluisctl ssh known-hosts` ever writes.
	SSHKnownHosts []sshKnownHostsEntry `yaml:"sshKnownHosts,omitempty"`
	// Backup says where the backup and restore functions are, for
	// `sluisctl backup` and `sluisctl restore` (see backup.go). Addresses
	// only; those commands use the caller's AWS credentials.
	Backup BackupConfig `yaml:"backup,omitempty"`
	// Trust is the installation's private roots as `login` last saved them
	// (see trust_roots.go): the default CA bundle for OpenBAO and PostgreSQL.
	Trust TrustConfig `yaml:"trust,omitempty"`

	// ClientDefaulted is set when nothing named the client (no --client and
	// no clientId: in config.yaml), so ClientID is DefaultClientID or what the
	// session was minted for. Only then may `login` fall back to the legacy id.
	ClientDefaulted bool `yaml:"-"`
}

// Session is the cached login: the refresh token, and enough about the
// person to answer `whoami` without a round trip.
type Session struct {
	RefreshToken string `json:"refresh_token"`
	// Client is the client id the login ran as, kept when it was not named
	// by a flag or by config.yaml, so that a refresh uses the client the
	// refresh token belongs to.
	Client  string    `json:"client,omitempty"`
	Subject string    `json:"sub,omitempty"`
	Email   string    `json:"email,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
	// AccessToken is the issuer's own token from the last refresh, and
	// AccessExpires is when it stops being accepted. Kept so that the next
	// command can present it instead of SPENDING the refresh token for one
	// exactly like it -- see refresh() for why spending it needlessly ends
	// the session rather than merely costing a round trip.
	//
	// No new exposure: it lives in the file that already holds the refresh
	// token, under the same mode, and it is the weaker of the two -- short
	// lived, and it cannot mint its own successor.
	AccessToken   string    `json:"access_token,omitempty"`
	AccessExpires time.Time `json:"access_expires,omitempty"`
	// Issuer is the installation this session was minted at. The
	// filename is derived from the issuer for a human reading the
	// directory; THIS is what a read checks against, so a name that
	// collides fails closed as "not signed in" rather than opening a
	// session at the wrong estate.
	Issuer string `json:"issuer,omitempty"`
}

// configDir is where both live: <OS config dir>/sluisctl.
//
// Under the OS config directory rather than the home directory, so it
// sits beside every other tool's and is covered by whatever already
// backs that up or excludes it.
//
// The directory was called accessctl before the rename to sluis. The first
// call that finds the new directory without state while the old one has
// some copies it across; see migrateLegacyConfigDir.
func configDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the configuration directory: %w", err)
	}
	dir := filepath.Join(base, "sluisctl")
	legacyMigration.Do(func() {
		migrateLegacyConfigDir(filepath.Join(base, "accessctl"), dir, os.Stderr)
	})
	return dir, nil
}

// legacyMigratedMarker sits inside the migrated tree, so it lands with the
// rename. It records that a migration ran: a later sign-out that leaves the
// directory with only this file is not undone by copying the old state back.
// Deleting the whole <config>/sluisctl directory, marker included, re-runs the
// migration from the old directory.
const legacyMigratedMarker = ".migrated-from-accessctl"

// stagingPrefix names the private directories a migration builds in.
const stagingPrefix = ".sluisctl-migrate-"

var legacyMigration sync.Once

// migrateLegacyConfigDir copies the state in oldDir to newDir, once.
//
// It runs only when newDir holds nothing (absent or empty) and oldDir holds
// something. The copy is built in a private staging directory beside newDir
// and renamed into place, so no other process ever sees a half-built newDir,
// and a failed copy leaves nothing behind (the next run retries). A rename
// onto a non-empty newDir fails: another process won, and newDir is used as
// it is. Files are created 0600 and directories 0700. oldDir (which may be a
// symlink) is left as it is. Failure is not fatal: the tool starts without
// the old state, as a fresh laptop would, and says why on w.
func migrateLegacyConfigDir(oldDir, newDir string, w io.Writer) {
	if entries, err := os.ReadDir(newDir); err == nil && len(entries) > 0 {
		return
	}
	src, err := filepath.EvalSymlinks(oldDir)
	if err != nil {
		return
	}
	if entries, err := os.ReadDir(src); err != nil || len(entries) == 0 {
		return
	}
	fail := func(err error) {
		_, _ = fmt.Fprintf(w, "sluisctl: could not migrate %s to %s (will retry next run): %v\n", oldDir, newDir, err)
	}
	parent := filepath.Dir(newDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		fail(err)
		return
	}
	removeStaleStaging(parent, time.Hour)
	staging, err := os.MkdirTemp(parent, stagingPrefix+"*")
	if err != nil {
		fail(err)
		return
	}
	defer func() { _ = os.RemoveAll(staging) }() // a no-op once renamed away
	if err = os.Chmod(staging, 0o700); err != nil {
		fail(err)
		return
	}
	copied, err := copyTree(src, staging)
	if err != nil {
		fail(err)
		return
	}
	if copied == 0 {
		return
	}
	if err = os.WriteFile(filepath.Join(staging, legacyMigratedMarker), nil, 0o600); err != nil {
		fail(err)
		return
	}
	err = os.Rename(staging, newDir)
	if err != nil {
		if entries, rerr := os.ReadDir(newDir); rerr == nil {
			if len(entries) > 0 {
				return // another process won
			}
			// An empty newDir that rename refused: clear it and retry once.
			if rerr = os.Remove(newDir); rerr == nil {
				err = os.Rename(staging, newDir)
			}
		}
	}
	if err != nil {
		fail(err)
		return
	}
	_, _ = fmt.Fprintf(w, "sluisctl: copied its saved state from %s to %s (the old directory is left in place)\n", oldDir, newDir)
}

// removeStaleStaging deletes staging directories a crashed migration left in
// parent, once they are older than maxAge.
func removeStaleStaging(parent string, maxAge time.Duration) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), stagingPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > maxAge {
			_ = os.RemoveAll(filepath.Join(parent, e.Name()))
		}
	}
}

// copyTree copies the regular files and directories under src into the
// private directory dst and returns how many files it copied. Anything else
// (a symlink, a socket) is skipped. The first error stops the copy.
func copyTree(src, dst string) (int, error) {
	copied := 0
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.Mkdir(target, 0o700)
		case d.Type().IsRegular():
			if err := copyFile(path, target); err != nil {
				return err
			}
			copied++
		}
		return nil
	})
	return copied, err
}

// copyFile copies src to the new file dst (mode 0600, fsynced). The source is
// Lstat-ed, opened, and Fstat-ed: it must be a regular file and the same file
// both times, so a symlink swapped in after the walk is refused.
func copyFile(src, dst string) error {
	before, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	after, err := in.Stat()
	if err != nil {
		return err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return fmt.Errorf("%s changed while it was being copied", src)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func configPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// legacySessionPath is the single-issuer cache this tool kept until the
// sessions moved per issuer. Read once, so nobody signs in again.
func legacySessionPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "session.json"), nil
}

// sessionPath is where ONE installation's login is cached.
//
// One file per issuer, rather than one file holding them all. Two
// reasons, and the second is the load-bearing one:
//
//   - A laptop belongs to more than one estate. With a single
//     session.json, signing in at the second issuer silently replaced the
//     first one's refresh token. `--issuer` then selected the right
//     endpoint and handed it the WRONG token, which the issuer refuses as
//     invalid_grant -- a refusal that reads as expiry and is
//     not, and which sent more than one person to re-run a login that had
//     already worked.
//   - More than one process writes here, as saveSession's own note says:
//     every kubectl, every provider of a Pulumi stack. Were the sessions
//     in one file, two exec plugins for DIFFERENT estates would rewrite
//     the same file and one would lose its token. Separate files make
//     that impossible rather than unlikely.
func sessionPath(issuer string) (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "sessions", sessionFileName(issuer)+".json"), nil
}

// sessionFileName renders an issuer as a filename: readable where it can
// be, hashed where it cannot.
//
// The digest is of the FULL issuer, so two installations differing only
// in something the mapping flattens -- a scheme, a port, a path -- still
// get their own file. Correctness does not rest on it either way: the
// issuer inside the file is what a read checks.
func sessionFileName(issuer string) string {
	trimmed := strings.TrimSuffix(strings.TrimSpace(issuer), "/")

	bare := strings.TrimPrefix(strings.TrimPrefix(trimmed, "https://"), "http://")

	readable := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-':
			return r
		default:
			return '_'
		}
	}, strings.ToLower(bare))

	const readableMax = 64
	if len(readable) > readableMax {
		readable = readable[:readableMax]
	}

	sum := sha256.Sum256([]byte(trimmed))

	return readable + "-" + hex.EncodeToString(sum[:4])
}

// readConfigFile reads config.yaml as it is, with no issuer required and
// no flag applied -- the raw half of loadConfig, split out for a caller
// that wants a section of this file (sshKnownHosts.go's own list) without
// needing a signed-in issuer at all. A file that does not exist yet reads
// as an empty Config, exactly as a fresh `login` would leave it.
//
// For a named profile the installation's own state that login saves (the
// trust roots and the backup addresses) is read from the profile's own copy
// and laid over this file's: see scopedConfigPath.
func readConfigFile() (Config, error) {
	path, err := configPath()
	if err != nil {
		return Config{}, err
	}
	cfg, err := readConfigAt(path)
	if err != nil {
		return cfg, err
	}
	profile, err := activeProfile()
	if err != nil || profile == "" {
		return cfg, err
	}
	own, err := readScopedConfig()
	if err != nil {
		return cfg, err
	}
	if own.Trust.Issuer != "" || own.Trust.File != "" || len(own.Trust.Roots) > 0 {
		cfg.Trust = own.Trust
	}
	cfg.Backup.Endpoint = firstNonEmpty(own.Backup.Endpoint, cfg.Backup.Endpoint)
	cfg.Backup.RestoreEndpoint = firstNonEmpty(own.Backup.RestoreEndpoint, cfg.Backup.RestoreEndpoint)
	cfg.Backup.Function = firstNonEmpty(own.Backup.Function, cfg.Backup.Function)
	cfg.Backup.RestoreFunction = firstNonEmpty(own.Backup.RestoreFunction, cfg.Backup.RestoreFunction)
	cfg.Backup.Instance = firstNonEmpty(own.Backup.Instance, cfg.Backup.Instance)
	cfg.Backup.Region = firstNonEmpty(own.Backup.Region, cfg.Backup.Region)

	return cfg, nil
}

// readConfigAt reads one config file as it is; a file that is not there is an
// empty Config.
func readConfigAt(path string) (Config, error) {
	cfg := Config{}
	raw, err := os.ReadFile(path) //nolint:gosec // a path this tool owns
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return cfg, fmt.Errorf("read %s: %w", path, err)
	default:
		if err = yaml.Unmarshal(raw, &cfg); err != nil {
			return cfg, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	return cfg, nil
}

// scopedConfigPath is the config file that login's own saves go to: config.yaml
// for the default profile, and <profile dir>/config.yaml for a named one. A
// named profile's file holds the installation state login saves (trust: and
// backup:) and nothing else, so signing in under a profile never rewrites, or
// clears, what the default profile uses.
func scopedConfigPath() (string, error) {
	profile, err := activeProfile()
	if err != nil {
		return "", err
	}
	if profile == "" {
		return configPath()
	}
	dir, err := stateDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "config.yaml"), nil
}

// readScopedConfig reads that file as it is, with no overlay.
func readScopedConfig() (Config, error) {
	path, err := scopedConfigPath()
	if err != nil {
		return Config{}, err
	}

	return readConfigAt(path)
}

// saveScopedConfig writes it back: whole for the default profile, as it
// always was, and atomically for a profile's.
func saveScopedConfig(cfg Config) error {
	profile, err := activeProfile()
	if err != nil {
		return err
	}
	if profile == "" {
		return saveConfig(cfg)
	}
	path, err := scopedConfigPath()
	if err != nil {
		return err
	}
	body, err := yaml.Marshal(Config{Trust: cfg.Trust, Backup: cfg.Backup})
	if err != nil {
		return fmt.Errorf("render the configuration: %w", err)
	}

	return writeFileAtomic(path, body, 0o600)
}

// envIssuer pins the issuer for one shell or one credential_process, like
// the issuer: key of config.yaml but ahead of it.
const envIssuer = "SLUISCTL_ISSUER"

// loadConfig reads the configuration and chooses the issuer, for every
// command that needs one but `login`.
//
// The issuer is, in order: --issuer, $SLUISCTL_ISSUER, the `issuer:` key of
// config.yaml (these three are "pinned"), else the one issuer with a live
// session. With more than one live session and nothing pinned it refuses,
// because silently using the most recent login gave a user signed in at two
// estates the wrong one, with an error that read as an expiry. With no live
// session it falls back to the last login, which then reports "not signed in".
func loadConfig(issuer, clientID string) (Config, error) {
	return resolveConfig(issuer, clientID, false)
}

// loadLoginConfig is loadConfig for `login`: with nothing pinned it
// signs in again at the last login, however many sessions are live.
func loadLoginConfig(issuer, clientID string) (Config, error) {
	return resolveConfig(issuer, clientID, true)
}

func resolveConfig(issuer, clientID string, forLogin bool) (Config, error) {
	cfg, err := readConfigFile()
	if err != nil {
		return cfg, err
	}

	pinned := strings.TrimSpace(issuer)
	if pinned == "" {
		pinned = strings.TrimSpace(os.Getenv(envIssuer))
	}
	if pinned == "" {
		pinned = strings.TrimSpace(cfg.Issuer)
	}
	named := strings.TrimSpace(clientID) != ""
	if clientID = strings.TrimSpace(clientID); clientID != "" {
		cfg.ClientID = clientID
	}

	// The issuer the active profile last signed in at. The default profile's
	// is in config.yaml; a named profile keeps its own, so signing in there
	// never moves where the default profile's `login` goes. A named profile
	// with none yet falls back to the installation's, which is only an address.
	profile, err := activeProfile()
	if err != nil {
		return cfg, err
	}
	last := cfg.LastIssuer
	if profile != "" {
		if own := readProfileLastIssuer(); own != "" {
			last = own
		}
	}

	switch {
	case pinned != "":
		cfg.Issuer = pinned
	case forLogin:
		cfg.Issuer = last
	default:
		live := liveSessionIssuers()
		switch len(live) {
		case 0:
			cfg.Issuer = last
			if profile != "" && last == "" {
				return cfg, notSignedIn()
			}
		case 1:
			cfg.Issuer = live[0]
		default:
			return cfg, badUsage("more than one issuer has a live session (%s) and none is chosen: "+
				"pass --issuer <url>, set $%s, or pin one with `issuer: <url>` in %s",
				strings.Join(live, ", "), envIssuer, configFileHint())
		}
	}
	cfg.Issuer = strings.TrimSuffix(strings.TrimSpace(cfg.Issuer), "/")

	if cfg.Issuer == "" {
		return cfg, badUsage("no issuer: pass --issuer, set $%s, or run `sluisctl login --issuer ...` once", envIssuer)
	}
	if err = checkIssuerURL(cfg.Issuer); err != nil {
		return cfg, err
	}
	// A named profile does not write the client to config.yaml (see login), so
	// the client it signed in as is the one its session recorded, and that
	// outranks the installation's.
	if profile != "" && !named && !forLogin {
		if held, loadErr := loadSession(cfg.Issuer); loadErr == nil && held.Client != "" {
			cfg.ClientID = held.Client
		}
	}
	if cfg.ClientID == "" {
		cfg.ClientID, cfg.ClientDefaulted = DefaultClientID, true
		// A login that fell back to the legacy id recorded it in its
		// session: refreshing and exchanging must use the client the
		// refresh token belongs to.
		if !forLogin {
			if held, loadErr := loadSession(cfg.Issuer); loadErr == nil && held.Client != "" {
				cfg.ClientID = held.Client
			}
		}
	}
	return cfg, nil
}

// checkIssuerURL refuses an issuer that is not an https URL, except one on the
// loopback interface (a development issuer).
//
// Everything sluisctl does with an issuer rides on its address: the sign-in
// opens it in a browser, the code and the refresh token go to its /token, and
// every credential it hands out was asked of it. Over http:// all of that is
// readable and rewritable by whoever is on the path, and a refresh token is
// good for as long as the session.
func checkIssuerURL(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return badUsage("the issuer %q is not a URL: want https://<host>", issuer)
	}
	if u.User != nil {
		return badUsage("the issuer URL carries credentials; leave them out")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
		return badUsage("the issuer %s is http://, which sends the sign-in and the tokens in the clear; use https:// "+
			"(http:// is accepted only for localhost, 127.0.0.1 and ::1)", issuer)
	}
	return badUsage("the issuer %q is not an https URL", issuer)
}

// isLoopbackHost reports whether host is the loopback interface by name or address.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func configFileHint() string {
	if path, err := configPath(); err == nil {
		return path
	}
	return "the sluisctl config.yaml"
}

// liveSessionIssuers lists, sorted, the issuers that hold a session file
// which could still be used: it parses, carries a refresh token and names
// its issuer, and does not say it has expired (Expires is zero when the
// issuer gave no end, which is the usual case). The single-issuer
// session.json of old releases names no issuer and is not counted. Only the
// active profile's sessions are looked at.
func liveSessionIssuers() []string {
	dir, err := stateDir()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	sessions := liveSessionsIn(dir)
	for i := range sessions {
		if issuer := sessions[i].Issuer; !seen[issuer] {
			seen[issuer] = true
			out = append(out, issuer)
		}
	}
	sort.Strings(out)
	return out
}

// DefaultClientID is what a laptop signs in as when nothing says
// otherwise. It has to be declared in the policy with a loopback
// redirect; the reference names the same string.
const DefaultClientID = "sluisctl"

// LegacyClientID is the default before the rename (ADR 0035). `login` falls
// back to it once, when the issuer does not know DefaultClientID, until the
// estates have retired it.
const LegacyClientID = "accessctl"

// saveConfig writes what login learned.
func saveConfig(cfg Config) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	body, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("render the configuration: %w", err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err = os.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// loadSession reads the cached login.
func loadSession(issuer string) (Session, error) {
	issuer = strings.TrimSuffix(strings.TrimSpace(issuer), "/")

	path, err := sessionPath(issuer)
	if err != nil {
		return Session{}, err
	}

	session, err := readSession(path)
	if errors.Is(err, os.ErrNotExist) {
		// Nothing for this issuer yet. It may still be the one the
		// single-file cache held, from before sessions moved per
		// issuer.
		return adoptLegacySession(issuer)
	}

	if err != nil {
		return Session{}, err
	}

	// The file says which installation it belongs to, and that is what
	// decides -- not the name it was found under. A session from the
	// wrong estate is the failure this whole split exists to prevent,
	// and presenting it earns invalid_grant from the
	// issuer, which reads as expiry and sends people to re-run a login
	// that already worked.
	if session.Issuer != "" && session.Issuer != issuer {
		return Session{}, notSignedIn()
	}

	return session, nil
}

// readSession reads one session file. A cache that cannot be parsed is a
// cache to replace, not an error to stop at: signing in again fixes it
// and nothing is lost.
func readSession(path string) (Session, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // a path this tool owns
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Session{}, err
		}

		return Session{}, fmt.Errorf("read %s: %w", path, err)
	}

	var session Session
	if err = json.Unmarshal(raw, &session); err != nil {
		return Session{}, notSignedIn()
	}

	if session.RefreshToken == "" {
		return Session{}, notSignedIn()
	}

	return session, nil
}

// adoptLegacySession hands the old single-issuer cache to whoever asks
// for it first, so an upgrade costs nobody a login.
//
// It carries NO issuer of its own -- that is the defect being repaired --
// so there is no way to tell which installation it belongs to. Adopting
// it for the asker is therefore a guess, and a safe one: if the guess is
// wrong the issuer refuses the token exactly as it does today, and one
// `sluisctl login` replaces it with a file that says what it is.
//
// Deliberately NOT deleted or rewritten here. A read is a read, and more
// than one process reaches this line at once; the legacy file goes when
// the next login writes a proper one.
func adoptLegacySession(issuer string) (Session, error) {
	// The old single-file cache belongs to the default profile alone: a named
	// profile never inherits a sign-in it did not make.
	profile, err := activeProfile()
	if err != nil {
		return Session{}, err
	}
	if profile != "" {
		return Session{}, notSignedIn()
	}
	path, err := legacySessionPath()
	if err != nil {
		return Session{}, err
	}

	session, err := readSession(path)
	if errors.Is(err, os.ErrNotExist) {
		return Session{}, notSignedIn()
	}

	if err != nil {
		return Session{}, err
	}

	session.Issuer = issuer

	return session, nil
}

// saveSession writes the cached login, readable only by this account.
//
// A file rather than the OS keyring, and deliberately: the keyring means
// a platform-specific dependency on every laptop and a prompt in the
// middle of a `kubectl` call on some of them. A refresh token in a
// 0600 file beside the configuration is the same secret the browser
// already keeps in a cookie jar, and `login` replaces it in one command
// if it leaks.
func saveSession(issuer string, session Session) error {
	issuer = strings.TrimSuffix(strings.TrimSpace(issuer), "/")
	session.Issuer = issuer

	path, err := sessionPath(issuer)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	body, err := json.Marshal(session)
	if err != nil {
		return fmt.Errorf("render the session: %w", err)
	}

	// Written to a temporary file and renamed. A session half-written is a
	// session lost -- the refresh token is the only copy -- and more than
	// one process reaches this line: every kubectl, every provider of a
	// Pulumi stack. A truncated file would read as "not signed in", which
	// names neither the writer nor the moment.
	tmp, err := os.CreateTemp(dir, ".session-*.tmp")
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	if err = tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("restrict %s: %w", tmp.Name(), err)
	}
	if _, err = tmp.Write(body); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}
