package backend

import "context"

// Omissions counts what a group listing left out of the memberships it
// returns. It holds counts only, never an address.
type Omissions struct {
	// External are members from outside the directory's own tenant.
	External int
	// WithoutAddress are accounts the directory listed with no address,
	// which the hub has no way to name.
	WithoutAddress int
}

type omissionsKey struct{}

// CountOmissions returns a context in which [Backend.Groups] counts what it
// leaves out, and the count, which is complete when the call returns.
func CountOmissions(ctx context.Context) (context.Context, *Omissions) {
	o := &Omissions{}
	return context.WithValue(ctx, omissionsKey{}, o), o
}

// NoteOmissions adds to the count of ctx; without one it does nothing. A
// backend calls it from the goroutine of [Backend.Groups].
func NoteOmissions(ctx context.Context, more Omissions) {
	if o, ok := ctx.Value(omissionsKey{}).(*Omissions); ok {
		o.External += more.External
		o.WithoutAddress += more.WithoutAddress
	}
}
