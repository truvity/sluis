package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// A profile is one sign-in state under one operating-system account.
//
// Everything sluisctl keeps per identity (the sessions, and every credential
// cache that is keyed by who is signed in) lives under one directory, and the
// directory is chosen by the profile. The default profile is the directory
// sluisctl has always used, so nothing moves for anybody who never names one.
// A named profile is a directory of its own under <config>/sluisctl/profiles,
// so several people, or one person in several roles, can be signed in at once
// on a workstation account that several processes share.
//
// What is NOT per profile is what belongs to the installation rather than the
// person: config.yaml (the issuer pin, the client id, the trust roots, the
// known-hosts list, the backup addresses) and the trust bundle beside it.
// See docs/reference/sluis/sluisctl.md#profiles.

const (
	// envProfile selects the profile for one shell or one credential_process;
	// --profile wins over it.
	envProfile = "SLUISCTL_PROFILE"
	// defaultProfileName is the spelling of the default profile. It is reserved:
	// it never names a directory under profiles/.
	defaultProfileName = "default"
	// profilesDirName is where the named profiles live, beside config.yaml.
	profilesDirName = "profiles"
	// lastIssuerFile is where a named profile remembers the issuer it last
	// signed in at (the default profile keeps that in config.yaml).
	lastIssuerFile = "last-issuer"
)

// profileName is the rule for a profile's name: lower-case letters, digits and
// hyphens, one to thirty-two of them, not starting with a hyphen. It is a
// directory name, a suffix in generated configuration and an argument of a
// command line, and each of those has characters it would mangle.
var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// profileFlagValue is the profile chosen on the command line, nil when none
// was. The flag wins over $SLUISCTL_PROFILE even when it names the default:
// `--profile default` is how a shell with the variable set asks for the
// default profile once. An empty flag value is refused; an empty or unset
// variable is the default profile.
var profileFlagValue *string

// checkProfile validates a spelling and returns the profile it names: empty
// for the default profile, else the name.
func checkProfile(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || name == defaultProfileName {
		return "", nil
	}
	if !profileName.MatchString(name) {
		return "", badUsage("the profile name %q is not valid: use 1 to 32 characters from a-z, 0-9 and -, "+
			"not starting with -", raw)
	}

	return name, nil
}

// activeProfile is the profile this process runs under: empty for the default
// profile. --profile, then $SLUISCTL_PROFILE, then the default.
func activeProfile() (string, error) {
	if profileFlagValue != nil {
		return checkProfile(*profileFlagValue)
	}

	name, err := checkProfile(os.Getenv(envProfile))
	if err != nil {
		return "", fmt.Errorf("$%s: %w", envProfile, err)
	}

	return name, nil
}

// profileOrDefault is the active profile for a message, empty for the default
// and when the setting is unusable (the path functions say why).
func profileOrDefault() string {
	name, _ := activeProfile()

	return name
}

// profileFlag is the --profile flag of a command, as a flag.Value that takes
// effect the moment it is parsed: every command reads the profile through
// activeProfile, so no command needs a line of its own after Parse.
type profileFlag struct{}

func (profileFlag) String() string { return "" }

func (profileFlag) Set(value string) error {
	// An empty value is a mistake, not the default: a generated command line
	// that lost its name (--profile "") would otherwise run as the default
	// person. `--profile default` says the default profile on purpose.
	if strings.TrimSpace(value) == "" {
		return badUsage("--profile needs a profile name; use --profile %s for the default profile", defaultProfileName)
	}
	if _, err := checkProfile(value); err != nil {
		return err
	}
	profileFlagValue = &value

	return nil
}

// addProfileFlag gives a command the --profile flag.
func addProfileFlag(flags *flag.FlagSet) {
	flags.Var(profileFlag{}, "profile", "the profile to use: a separate sign-in under this account (default: $"+
		envProfile+", else the default profile)")
}

// leadingProfile reads the global form, `sluisctl --profile <name> <command>`,
// off the front of the arguments and returns what is left. It is the only form
// that reaches `backup` and `restore`, whose own --profile is the AWS profile.
func leadingProfile(args []string) ([]string, error) {
	for len(args) > 0 {
		var value string
		switch arg := args[0]; {
		case arg == "--profile" || arg == "-profile":
			if len(args) < 2 {
				return nil, badUsage("--profile needs a profile name")
			}
			value, args = args[1], args[2:]
		case strings.HasPrefix(arg, "--profile="), strings.HasPrefix(arg, "-profile="):
			_, value, _ = strings.Cut(arg, "=")
			args = args[1:]
		default:
			return args, nil
		}
		if err := (profileFlag{}).Set(value); err != nil {
			return nil, err
		}
	}

	return args, nil
}

// profileSuffix is what a generated name carries so that a named profile's
// contexts and AWS profiles do not collide with the default profile's:
// empty for the default profile, else "+<name>". The plus cannot occur in a
// profile name, so the suffix is never ambiguous.
func profileSuffix(profile string) string {
	if profile == "" {
		return ""
	}

	return "+" + profile
}

// stateDir is where this profile's per-identity state lives: the sessions and
// every credential cache. For the default profile it is configDir, so every
// path is the one it always was; a named profile is <configDir>/profiles/<name>.
func stateDir() (string, error) {
	root, err := configDir()
	if err != nil {
		return "", err
	}
	name, err := activeProfile()
	if err != nil {
		return "", err
	}
	if name == "" {
		return root, nil
	}
	noticeProfileFromEnvironment(name)

	return filepath.Join(root, profilesDirName, name), nil
}

