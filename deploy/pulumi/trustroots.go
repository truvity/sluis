package sluispulumi

import (
	"errors"

	sluisconfig "github.com/truvity/sluis/config"
)

// TrustRootsPath is where a function finds LambdaArgs.TrustRoots:
// `/opt/sluis/trust-roots.pem`, in the configuration layer.
const TrustRootsPath = LayerRoot + "/" + trustRootsFile

const trustRootsFile = "trust-roots.pem"

// ownTrustRoots writes `console.trust.roots` from LambdaArgs.TrustRoots. The
// file a document names must be in the layer, and only the library puts it
// there, so a document that names another path is refused.
func ownTrustRoots(doc map[string]any, a *LambdaArgs) error {
	var got any
	if console, ok := doc["console"].(map[string]any); ok {
		if trust, ok := console["trust"].(map[string]any); ok {
			got = trust["roots"]
		}
	}
	if a.TrustRoots == "" {
		if got != nil && got != "" {
			return errors.New("sluispulumi: LambdaArgs.Config names console.trust.roots: on Lambda the bundle is LambdaArgs.TrustRoots, " +
				"which the library puts in the configuration layer and names in the document")
		}
		return nil
	}
	console, err := child(doc, "Config", "console")
	if err != nil {
		return err
	}
	trust, err := child(console, "Config: console", "trust")
	if err != nil {
		return err
	}
	return own(trust, "Config: console.trust", "roots", TrustRootsPath)
}

// withTrustRoots is the installation with LambdaArgs.TrustRoots as its
// `console.trust.roots`, so that the rendered document names the file the
// layer holds. An installation that names another file is refused: it is not
// in the layer.
func withTrustRoots(in *sluisconfig.Installation, pem string) error {
	named := ""
	if in.Console != nil && in.Console.Trust != nil {
		named = in.Console.Trust.Roots
	}
	if pem == "" {
		if named != "" {
			return errors.New("sluispulumi: LambdaArgs.Installation names console.trust.roots: on Lambda the bundle is LambdaArgs.TrustRoots, " +
				"which the library puts in the configuration layer and names in the document")
		}
		return nil
	}
	if named != "" && named != TrustRootsPath {
		return errors.New("sluispulumi: LambdaArgs.Installation: console.trust.roots is the library's when LambdaArgs.TrustRoots is set: leave it out")
	}
	c := sluisconfig.Console{}
	if in.Console != nil {
		c = *in.Console
	}
	c.Trust = &sluisconfig.ConsoleTrust{Roots: TrustRootsPath}
	in.Console = &c
	return nil
}
