package google

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"sync"
	"time"

	"atoom.id/directory"
)

// held is the library's driver held to one read of this side.
//
// The server behind the port learns the caller's deadline from the request,
// which gives it a slightly later one of its own: a call waiting for a free
// request could still be sent after the caller had given up. So every call
// of the driver is bound to the caller's context as well.
//
// It also remembers which group's members could not be read, which the port
// does not say: by the directory's own id of the group, never its address.
type held struct {
	directory.Directory
	caller context.Context

	mu    sync.Mutex
	group string
}

// inTime sends no request whose deadline has passed. The library waits for
// a free request and then sends, and among calls that share one deadline a
// slot can be freed a moment before this call's own timer has fired: so the
// clock is asked, at the last step.
type inTime struct{ next http.RoundTripper }

func (t inTime) RoundTrip(r *http.Request) (*http.Response, error) {
	if deadline, ok := r.Context().Deadline(); ok && !time.Now().Before(deadline) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, context.DeadlineExceeded
	}
	return t.next.RoundTrip(r)
}

// opaqueID is what may be written down as a group's id. An address does not
// match it.
var opaqueID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

// bind is ctx ending no later than the caller's context does. An error says
// that the caller's has ended, and then nothing is to be asked.
func (h *held) bind(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := h.caller.Err(); err != nil {
		return nil, nil, err
	}
	cancelDeadline := context.CancelFunc(func() {})
	if deadline, ok := h.caller.Deadline(); ok {
		// The clock, not only Err: a timer fires a moment after its time.
		if !time.Now().Before(deadline) {
			return nil, nil, context.DeadlineExceeded
		}
		ctx, cancelDeadline = context.WithDeadline(ctx, deadline)
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.caller, cancel)
	return ctx, func() { stop(); cancel(); cancelDeadline() }, nil
}

// ask calls read, bound to the caller.
func ask[T any](ctx context.Context, h *held, read func(context.Context) (T, error)) (T, error) {
	bound, done, err := h.bind(ctx)
	if err != nil {
		var none T
		return none, err
	}
	defer done()
	return read(bound)
}

func (h *held) People(ctx context.Context) ([]directory.Person, error) {
	return ask(ctx, h, h.Directory.People)
}

func (h *held) Person(ctx context.Context, key string) (directory.Person, error) {
	return ask(ctx, h, func(ctx context.Context) (directory.Person, error) { return h.Directory.Person(ctx, key) })
}

func (h *held) Groups(ctx context.Context) ([]directory.Group, error) {
	return ask(ctx, h, h.Directory.Groups)
}

func (h *held) Group(ctx context.Context, key string) (directory.Group, error) {
	return ask(ctx, h, func(ctx context.Context) (directory.Group, error) { return h.Directory.Group(ctx, key) })
}

func (h *held) Members(ctx context.Context, key string) ([]directory.Member, error) {
	members, err := ask(ctx, h, func(ctx context.Context) ([]directory.Member, error) { return h.Directory.Members(ctx, key) })
	// A cancelled call is one that another's failure stopped.
	if err != nil && !errors.Is(err, context.Canceled) && opaqueID.MatchString(key) {
		h.mu.Lock()
		if h.group == "" {
			h.group = key
		}
		h.mu.Unlock()
	}
	return members, err
}

func (h *held) Tenant(ctx context.Context) (directory.Tenant, error) {
	return ask(ctx, h, h.Directory.Tenant)
}

func (h *held) GroupsOf(ctx context.Context, key string) ([]directory.Group, error) {
	return ask(ctx, h, func(ctx context.Context) ([]directory.Group, error) { return h.Directory.GroupsOf(ctx, key) })
}

// failedGroup is the id of the first group whose members could not be read,
// empty when there was none.
func (h *held) failedGroup() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.group
}