// notSignedInProfile is errNotSignedIn for a named profile. It is the same
// failure (errors.Is says so, and the exit code is the same) but it names the
// profile and the command that fixes it, since "run `sluisctl login`" would
// sign in the default profile.
type notSignedInProfile struct{ profile string }

func (e notSignedInProfile) Error() string {
	return fmt.Sprintf("not signed in (profile %s) — run `sluisctl login --profile %s`", e.profile, e.profile)
}

func (notSignedInProfile) Is(target error) bool { return target == errNotSignedIn }

// notSignedIn is the error for "no usable sign-in", in the active profile.
func notSignedIn() error {
	if name := profileOrDefault(); name != "" {
		return notSignedInProfile{profile: name}
	}

	return errNotSignedIn
}

// readProfileLastIssuer is the issuer a named profile last signed in at.
// The default profile keeps this in config.yaml (Config.LastIssuer); a named
// profile keeps its own, so a sign-in there never changes where the default
// profile's `login` goes, and the other way round.
func readProfileLastIssuer() string {
	dir, err := stateDir()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, lastIssuerFile)) //nolint:gosec // a path this tool owns
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(raw))
}

func saveProfileLastIssuer(issuer string) error {
	dir, err := stateDir()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	return writeFileAtomic(filepath.Join(dir, lastIssuerFile), []byte(issuer+"\n"), 0o600)
}

// writeFileAtomic replaces path with body in one rename, so a reader (every
// kubectl and credential process of the account) sees the old file or the new
// one, never a half-written one. The directory is created 0700.
func writeFileAtomic(path string, body []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".write-*.tmp")
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err = tmp.Chmod(mode); err != nil {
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

// profilesCommand lists the profiles that exist and who is signed in under
// each, from the session files alone: no network, no refresh.
func profilesCommand(args []string) error {
	flags := flag.NewFlagSet("profiles", flag.ContinueOnError)
	if err := flags.Parse(args); err != nil {
		return usageError{err}
	}
	if flags.NArg() > 0 {
		return badUsage("unexpected %q: profiles takes no arguments", flags.Arg(0))
	}
	root, err := configDir()
	if err != nil {
		return err
	}
	active, err := activeProfile()
	if err != nil {
		return err
	}

	names := []string{""}
	entries, err := os.ReadDir(filepath.Join(root, profilesDirName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the profiles: %w", err)
	}
	for _, entry := range entries {
		if _, checked := checkProfile(entry.Name()); entry.IsDir() && checked == nil && entry.Name() != defaultProfileName {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names[1:])

	for _, name := range names {
		dir := root
		label := defaultProfileName
		if name != "" {
			dir, label = filepath.Join(root, profilesDirName, name), name
		}
		marker := " "
		if name == active {
			marker = "*"
		}
		sessions := liveSessionsIn(dir)
		if len(sessions) == 0 {
			_, _ = fmt.Fprintf(stdout, "%s %-34s not signed in\n", marker, label)
			continue
		}
		for i := range sessions {
			shown := ""
			if i == 0 {
				shown = label
			} else {
				marker = " "
			}
			_, _ = fmt.Fprintf(stdout, "%s %-34s %s  %s\n", marker, shown, sessions[i].Issuer, personName(sessions[i]))
		}
	}

	return nil
}

// liveSessionsIn is the sessions of one profile directory that could still be
// used, sorted by issuer: liveSessionIssuers, with the person kept.
func liveSessionsIn(dir string) []Session {
	entries, err := os.ReadDir(filepath.Join(dir, "sessions"))
	if err != nil {
		return nil
	}
	var out []Session
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		session, err := readSession(filepath.Join(dir, "sessions", e.Name()))
		if err != nil || session.Issuer == "" {
			continue
		}
		if !session.Expires.IsZero() && !session.Expires.After(time.Now()) {
			continue
		}
		out = append(out, session)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Issuer < out[j].Issuer })

	return out
}

// profileNoticeCommands are the commands that mint, serve or write something
// from a sign-in: for these, a profile that came from $SLUISCTL_PROFILE is said
// on stderr, once, because a variable exported in a shell silently changes
// whose credential every one of them answers with. whoami, profiles, login,
// help and the commands that touch no sign-in are left out.
var profileNoticeCommands = map[string]bool{
	"aws": true, "kube-token": true, "token": true, "github-token": true, "exchange": true,
	"cloudflare": true, "r2": true, "bao": true, "psql": true, "pg": true, "ssh": true,
	"kubeconfig": true, "aws-config": true, "setup": true,
	"clients": true, "backup": true, "restore": true,
}

// profileNoticeWanted is set by run for one of those commands, and cleared
// once the line is written.
var profileNoticeWanted bool

// noticeProfileFromEnvironment writes the line when the profile in use came
// from the environment and not from a --profile flag. Stderr only: stdout
// carries the credential_process JSON, the exec-plugin JSON and env output.
func noticeProfileFromEnvironment(name string) {
	if !profileNoticeWanted || profileFlagValue != nil {
		return
	}
	profileNoticeWanted = false
	_, _ = fmt.Fprintf(os.Stderr, "sluisctl: using profile %s (from %s)\n", name, envProfile)
}
