// Command auditlog renders the two AuditLog documents of an installation from one source (issue #2000, the owner's
// decision "two kinds, one source"): audit's kind audit.config.v1alpha1.AuditLog (audit record 0023), which audit's writer
// reads, and sluis's own kind sluis.config.v2alpha1.AuditLog, which sluis's writer, indexer, reader and policy read until
// audit's reader replaces them (audit plan step 3). The source is in audit's shape; sluis's document is its projection.
//
//	go -C tools/auditlog run . -write    (just auditlog-gen)
//
// It is a module of its own so that audit's loader, and the atoom release it is built on, are in no other build of sluis.
// The test of this package is the agreement check (just check-auditlog).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	configv1alpha1 "github.com/truvity/audit/config/gen/audit/config/v1alpha1"

	"github.com/truvity/sluis/v2/kits/go/signedconfig"
)

// The files of the local installation, from the repository's root.
const (
	sourcePath = "tests/installations/local/audit/audit-log.yaml"
	auditPath  = "tests/installations/local/audit/audit-log.json"
	sluisPath  = "tests/installations/local/config/audit-log.yaml"
)

// defaultItem is the id of the one item of an AuditLog, in both kinds.
const defaultItem = "default"

// Rendered are the two documents of one source.
type Rendered struct {
	// Audit is the payload of audit's kind: JSON, the members in a fixed order, a newline at the end.
	Audit []byte
	// Sluis is the payload of sluis's kind: YAML, as the other sources of sluis's config are written.
	Sluis []byte
	// Log is the source's item, as audit's message.
	Log *configv1alpha1.AuditLog
}

// Render reads a source and renders both documents. The source is strict YAML (kits/go/signedconfig), a mapping with the
// one item `default`, whose members are exactly audit's fields: a member audit does not know is refused here, and the
// rules beyond the fields are audit's loader's, which the test applies.
func Render(source []byte) (*Rendered, error) {
	root, err := signedconfig.StrictYAML(source)
	if err != nil {
		return nil, err
	}
	data, err := signedconfig.PlainData(root)
	if err != nil {
		return nil, err
	}
	m, ok := data.(map[string]any)
	if !ok || len(m) != 1 || m[defaultItem] == nil {
		return nil, errors.New("the source has exactly one item, default")
	}
	item, err := json.Marshal(m[defaultItem])
	if err != nil {
		return nil, err
	}
	al := &configv1alpha1.AuditLog{}
	if err := protojson.Unmarshal(item, al); err != nil {
		return nil, errors.New("the source's item is not audit's AuditLog: an unknown member or a wrong type")
	}
	var audit bytes.Buffer
	enc := json.NewEncoder(&audit)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	// encoding/json writes the members of a map in the order of their names, so the rendering is stable.
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	sl, err := sluisDocument(al)
	if err != nil {
		return nil, err
	}
	return &Rendered{Audit: audit.Bytes(), Sluis: sl, Log: al}, nil
}

// sluisHeader is the comment of the rendered document of sluis's kind.
const sluisHeader = `# AuditLog: the logs of the boundary, in sluis's kind (sluis.config.v2alpha1.AuditLog). The origin line of a checkpoint is
# <installation host>/<boundary>/<project>/<kind>/<log> (ADR 0029, "Tiled log").
# RENDERED from ../audit/audit-log.yaml by ` + "`just auditlog-gen`" + `; do not edit. ` + "`just check-auditlog`" + ` fails while it differs.
`

// sluisDocument is the projection of audit's AuditLog on sluis's kind: the project, the lock mode, which audit keeps on the
// bucket, and each log's kind, id and origin. sluis's kind has no scope (the boundary is the scope), no bucket name or
// driver, no products and no retention: those are read by audit's writer only.
func sluisDocument(al *configv1alpha1.AuditLog) ([]byte, error) {
	var b strings.Builder
	b.WriteString(sluisHeader)
	b.WriteString("default:\n")
	fmt.Fprintf(&b, "  project: %s\n", scalar(al.GetProject()))
	fmt.Fprintf(&b, "  lock_mode: %s\n", scalar(al.GetBucket().GetLockMode()))
	b.WriteString("  logs:\n")
	for _, l := range al.GetLogs() {
		fmt.Fprintf(&b, "    - { kind: %s, id: %s, origin: %s }\n", scalar(l.GetKind()), scalar(l.GetId()), scalar(l.GetOrigin()))
	}
	return []byte(b.String()), nil
}

// plain is a value that YAML reads as the same string when it is written bare, in a block or in a flow mapping.
var plain = regexp.MustCompile(`^[a-z][a-z0-9._/-]*$`)

// scalar writes a string as a YAML scalar: bare when that reads back as the same string, and otherwise as a JSON string,
// which YAML reads as a double-quoted scalar.
func scalar(s string) string {
	if plain.MatchString(s) && !reserved[s] {
		return s
	}
	q, _ := json.Marshal(s)
	return string(q)
}

// reserved are the bare words that the strict profile reads as something other than a string.
var reserved = map[string]bool{"true": true, "false": true, "null": true, "yes": true, "no": true, "on": true, "off": true}
