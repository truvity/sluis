package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// pg authenticates to OpenBAO, mints (or reuses) a Postgres client
// certificate, and runs an arbitrary command with libpq's own
// environment variables pointed at it.
//
// It shares its whole authentication step with `sluisctl bao`
// (bao.go's openBAOLogin): the sign-in (or a job's own identity)
// exchanged for the OpenBAO audience, then logged in on the JWT mount --
// in the SAME namespace the certificate is signed in by default, or at a
// parent of it when `--login-ns`/`$SLUISCTL_BAO_LOGIN_NAMESPACE` says so
// (login_namespace.go). What is different from `bao` is what happens
// after the login -- a `pki/sign/<role>` call rather than a passthrough,
// and the certificate is handed to the command as environment variables
// rather than the login token itself.
func pg(args []string) error {
	request, command, err := parsePgFlags("pg", args)
	if err != nil {
		return err
	}
	if len(command) == 0 {
		return badUsage("no command: `sluisctl pg [flags] -- <command> [args…]`, e.g. `sluisctl pg -- psql`")
	}
	return runPg(request, command)
}

// psql is `pg -- psql [psql args…]`: a shorthand for the one command
// this exists for. psql's own arguments pass through unchanged; a
// `service=<name>` from a libpq service file, or plain `-h`/`-d`, both
// work exactly as they do run directly.
func psql(args []string) error {
	request, psqlArgs, err := parsePgFlags("psql", args)
	if err != nil {
		return err
	}
	return runPg(request, append([]string{"psql"}, psqlArgs...))
}

// pgRequest is sluisctl's own half of the command line for `pg` and
// `psql` alike -- everything before `--` (or before the first argument
// that is not one of sluisctl's own flags, exactly as bao.go's own
// separation rule works, since psql's own arguments usually start with
// a flag and need the explicit `--` to avoid being read as sluisctl's).
type pgRequest struct {
	issuer   string
	clientID string
	audience string

	address string
	caCert  string
	roots   *x509.CertPool
	// caSaved is whether caCert is the copy `login` saved, not one the
	// caller named.
	caSaved bool

	// serverRoots is the PEM bundle the client trusts for the DATABASE
	// SERVER's certificate (PGSSLROOTCERT, when the caller set none):
	// --server-roots, else $SLUISCTL_PG_ROOTS, else the OpenBAO CA file
	// (which is, when nothing named one, the trust roots `login` saved)
	// above. An installation's private trust bundle holds every root its
	// servers chain to, the next generation's included, while the chain
	// returned with the client certificate holds only the client's own.
	serverRoots string

	// ns is the OpenBAO namespace the PKI mount lives in, and where the
	// certificate is SIGNED -- the flag is spelled short, mirroring bao's
	// own `-namespace`.
	ns string
	// loginNS is where the JWT LOGIN happens: --login-ns, else
	// $SLUISCTL_BAO_LOGIN_NAMESPACE, else ns itself (today's behaviour,
	// unchanged when neither is set) -- see resolveLoginNamespace. It is
	// always ns itself or an ancestor of it (checkNamespaceLogin refuses
	// anything else before any exchange is made), because a token minted
	// at loginNS is only valid there and in its children, and the sign
	// call is still made in ns.
	loginNS    string
	role       string
	mount      string
	commonName string
}

