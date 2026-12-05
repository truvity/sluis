package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoregistry"
)

// The output is the reviewed file: items and keys in the order of the document, two spaces, no HTML escapes, a newline at
// the end, durations in whole seconds, a null left out, and a keyed item's id put first in the field that carries it.
func TestConvertWritesTheMappingInDocumentOrder(t *testing.T) {
	src := "# a comment is lost\n" +
		"b-app:\n  kind: confidential\n  redirects: [\"https://b.example.com/cb?x=1&y=<2>\"]\n  ttl_cap: 15m\n  profile: ~\n" +
		"a-app:\n  kind: public\n  requires: []\n"
	got, err := Convert("InstallationClient", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "b-app": {
    "id": "b-app",
    "kind": "confidential",
    "redirects": [
      "https://b.example.com/cb?x=1&y=<2>"
    ],
    "ttl_cap": "900s"
  },
  "a-app": {
    "id": "a-app",
    "kind": "public",
    "requires": []
  }
}
`
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestConvertDurationsIntegersBoolsAndBytes(t *testing.T) {
	for _, c := range []struct{ kind, src, want string }{
		{"TokenLifetime", "default: {id_token: 90s, access_token: 10m, human_session_absolute: 12h, refresh_idle: 14d}\n",
			`"id_token": "90s"`},
		{"TokenLifetime", "default: {id_token: 90s, access_token: 10m, human_session_absolute: 12h, refresh_idle: 14d}\n",
			`"refresh_idle": "1209600s"`},
		{"Boundary", "default: {name: dev, kind: environment, level: L2, environment: development, issuer: https://sluis.example.com, uid_block: 4294967295, token_certificate: true}\n",
			`"uid_block": 4294967295`},
		{"Boundary", "default: {name: dev, kind: environment, level: L2, environment: development, issuer: https://sluis.example.com, token_certificate: true}\n",
			`"token_certificate": true`},
		{"KeyPlan", "default:\n  cache_ttl: 15m\n  slot_map:\n    - node: n1\n      slots:\n        - {slot: 9a, purpose: token-signing, public_key: AAEC_-8}\n",
			`"public_key": "AAEC_-8"`},
		{"AuditCatalogue", "default:\n  release: 0.0.0\n  actions: [a.b]\n  policy: 1\n  schemas:\n    - name: x\n      json: '{\"a\":\"<b>\"}'\n",
			`"json": "{\"a\":\"<b>\"}"`},
	} {
		got, err := Convert(c.kind, []byte(c.src))
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		if !strings.Contains(string(got), c.want) {
			t.Errorf("%s: %s does not hold %s", c.kind, got, c.want)
		}
	}
}

// A refusal names the path and never the value.
func TestConvertRefusesWithThePathAndNeverTheValue(t *testing.T) {
	const canary = "CANARY-value"
	for name, c := range map[string]struct{ kind, src, want string }{
		"an unknown key":         {"Upstream", "workforce:\n  kind: oidc\n  secret: " + canary + "\n", "workforce.secret: unknown field"},
		"a compound duration":    {"TokenLifetime", "default: {id_token: 1h30m}\n", "default.id_token: not a duration"},
		"an ISO 8601 duration":   {"TokenLifetime", "default: {id_token: PT1H}\n", "default.id_token: not a duration"},
		"a fraction":             {"TokenLifetime", "default: {id_token: 1.5h}\n", "default.id_token: not a duration"},
		"a number for a string":  {"Upstream", "workforce: {kind: oidc, client_id: 12}\n", "workforce.client_id: must be a string"},
		"a string for a bool":    {"Boundary", "default: {token_certificate: " + canary + "}\n", "default.token_certificate: must be true or false"},
		"a string for a number":  {"Boundary", "default: {uid_block: " + canary + "}\n", "default.uid_block: must be a whole number"},
		"a fraction for a uint":  {"Boundary", "default: {uid_block: 1.5}\n", "default.uid_block: must be a whole number"},
		"a uint32 out of range":  {"Boundary", "default: {uid_block: 4294967296}\n", "default.uid_block: out of the range"},
		"a list for a string":    {"Upstream", "workforce: {issuer: [" + canary + "]}\n", "workforce.issuer: must be a string"},
		"a mapping for a list":   {"Upstream", "workforce: {scopes: {a: " + canary + "}}\n", "workforce.scopes: must be a list"},
		"a null in a list":       {"Upstream", "workforce: {scopes: [openid, ~]}\n", "workforce.scopes[1]: an entry of a list must not be null"},
		"a nested unknown key":   {"KeyPlan", "default:\n  purposes:\n    - {purpose: data, colour: " + canary + "}\n", "default.purposes[0].colour: unknown field"},
		"an item not a mapping":  {"FrontHost", "default: " + canary + "\n", "default: must be a mapping"},
		"a document not a map":   {"FrontHost", "- " + canary + "\n", "a mapping from item id to item"},
		"an opaque kind":         {"GrantVocabulary", "default: {}\n", "opaque kind"},
		"the second opaque kind": {"Policy", "x\n", "opaque kind"},
		"the third opaque kind":  {"RegulatedPartyPolicy", "x\n", "opaque kind"},
		"a tag":                  {"FrontHost", "default: !!str " + canary + "\n", "tags are refused"},
		"a field set twice":      {"Upstream", "workforce: {client_id: a, clientId: b}\n", "workforce.clientId: the field is set twice"},
		"a name not the id":      {"Upstream", "workforce: {name: " + canary + "}\n", "workforce.name: is not the id of the item"},
		"a client id not the id": {"InstallationClient", "app: {id: " + canary + "}\n", "app.id: is not the id of the item"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Convert(c.kind, []byte(c.src))
			if err == nil {
				t.Fatal("want a refusal")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("%q does not say %q", err, c.want)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("%q names the value", err)
			}
		})
	}
}

// A kind without a message is converted by the strict profile's typing alone, nulls left out.
func TestConvertAnUntypedKindGenerically(t *testing.T) {
	if _, err := protoregistry.GlobalTypes.FindMessageByName("sluis.config.v2alpha1.Tunables"); err == nil {
		t.Skip("Tunables has a message now; pick another kind without one")
	}
	got, err := Convert("Tunables", []byte("default:\n  a: 15m\n  b: 3\n  c: \"3\"\n  d: true\n  e: ~\n  f: [1, x, null]\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"default\": {\n    \"a\": \"15m\",\n    \"b\": 3,\n    \"c\": \"3\",\n    \"d\": true,\n    \"f\": [\n      1,\n      \"x\",\n      null\n    ]\n  }\n}\n"
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestConvertFileTakesTheKindFromTheName(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]string{ //nolint:gosec // file names, not credentials
		"token-lifetime.yaml": "",
		"token-lifetime.yml":  "<segment>.yaml",
		"no-such-kind.yaml":   "not the segment of a config kind",
		"data-key-wrap.yaml":  "not the segment of a config kind", // a kind, but not a config kind
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("default: {id_token: 1m, access_token: 1m, human_session_absolute: 1h, refresh_idle: 1h}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ConvertFile(p)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
}
