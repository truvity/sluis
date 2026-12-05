// Command configjson is the one-time conversion of ADR 0066, Q2 A: it turns a signed config source written in the strict
// YAML profile (durations such as `15m`) into the JSON of the standard Protobuf JSON mapping, the payload form that atoom's
// state block reads (atoom record 0032). It is committed with its output, so that the reviewed JSON files of the local
// installation can be traced to the YAML files they replace; it is not a step of any deploy.
//
//	go run ./tools/configjson [-w] FILE.yaml...
//
// The kind is the file's name: `<segment>.yaml`, the address segment of a config kind of the registry. Without -w the JSON
// is printed; with -w it is written beside the source as `<segment>.json`, and the operator removes the YAML. The opaque
// kinds (Policy, RegulatedPartyPolicy and GrantVocabulary) keep their own formats and are refused.
//
// A kind with a message sluis.config.v2alpha1.<Kind> is converted by its descriptor: a google.protobuf.Duration from the
// bootstrap file's grammar (one whole number and one unit of s, m, h or d) to whole seconds ("900s"), bytes as written
// (base64url without padding, which the mapping's parsers accept), integers as numbers, and an unknown key refused with
// its path. A YAML null is left out. Any other config kind is converted generically, every scalar typed by the strict
// profile. Each item is then read back with protojson into its message, unknown fields refused. The output is one object
// of the items in document order, each item's keys in document order and as written (the proto field names, which the
// mapping's parsers accept), indented by two spaces, with no HTML escaping and a newline at the end.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	write := flag.Bool("w", false, "write <segment>.json beside each source instead of printing it")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: go run ./tools/configjson [-w] FILE.yaml...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	failed := false
	for _, path := range flag.Args() {
		out, err := ConvertFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "configjson: %s: %v\n", path, err)
			failed = true
			continue
		}
		if !*write {
			_, _ = os.Stdout.Write(out)
			continue
		}
		dest := filepath.Join(filepath.Dir(path), strings.TrimSuffix(filepath.Base(path), ".yaml")+".json")
		if err := os.WriteFile(dest, out, 0o644); err != nil { //nolint:gosec // a config source of the repository, not secret
			fmt.Fprintf(os.Stderr, "configjson: %v\n", err)
			failed = true
			continue
		}
		fmt.Fprintf(os.Stderr, "configjson: wrote %s\n", dest)
	}
	if failed {
		os.Exit(1)
	}
}
