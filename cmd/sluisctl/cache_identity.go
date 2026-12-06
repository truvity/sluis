package main

import (
	"errors"
	"os"
)

// The credential caches are keyed by WHO is signed in, not only by what the
// credential is for.
//
// A session file is one per issuer, and `sluisctl login` replaces it. When a
// second person signs in under the same operating-system account (a shared
// workstation, a jump host), every cache key that named only the issuer, the
// client and the audience stayed the same, so the next command was handed the
// PREVIOUS person's cached credential until it expired -- while a new mint
// used the new session. Two identities, mixed, and nothing said so.
//
// The fix is in the key: the signed-in subject is part of what the hash
// covers, so another subject is a different file, which is a miss. The
// subject is read from the session file this tool already keeps (a local
// read: no refresh, no network). A caller with no subject to name gets no
// cache at all, neither read nor written, and mints as it would without one.

// errNoCacheIdentity is a cache path asked for with nobody to key it by. The
// callers treat any path error as "no cache", which is the behaviour wanted.
var errNoCacheIdentity = errors.New("no signed-in identity to key the credential cache by")

// cacheIdentity names who a credential minted now would be for, or is empty
// when that cannot be said.
//
// A job is its repository, the name proofFor presents for it; a person is the
// subject of the sign-in cached for the issuer, or its email where the
// session holds no subject. A session with neither is empty: with nobody to
// key by, the cache is skipped rather than shared. The issuer is part of the
// answer, so the same subject at two installations is two identities.
func cacheIdentity(cfg Config) string {
	if requestURL, grant := os.Getenv(envGitHubTokenURL), os.Getenv(envGitHubTokenGrant); requestURL != "" && grant != "" {
		return "job\x00" + cfg.Issuer + "\x00" + githubSessionName()
	}
	session, err := loadSession(cfg.Issuer)
	if err != nil {
		return ""
	}
	switch {
	case session.Subject != "":
		return "sub\x00" + cfg.Issuer + "\x00" + session.Subject
	case session.Email != "":
		return "email\x00" + cfg.Issuer + "\x00" + session.Email
	}

	return ""
}

// stillCachedFor says whether the identity a cache path was keyed by is still
// the one signed in.
//
// The path is chosen before the exchange and the entry written after it, and
// a `login` as someone else can land in between. The credential that comes
// back was then minted for the new session, and filing it under the old
// person's key would serve it to them the next time they sign in. Checked
// again just before the write, the cost is one more local read.
func stillCachedFor(cfg Config, identity string) bool {
	return identity != "" && cacheIdentity(cfg) == identity
}