// parsePgFlags reads sluisctl's own flags for `pg`/`psql` and returns
// everything after them (or after a literal `--`) unparsed, for the
// command to make of what it will -- go's own flag.FlagSet.Parse stops
// at the first argument it does not recognise as one of ITS flags, and
// specially stops (and is consumed) at a literal `--`, which is the
// separator to use whenever the command's own first argument is itself
// a flag (`sluisctl psql -ns=dev -- -h db.example -d orders`); a bare
// positional argument (a database name, `service=name`) needs no `--`.
func parsePgFlags(name string, args []string) (pgRequest, []string, error) {
	var request pgRequest
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	addProfileFlag(flags)
	flags.StringVar(&request.issuer, "issuer", "", "the issuer, when not configured")
	flags.StringVar(&request.clientID, "client", "", "the client to present")
	flags.StringVar(&request.audience, "audience", openbaoAudience, "the exchange client OpenBAO accepts")
	flags.StringVar(&request.address, "address", "",
		"the OpenBAO API, e.g. https://openbao.example:8200 (default: $"+envOpenBAOAddress+", then $"+envVaultAddress+")")
	flags.StringVar(&request.caCert, "ca-cert", "",
		"a PEM bundle to trust for the OpenBAO connection, added to the system's roots "+
			"(default: $"+envOpenBAOCACert+", then $"+envVaultCACert+", then the trust roots login saved)")
	flags.StringVar(&request.serverRoots, "server-roots", "",
		"a PEM bundle psql trusts for the database server's certificate, when PGSSLROOTCERT is not set "+
			"(default: $"+envPgServerRoots+", then the --ca-cert file)")
	flags.StringVar(&request.ns, "ns", "",
		"the OpenBAO namespace the PKI mount lives in (default: $"+envOpenBAONamespace+", then $"+envVaultNamespace+")")
	var loginNS string
	flags.StringVar(&loginNS, "login-ns", "",
		"the OpenBAO namespace to log in at, when it differs from -ns -- must be -ns or a parent of it "+
			"(default: -ns; then $"+envBaoLoginNamespace+")")
	flags.StringVar(&request.role, "role", defaultDBRole, "the OpenBAO PKI role to sign with")
	flags.StringVar(&request.mount, "mount", pkiMount, "the OpenBAO PKI mount")
	flags.StringVar(&request.commonName, "common-name", "", "the common name to ask for (default: the signed-in identity)")

	if err := flags.Parse(args); err != nil {
		return pgRequest{}, nil, usageError{err}
	}
	rest := flags.Args()

	if request.address = strings.TrimSpace(request.address); request.address == "" {
		request.address = firstEnv(envOpenBAOAddress, envVaultAddress)
	}
	if request.address == "" {
		return pgRequest{}, nil, badUsage("no OpenBAO address: pass --address https://openbao.example:8200, "+
			"or export %s=https://openbao.example:8200 (%s is read too)", envOpenBAOAddress, envVaultAddress)
	}
	request.address = strings.TrimSuffix(request.address, "/")

	// --ca-cert, $BAO_CACERT, $VAULT_CACERT, then the trust roots `login`
	// saved (trust_roots.go); with none, the system's roots alone.
	request.caCert, request.caSaved = openbaoCACert(request.caCert, trustIssuerInUse(request.issuer))
	if request.caCert != "" {
		roots, err := openbaoRoots(request.caCert)
		if err != nil {
			return pgRequest{}, nil, err
		}
		request.roots = roots
	}
	if request.serverRoots = strings.TrimSpace(request.serverRoots); request.serverRoots == "" {
		request.serverRoots = firstEnv(envPgServerRoots)
	}
	if request.serverRoots == "" {
		request.serverRoots = request.caCert
	}
	if request.serverRoots != "" {
		if _, err := os.Stat(request.serverRoots); err != nil {
			return pgRequest{}, nil, badUsage("the server roots %s cannot be read: %v", request.serverRoots, err)
		}
	}

	if request.ns = strings.TrimSpace(request.ns); request.ns == "" {
		request.ns = firstEnv(envOpenBAONamespace, envVaultNamespace)
	}
	if strings.TrimSpace(request.audience) == "" {
		return pgRequest{}, nil,
			badUsage("--audience cannot be empty: a token for nothing in particular is what an audience prevents")
	}

	request.loginNS = resolveLoginNamespace(loginNS, request.ns)
	if err := checkNamespaceLogin(request.loginNS, request.ns); err != nil {
		return pgRequest{}, nil, err
	}

	return request, rest, nil
}

