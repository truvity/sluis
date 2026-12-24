package google

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"atoom.id/directory"

	"github.com/truvity/sluis/internal/hub"
)

// seen records the deadline each call of the driver was given.
type seen struct {
	directory.Directory
	calls    int
	deadline time.Time
}

func (s *seen) Person(ctx context.Context, _ string) (directory.Person, error) {
	s.calls++
	s.deadline, _ = ctx.Deadline()
	return directory.Person{}, nil
}

// The driver is bound to the caller's deadline, not to a later one of the
// port's server, and is not called at all once that has passed.
func TestTheDriverIsBoundToTheCaller(t *testing.T) {
	t.Parallel()
	caller, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	driver := &seen{}
	h := &held{Directory: driver, caller: caller}
	server, stop := context.WithTimeout(context.Background(), 2*time.Hour)
	defer stop()
	if _, err := h.Person(server, admin); err != nil {
		t.Fatal(err)
	}
	if want, _ := caller.Deadline(); !driver.deadline.Equal(want) {
		t.Error(driver.deadline, want)
	}

	past, done := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer done()
	h.caller = past
	if _, err := h.Person(server, admin); err == nil || driver.calls != 1 {
		t.Error(driver.calls, err)
	}
}

// lateContext has a deadline that has passed and a timer that has not yet
// said so.
type lateContext struct{ context.Context }

func (lateContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestARequestPastItsDeadlineIsNotSent(t *testing.T) {
	t.Parallel()
	sent := false
	next := transportFunc(func(*http.Request) (*http.Response, error) {
		sent = true
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	r, err := http.NewRequestWithContext(lateContext{context.Background()}, http.MethodGet, "http://directory.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := (inTime{next}).RoundTrip(r); err == nil || sent {
		if response != nil {
			_ = response.Body.Close()
		}
		t.Error(sent, err)
	}
}

// Reads that share one deadline, against a slow directory: those still
// waiting for a free request when it passes are not sent. 40 are in flight
// at once and an answer takes 200 ms, so three rounds start within 500 ms.
// The bound leaves room for a few sent in the last millisecond, when another
// call's timer fires a fraction early.
func TestReadsSharingADeadlineStopAtIt(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	b := served(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, `{"id":"1","primaryEmail":"ada@example.com"}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var all sync.WaitGroup
	for range 500 {
		all.Go(func() { _, _, _ = b.Account(ctx, admin) })
	}
	all.Wait()
	// Whatever was wrongly on its way has arrived.
	time.Sleep(300 * time.Millisecond)
	if n := requests.Load(); n > 140 {
		t.Error(n, "requests")
	}

	before := requests.Load()
	if _, _, err := b.Account(ctx, admin); err == nil || requests.Load() != before {
		t.Error(requests.Load()-before, err)
	}
}

// A pass that fails on one group's members says which group, by the
// directory's id and never its address, in the log and in the health, and
// leaves the directory's standing as the probe found it.
func TestAFailedPassNamesTheGroupAndShowsInHealth(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	b := served(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/groups/g-ops/members") && broken.Load():
			_, _ = io.WriteString(w, `{"kind":"admin#directory#members","members":[{"id":"9","email":"x@example.com","type":"ROBOT"}]}`)
		case strings.HasSuffix(r.URL.Path, "/members"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#members","members":[{"id":"1","email":"ada@example.com","type":"USER"}]}`)
		case strings.HasSuffix(r.URL.Path, "/groups"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#groups","groups":[{"id":"g-eng","email":"eng@example.com"},{"id":"g-ops","email":"ops@example.com"}]}`)
		case strings.HasSuffix(r.URL.Path, "/domains"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#domains","domains":[{"domainName":"example.com","verified":true}]}`)
		case strings.HasSuffix(r.URL.Path, "/users"):
			_, _ = io.WriteString(w, `{"kind":"admin#directory#users","users":[{"id":"1","primaryEmail":"ada@example.com"}]}`)
		default:
			_, _ = io.WriteString(w, `{"id":"1","customerId":"C1","primaryEmail":"ada@example.com"}`)
		}
	})
	var log lockedBuffer
	store := hub.NewMemoryStore()
	h := hub.New(store, hub.NewMemorySnapshots(), hub.Config{}, slog.New(slog.NewTextHandler(&log, nil)))
	ws, err := h.Adopt(context.Background(), hub.Workspace{Admin: admin}, b)
	if err != nil {
		t.Fatal(err)
	}
	h.Wait()

	health := func() hub.Health {
		t.Helper()
		got, err := store.Get(context.Background(), ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Health
	}

	broken.Store(true)
	if outcome := h.RefreshWorkspace(context.Background(), ws.ID); outcome != hub.RefreshFailed {
		t.Fatal(outcome)
	}
	// The probe passes, and does not take the signal away.
	if _, err := h.Probe(context.Background(), ws.ID); err != nil {
		t.Fatal(err)
	}
	got := health()
	if !got.OK || got.Error != "" || !strings.Contains(got.ReadError, "the members of group g-ops:") ||
		strings.Contains(got.ReadError, "ops@") {
		t.Errorf("%+v", got)
	}
	if said := log.String(); !strings.Contains(said, "group g-ops") {
		t.Error(said)
	}

	broken.Store(false)
	if outcome := h.RefreshWorkspace(context.Background(), ws.ID); outcome != hub.RefreshRan {
		t.Fatal(outcome)
	}
	if got = health(); got.ReadError != "" {
		t.Errorf("%+v", got)
	}
}
