package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", "../..", "the repository's root")
	write := flag.Bool("write", false, "write the rendered documents; without it, fail when one differs")
	flag.Parse()
	if err := run(*root, *write); err != nil {
		fmt.Fprintf(os.Stderr, "auditlog: %v\n", err)
		os.Exit(1)
	}
}

func run(root string, write bool) error {
	src, err := os.ReadFile(filepath.Join(root, sourcePath)) //nolint:gosec // a file of the repository
	if err != nil {
		return err
	}
	r, err := Render(src)
	if err != nil {
		return fmt.Errorf("%s: %w", sourcePath, err)
	}
	for _, f := range []struct {
		path string
		b    []byte
	}{{auditPath, r.Audit}, {sluisPath, r.Sluis}} {
		p := filepath.Join(root, f.path)
		if write {
			if err := os.WriteFile(p, f.b, 0o644); err != nil { //nolint:gosec // a source of the repository, not secret
				return err
			}
			continue
		}
		have, err := os.ReadFile(p) //nolint:gosec // a file of the repository
		if err != nil || !bytes.Equal(have, f.b) {
			return fmt.Errorf("%s differs from what %s renders: run `just auditlog-gen`", f.path, sourcePath)
		}
	}
	return nil
}