// defaultDBRole is the OpenBAO PKI role `pg`/`psql` signs with when
// `--role` does not say otherwise -- the same name `sluisctl credential
// db` always used.
const defaultDBRole = "db-client"

// envPgServerRoots names the bundle `sluisctl pg`/`psql` trust for the
// database server's certificate when --server-roots is not given.
const envPgServerRoots = "SLUISCTL_PG_ROOTS"

// runPg mints (or reuses) the certificate and hands the command to
// runChild, which takes over this process the same way `sluisctl bao`
// does.
func runPg(request pgRequest, command []string) error {
	// A run that was killed outright leaves its private copy behind; clear
	// the old ones (see sweepStalePrivateCopies) before making this run's own.
	sweepStalePrivateCopies(os.TempDir(), time.Now(), privateCopyMaxAge)

	binary, err := exec.LookPath(command[0])
	if err != nil {
		return fmt.Errorf("%w: no `%s` on PATH", errUnreachable, command[0])
	}

	cfg, err := loadConfig(request.issuer, request.clientID)
	if err != nil {
		return err
	}

	dir, err := credentialDir(request.address, request.ns, request.role)
	if err != nil {
		return err
	}
	base := filepath.Join(dir, "client")

	issued, err := postgresCertificate(context.Background(), cfg, request, base)
	if err != nil {
		return err
	}

	// The command is handed a copy of the pair that is its own: a re-mint by
	// another run, or a `login` as someone else, replaces the cache files
	// while a long psql session is still going, and libpq reads its
	// certificate and key from disk when it connects (again on a reconnect).
	// The copy is in a private directory and goes when the command ends, which
	// is why this command is a child and not an exec (see runChildWait). It is
	// made only now, once the certificate is in hand, so the time it can be left
	// behind by a kill is as short as it can be.
	private, cleanup, err := privateLeaf(issued)
	if err != nil {
		return err
	}
	defer cleanup()

	return runChildWait(binary, command[1:], pgChildEnv(private, issued.Parsed.Subject.CommonName, issued.Authority != "", request.serverRoots))
}

// privateLeaf writes this run's own copy of the pair, as its files have the
// bytes the cache holds: 0600 files in a 0700 directory made for the run.
// cleanup removes it.
func privateLeaf(issued leaf) (base string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", privateCopyPrefix)
	if err != nil {
		return "", nil, fmt.Errorf("create a private directory for the certificate: %w", err)
	}
	// The lock says the directory is in use for as long as this process lives,
	// however long a session is suspended; the sweep of a later run honours it.
	unlock := lockPrivateCopy(dir)
	cleanup = func() { _ = os.RemoveAll(dir); unlock() }
	base = filepath.Join(dir, "client")
	if err = os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("restrict %s: %w", dir, err)
	}
	files := map[string]string{base + ".crt": issued.Certificate, base + ".key": issued.Key}
	if issued.Authority != "" {
		files[base+"-ca.crt"] = issued.Authority
	}
	for path, body := range files {
		if err = writeSecret(path, []byte(body)); err != nil {
			cleanup()
			return "", nil, err
		}
	}

	return base, cleanup, nil
}

// runChildWait runs the command as a child and waits for it, where runChild
// replaces this process. A variable for the same reason runChild is: a test
// stands in for it.
var runChildWait = waitChildProcess

// certReuseMargin is how much life a cached Postgres client certificate
// must still have to be reused rather than re-minted.
//
// Five minutes -- the same margin the AWS credential cache already uses
// (aws_cache.go's awsCacheMargin), reused rather than redeclared, and
// chosen for the same reason: a certificate is handed to a connection
// that is about to authenticate with it and possibly keep using it for a
// while (an interactive `psql` session, a long-running command), so the
// margin has to be wide enough that it is not moments from expiring when
// the connection is made, not just wide enough for one round trip the
// way the OpenBAO login token's own margin (bao_cache.go's
// baoTokenMargin) only needs to be.
const certReuseMargin = awsCacheMargin

