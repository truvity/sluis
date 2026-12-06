package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// errWouldReplaceAnother is a sign-in refused because it would replace the
// live session of a different person. It exits 1, as any other failure does.
var errWouldReplaceAnother = errors.New("another person is already signed in here")

// The session file is one per issuer and per operating-system account, and
// every process of the account uses it: a shell, an editor's terminal, a
// Pulumi run, a kubectl exec plugin. `login` used to replace it without
// asking, so a second person signing in on a workstation account shared by
// several processes silently switched every other process to themselves.
// The credential caches are keyed by who is signed in, so no stale credential
// was served afterwards, but the switch itself still happened unannounced.
//
// guardSession is the question asked once the sign-in has succeeded and
// before anything is written. It does not stop a person signing in again:
// only a live session of someone else, and `--replace` says that is meant.

// guardSession decides whether `login` may write the new session over the one
// cached for the issuer.
//
// The question is asked of the active profile's session alone: a different
// person in profile X does not touch the default profile's session, and the
// other way round, since each profile is a session file of its own.
//
// It returns who was replaced (the name of the person, empty when nobody
// was) and, when the sign-in must not proceed, an error that names both people
// and what to do. The existing session is read locally with loadSession, the
// read cacheIdentity already uses: no refresh, no network, nothing written.
//
// Replaced without a question: no session, one that cannot be read, one that
// has expired, or one of the same person. It fails closed on the rest: when
// the two sessions cannot be compared, the new one is treated as possibly
// someone else, because letting it through would defeat the guard, while
// refusing costs one `--replace`. The tokens of a refused sign-in are simply
// dropped. sluisctl calls no revocation endpoint of the issuer anywhere, so
// there is nothing to call; they were never written and expire on their own.
func guardSession(issuer string, fresh Session, replace bool) (string, error) {
	existing, err := loadSession(issuer)
	if err != nil || !sessionIsLive(existing, time.Now()) {
		return "", nil
	}
	same, known := comparePeople(existing, fresh)
	if same {
		return "", nil
	}
	who, other := personName(existing), personName(fresh)
	if known && who == other {
		// The same address under two subjects: say which differ.
		who, other = describeBoth(existing, fresh)
	}
	if replace {
		return who, nil
	}
	unsure := ""
	if !known {
		unsure = " sluisctl cannot tell whether they are the same person."
	}

	return "", fmt.Errorf("%w: %s.%s Signing in as %s would switch every process that uses this account's "+
		"sluisctl sign-in%s to %s. Nothing was changed. To keep both sign-ins, sign in under another profile: "+
		"`sluisctl login --profile <name>`. To switch on purpose, run `sluisctl login --replace`",
		errWouldReplaceAnother, who, unsure, other, inProfile(), other)
}

// sessionIsLive says whether a cached session could still be used: its refresh
// token has not expired. A zero Expires means the issuer gave no end, which is
// the usual case, and counts as live: the safe side, as liveSessionIssuers has
// it, since an unknown end cannot be shown to have passed.
func sessionIsLive(session Session, now time.Time) bool {
	return session.Expires.IsZero() || session.Expires.After(now)
}

// comparePeople says whether two sessions are the same person, and whether
// that could be told at all. It compares the way cacheIdentity names them: by
// subject when both have one, else by email (case-insensitively) when both
// have one. With nothing in common to compare on (a subject on one side and
// only an email on the other, or a session that names nobody) it answers
// not-the-same and not-known, which the caller treats as a refusal.
func comparePeople(a, b Session) (same, known bool) {
	if a.Subject != "" && b.Subject != "" {
		return a.Subject == b.Subject, true
	}
	if a.Email != "" && b.Email != "" {
		return strings.EqualFold(a.Email, b.Email), true
	}

	return false, false
}

// personLabel is how a session names its person: the email, else the subject.
func personLabel(session Session) string {
	if session.Email != "" {
		return session.Email
	}

	return session.Subject
}

// personName is personLabel for a message: a session that names nobody is
// said to be unnamed rather than printed as an empty string.
func personName(session Session) string {
	if label := personLabel(session); label != "" {
		return label
	}

	return "an unnamed sign-in"
}

// describeBoth names two people whose email is the same but whose subjects
// differ, so the message does not read as "a is signed in, signing in as a".
func describeBoth(a, b Session) (string, string) {
	return fmt.Sprintf("%s (subject %s)", personLabel(a), a.Subject),
		fmt.Sprintf("%s (subject %s)", personLabel(b), b.Subject)
}

// inProfile says which sign-in is meant when it is not the default one.
func inProfile() string {
	if name := profileOrDefault(); name != "" {
		return " in profile " + name
	}

	return ""
}
