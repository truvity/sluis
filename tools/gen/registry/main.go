// Command registry generates the enforcement tables of the three registries (docs/architecture/actors.yaml,
// kinds.yaml and keys.yaml) as a Go package and a Rust crate with the same API: the store's rules (actor x kind
// x verb), key's rules (actor x purpose x op), the call graph and the pinned uids. From kinds.yaml it also writes the
// declarations of atoom's state block, sluis's and audit's, with the descriptor set of the config messages
// (kits/rust/sluis-registry/declarations, ADR 0066); that step runs `buf build`.
//
// "Nothing that enforces least privilege is written by hand" (docs/decisions/0002-families-of-actors.md,
// "Registries generate the enforcement"). Run it from the repository root with `just registry-gen`.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

const (
	goOut   = "kits/go/registry/zz_registry.go"
	rustOut = "kits/rust/sluis-registry/src/generated.rs"
)

func run(root string) error {
	in, err := load(root)
	if err != nil {
		return err
	}
	m, err := build(in)
	if err != nil {
		return err
	}
	goSrc, err := emitGo(m)
	if err != nil {
		return err
	}
	rustSrc, err := emitRust(m)
	if err != nil {
		return err
	}
	files, err := declarationFiles(root, m)
	if err != nil {
		return err
	}
	files[goOut] = goSrc
	files[rustOut] = rustSrc
	// A declaration that is no longer made (a product that ships its own) leaves the directory.
	stale, err := filepath.Glob(filepath.Join(root, declarationDir, "*.json"))
	if err != nil {
		return err
	}
	for _, p := range stale {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if _, made := files[rel]; !made {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	for _, rel := range sortedKeys(files) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(p, files[rel], 0o600); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	root := flag.String("root", ".", "the repository root")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "registry: no arguments, only -root")
		os.Exit(2)
	}
	if err := run(*root); err != nil {
		fmt.Fprintf(os.Stderr, "registry: %v\n", err)
		os.Exit(1)
	}
}