// postgresCertificate returns a client certificate (as the leaf it is: the
// Certificate, Key and Authority are exactly the bytes of the cache files) for request.role in
// request.ns, at base, reusing one already on disk while it has enough
// life left AND was minted for the SAME common name, minting a fresh
// one under a lock otherwise.
//
// The name is resolved BEFORE the cache is ever read, and a cached leaf
// is only reused when its own `Parsed.Subject.CommonName` still equals
// it: the cache is keyed by path (namespace and role), not by identity,
// so without this check `--common-name other`, or simply signing in as
// someone else against the same `-ns`/`-role`, would silently reuse the
// previous identity's certificate.
func postgresCertificate(ctx context.Context, cfg Config, request pgRequest, base string) (leaf, error) {
	// Resolved BEFORE the cache is read, but a name this cheap to find
	// locally (no network) not existing yet is not, on its own, reason
	// to refuse before login is even attempted: a laptop that is not
	// signed in should hear "sign in" (from the login below), not "no
	// common name", when both are true at once -- the same ordering
	// this had before the cache learned to check identity at all.
	name := strings.TrimSpace(request.commonName)
	if name == "" {
		name = baoIdentity(cfg)
	}
	// WHO is signed in, which the common name alone does not say: an explicit
	// --common-name can be the same string for two people. The certificate is
	// kept with the identity it was minted under and reused only for it (see
	// leafIdentityFile). The directory is already the profile's.
	identity := cacheIdentity(cfg)

	if name != "" && identity != "" {
		if cached, ok := readCachedLeaf(base, name, identity); ok {
			return cached, nil
		}
	}

	var result leaf
	err := withCacheLock(base+".lock", func() error {
		// Re-read under the lock: a caller that waited here while another
		// minted finds the answer already written.
		if name != "" && identity != "" {
			if cached, ok := readCachedLeaf(base, name, identity); ok {
				result = cached
				return nil
			}
		}

		// The LOGIN happens at request.loginNS (request.ns itself unless
		// --login-ns/$SLUISCTL_BAO_LOGIN_NAMESPACE says otherwise); the
		// certificate is still SIGNED in request.ns, below -- a token
		// minted at a parent namespace is valid in its children, so the
		// same login can sign in more than one child without logging in
		// again (see bao.go's openBAOLogin, shared with `sluisctl bao`).
		token, err := openBAOLogin(ctx, cfg, request.address, request.loginNS, rosterMount, rosterLoginRole, request.audience, request.roots)
		if err != nil {
			return err
		}
		bao := &openbao{Address: request.address, Namespace: request.ns, Client: retryingClientTrusting(request.roots)}
		bao.token = token.Token

		if name == "" {
			return badUsage("no common name to ask for: sign in again, or pass --common-name")
		}

		issued, err := issue(ctx, bao, request.mount+"/sign/"+request.role, name, nil)
		if err != nil {
			return err
		}
		// The sign-in this run began under must still be the one signed in:
		// a certificate minted across a `login` as someone else answers to
		// neither person cleanly, so it is refused, not used or filed.
		if identity != "" && !stillCachedFor(cfg, identity) {
			return errors.New("the sign-in changed while the certificate was being issued; run the command again")
		}
		// The old record goes first: while the files are being replaced, the
		// certificate on disk must not read as the previous person's.
		if err = writeLeafIdentity(base, "", false); err != nil {
			return err
		}
		if err = writeLeaf(base, issued); err != nil {
			return err
		}
		// Filed under the identity it was minted for, and only if that is still
		// the one signed in: a `login` as someone else may have landed since
		// the path was chosen, and the certificate then answers to the new
		// person, not to the one the name was resolved for.
		if err = writeLeafIdentity(base, identity, stillCachedFor(cfg, identity)); err != nil {
			return err
		}
		mintedInfo(issued)
		// What is on disk, byte for byte, which is what the caller copies.
		result = issued
		result.Certificate = clientChain(issued.Certificate, issued.Authority)
		result.Key = issued.Key + "\n"
		return nil
	})
	return result, err
}

// readCachedLeaf reads back a certificate this command wrote before, and
// says whether it is still worth presenting: parsed, minted for the
// SAME common name this call is about to ask for, matched against its
// own key (a defensive re-check of what `issue` already verified once,
// in case the pair on disk was ever touched by anything else), and with
// enough life left (certReuseMargin).
//
// Every failure is a miss rather than an error, the same rule every
// cache in this tool keeps: a half-written pair, one from an older
// version of this command, one minted for a different identity, or one
// whose key and certificate no longer match is not a reason to fail
// outright when minting a fresh one is always available.
//
// The identity that was signed in when it was minted is part of the match,
// beside the common name: a certificate with no identity recorded (one from a
// release before profiles, or one minted with nobody signed in) is a miss and
// is minted again once.
func readCachedLeaf(base, wantCommonName, wantIdentity string) (leaf, bool) {
	if wantIdentity == "" || !leafIdentityMatches(base, wantIdentity) {
		return leaf{}, false
	}
	issued, ok := readLeafFiles(base, wantCommonName)
	if !ok {
		return leaf{}, false
	}
	leafReadHook()
	// The record is read again after the pair: the files are replaced with the
	// record removed first and written last, so one that still names this
	// identity after the read says the pair was not swapped under it.
	if !leafIdentityMatches(base, wantIdentity) {
		return leaf{}, false
	}

	return issued, true
}

// leafReadHook is a seam for a test: it runs between reading the pair and
// reading the identity record again.
var leafReadHook = func() {}

func readLeafFiles(base, wantCommonName string) (leaf, bool) {
	certPEM, err := os.ReadFile(base + ".crt")
	if err != nil {
		return leaf{}, false
	}
	keyPEM, err := os.ReadFile(base + ".key")
	if err != nil {
		return leaf{}, false
	}
	// The CA file is optional: a role that returned no chain and no
	// issuing certificate leaves it unwritten (writeLeaf), and that is
	// not a reason to mint a new certificate.
	caPEM, _ := os.ReadFile(base + "-ca.crt")

	parsed, err := parseLeaf(string(certPEM))
	if err != nil {
		return leaf{}, false
	}
	if parsed.Subject.CommonName != wantCommonName {
		return leaf{}, false
	}
	if time.Until(parsed.NotAfter) <= certReuseMargin {
		return leaf{}, false
	}

	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return leaf{}, false
	}
	private, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return leaf{}, false
	}
	ecdsaKey, ok := private.(*ecdsa.PrivateKey)
	if !ok || !ecdsaKey.PublicKey.Equal(parsed.PublicKey) {
		return leaf{}, false
	}

	return leaf{Certificate: string(certPEM), Key: string(keyPEM), Authority: string(caPEM), Parsed: parsed}, true
}

// leafIdentityFile is the file beside a cached certificate that says who was
// signed in when it was minted: the digest of cacheIdentity, so no subject or
// address is written in clear. The certificate is reused only when it equals
// the digest of the identity signed in now.
//
// It is a file beside the pair, rather than a part of the pair's path, so that
// the default profile's paths stay exactly what they were.
func leafIdentityFile(base string) string { return base + ".identity" }

func identityDigest(identity string) string {
	sum := sha256.Sum256([]byte(identity))

	return hex.EncodeToString(sum[:])
}

func leafIdentityMatches(base, identity string) bool {
	recorded, err := os.ReadFile(leafIdentityFile(base))
	if err != nil {
		return false
	}

	return strings.TrimSpace(string(recorded)) == identityDigest(identity)
}

// writeLeafIdentity records who the certificate at base was minted for. With
// nobody to name, or when the sign-in changed while it was minted, it records
// nothing, which no later identity matches.
func writeLeafIdentity(base, identity string, stillSignedIn bool) error {
	if identity == "" || !stillSignedIn {
		if err := os.Remove(leafIdentityFile(base)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("replace %s: %w", leafIdentityFile(base), err)
		}

		return nil
	}

	return writeSecret(leafIdentityFile(base), []byte(identityDigest(identity)+"\n"))
}

// mintedInfo is what the audit trail will show for a freshly minted
// certificate, to stderr and nowhere else: `pg`/`psql` hand their whole
// stdout to the command they run, which may be piped or parsed by a
// script (`sluisctl pg -- psql -tAc "select 1"`), so nothing sluisctl
// prints can share it. Printed only when a certificate was actually
// minted, not on every reuse -- a script running this often would
// otherwise see one more line on stderr per run for no new information.
// The key is never printed.
func mintedInfo(issued leaf) {
	_, _ = fmt.Fprintf(os.Stderr, "sluisctl: minted a certificate — common_name %s, serial %s, expires %s\n",
		issued.Parsed.Subject.CommonName, colonHex(issued.Parsed.SerialNumber.Bytes()), issued.Parsed.NotAfter.UTC().Format(time.RFC3339))
}

// pgChildEnv sets libpq's standard variables so any command using libpq
// -- psql, or an application linked against it -- picks up the
// certificate without a connection string naming it.
//
// Environment variables are the right channel because libpq treats each
// one strictly as a DEFAULT: verified against libpq's own documentation
// (Environment Variables, and the Connection Service File page) --
// "[environment variables] can be used to select default connection
// parameter values, which will be used ... if no value is directly
// specified", and separately, for a service file, "a service file
// setting overrides the corresponding environment variable, and in turn
// can be overridden by a value given directly in the connection string".
// So the full precedence, lowest first, is: built-in default, THIS
// environment variable, a service file's setting (PGSERVICEFILE or
// `service=` in a connection string), an explicit keyword -- `-U`, or
// `user=` on the command line. Nothing here can win over any of those;
// it only supplies what nothing else already decided.
//
// PGSSLCERT and PGSSLKEY are always set to the certificate this command
// just minted or reused: there is no other reasonable value for them,
// since minting exactly this pair is the whole point of running it.
//
// PGSSLROOTCERT, PGSSLMODE and PGUSER are set ONLY when not already in
// the environment. PGUSER: a caller's own PGUSER (or a service file's
// `user=`, which already outranks it) names who they mean to connect
// as, and this must never second-guess that. PGSSLROOTCERT: the PKI's
// CA -- what this command's certificate chains to -- is not necessarily
// the CA that signed the DATABASE SERVER's own certificate; a server
// behind a different CA needs its root named some other way (a
// repository's own service file `sslrootcert=`, or the caller's own
// PGSSLROOTCERT), and this must not shadow that.
// When the caller set none, the server roots come first (--server-roots,
// $SLUISCTL_PG_ROOTS, else the OpenBAO CA file: the installation's
// private trust bundle, every root its servers chain to). The client
// chain is only the fallback when no bundle is known at all. It is also skipped
// entirely when no CA file was written at all (hasCA false: the role
// returned no chain and no issuing certificate to write), rather than
// pointed at a file that does not exist. PGSSLMODE follows the same
// rule as PGSSLROOTCERT, for the same reason: `verify-full` against the
// wrong root is not what a caller who already chose their own mode or
// root asked for.
func pgChildEnv(base, commonName string, hasCA bool, serverRoots string) []string {
	env := os.Environ()
	env = setEnv(env, "PGSSLCERT", base+".crt")
	env = setEnv(env, "PGSSLKEY", base+".key")
	switch {
	case envValue(env, "PGSSLROOTCERT") != "":
	case serverRoots != "":
		env = setEnv(env, "PGSSLROOTCERT", serverRoots)
	case hasCA:
		env = setEnv(env, "PGSSLROOTCERT", base+"-ca.crt")
	}
	if envValue(env, "PGSSLMODE") == "" {
		env = setEnv(env, "PGSSLMODE", "verify-full")
	}
	if envValue(env, "PGUSER") == "" {
		env = setEnv(env, "PGUSER", commonName)
	}
	return env
}
