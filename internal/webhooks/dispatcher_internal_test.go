package webhooks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

type sleepRecorder struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (s *sleepRecorder) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waits = append(s.waits, d)
	return nil
}

func (s *sleepRecorder) recorded() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.waits...)
}

func newTestDispatcher(targets []Target, logs io.Writer) (*Dispatcher, *sleepRecorder) {
	d := NewDispatcher(func(ctx context.Context) ([]Target, error) {
		return targets, nil
	}, slog.New(slog.NewTextHandler(logs, nil)))
	rec := &sleepRecorder{}
	d.sleepFn = rec.sleep
	return d, rec
}

func countingServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(hits.Add(1))
		status := http.StatusOK
		if len(statuses) > 0 {
			idx := n - 1
			if idx >= len(statuses) {
				idx = len(statuses) - 1
			}
			status = statuses[idx]
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func testEvent(evType string) protocol.Event {
	return protocol.Event{ID: "ev_1", Type: evType, SandboxID: "yx_1", Timestamp: time.Unix(1700000000, 0).UTC()}
}

func TestEventMatches(t *testing.T) {
	cases := []struct {
		events string
		evType string
		want   bool
	}{
		{"*", "sandbox.created", true},
		{"", "sandbox.created", true},
		{"   ", "sandbox.created", true},
		{"sandbox.created", "sandbox.created", true},
		{"sandbox.created", "sandbox.deleted", false},
		{"sandbox.paused, sandbox.created", "sandbox.created", true},
		{"sandbox.paused,sandbox.deleted", "sandbox.created", false},
		{"sandbox.paused,*", "sandbox.created", true},
		{"sandbox.*", "sandbox.created", true},
		{"Sandbox.Created", "sandbox.created", true},
		{"sandbox.create", "sandbox.created", false},
		{",,", "sandbox.created", false},
	}
	for _, c := range cases {
		if got := eventMatches(c.events, c.evType); got != c.want {
			t.Errorf("eventMatches(%q, %q) = %v, want %v", c.events, c.evType, got, c.want)
		}
	}
}

func TestDispatchDeliversOnlyToTargetsSubscribedToTheEvent(t *testing.T) {
	all, allHits := countingServer(t)
	listed, listedHits := countingServer(t)
	other, otherHits := countingServer(t)
	unset, unsetHits := countingServer(t)

	d, _ := newTestDispatcher([]Target{
		{ID: "yw_all", URL: all.URL, Events: "*"},
		{ID: "yw_listed", URL: listed.URL, Events: "sandbox.deleted,sandbox.created"},
		{ID: "yw_other", URL: other.URL, Events: "sandbox.paused"},
		{ID: "yw_unset", URL: unset.URL, Events: ""},
	}, io.Discard)

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := allHits.Load(); got != 1 {
		t.Fatalf("wildcard target: got %d deliveries, want 1", got)
	}
	if got := listedHits.Load(); got != 1 {
		t.Fatalf("listed target: got %d deliveries, want 1", got)
	}
	if got := otherHits.Load(); got != 0 {
		t.Fatalf("target subscribed to another event: got %d deliveries, want 0", got)
	}
	if got := unsetHits.Load(); got != 1 {
		t.Fatalf("target with no event list: got %d deliveries, want 1", got)
	}
}

func TestDeliverRetriesServerErrorsWithBackoffAndLogsStatus(t *testing.T) {
	const secret = "whsec_never_logged_value"
	srv, hits := countingServer(t, http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusOK)

	var logs bytes.Buffer
	d, rec := newTestDispatcher([]Target{{ID: "yw_retry", URL: srv.URL, Secret: secret, Events: "*"}}, &logs)

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := hits.Load(); got != 3 {
		t.Fatalf("got %d attempts, want 3", got)
	}
	waits := rec.recorded()
	if len(waits) != 2 || waits[0] != defaultBaseBackoff || waits[1] != 2*defaultBaseBackoff {
		t.Fatalf("unexpected backoff sequence %v", waits)
	}
	out := logs.String()
	if !strings.Contains(out, "status=500") || !strings.Contains(out, "status=503") {
		t.Fatalf("non-2xx responses were not logged: %s", out)
	}
	if !strings.Contains(out, "id=yw_retry") {
		t.Fatalf("log line does not name the webhook: %s", out)
	}
	if strings.Contains(out, secret) {
		t.Fatal("webhook secret appeared in logs")
	}
}

func TestDeliverStopsAfterBoundedAttempts(t *testing.T) {
	srv, hits := countingServer(t, http.StatusBadGateway)

	var logs bytes.Buffer
	d, rec := newTestDispatcher([]Target{{ID: "yw_down", URL: srv.URL, Events: "*"}}, &logs)

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := hits.Load(); got != defaultMaxAttempts {
		t.Fatalf("got %d attempts, want %d", got, defaultMaxAttempts)
	}
	if got := len(rec.recorded()); got != defaultMaxAttempts-1 {
		t.Fatalf("got %d backoff waits, want %d", got, defaultMaxAttempts-1)
	}
	if got := strings.Count(logs.String(), "status=502"); got != defaultMaxAttempts {
		t.Fatalf("got %d logged rejections, want %d", got, defaultMaxAttempts)
	}
	if !strings.Contains(logs.String(), "will_retry=false") {
		t.Fatalf("final attempt was not logged as final: %s", logs.String())
	}
}

func TestDeliverLogsButDoesNotRetryClientErrors(t *testing.T) {
	srv, hits := countingServer(t, http.StatusNotFound)

	var logs bytes.Buffer
	d, rec := newTestDispatcher([]Target{{ID: "yw_gone", URL: srv.URL, Events: "*"}}, &logs)

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := hits.Load(); got != 1 {
		t.Fatalf("got %d attempts, want 1", got)
	}
	if got := len(rec.recorded()); got != 0 {
		t.Fatalf("got %d backoff waits, want 0", got)
	}
	if !strings.Contains(logs.String(), "status=404") {
		t.Fatalf("404 response was not logged: %s", logs.String())
	}
}

func TestDeliverRetriesConnectionErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := srv.URL
	srv.Close()

	var logs bytes.Buffer
	d, rec := newTestDispatcher([]Target{{ID: "yw_dead", URL: deadURL, Events: "*"}}, &logs)

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := len(rec.recorded()); got != defaultMaxAttempts-1 {
		t.Fatalf("got %d backoff waits, want %d", got, defaultMaxAttempts-1)
	}
	if got := strings.Count(logs.String(), "webhook delivery failed"); got != defaultMaxAttempts {
		t.Fatalf("got %d logged failures, want %d", got, defaultMaxAttempts)
	}
}

func TestDeliverStopsRetryingWhenBackoffIsCanceled(t *testing.T) {
	srv, hits := countingServer(t, http.StatusInternalServerError)

	d, _ := newTestDispatcher([]Target{{ID: "yw_cancel", URL: srv.URL, Events: "*"}}, io.Discard)
	d.sleepFn = func(ctx context.Context, wait time.Duration) error {
		return errors.New("canceled")
	}

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := hits.Load(); got != 1 {
		t.Fatalf("got %d attempts, want 1", got)
	}
}

func TestBlockedTargetDoesNotDelayOtherTargets(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer blocked.Close()

	delivered := make(chan struct{}, 1)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delivered <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer fast.Close()

	d, _ := newTestDispatcher([]Target{
		{ID: "yw_blocked", URL: blocked.URL, Events: "*"},
		{ID: "yw_fast", URL: fast.URL, Events: "*"},
	}, io.Discard)

	done := make(chan struct{})
	go func() {
		d.dispatch(context.Background(), testEvent("sandbox.created"))
		close(done)
	}()

	<-entered
	<-delivered
	select {
	case <-done:
		t.Fatal("dispatch returned while a target was still in flight")
	default:
	}
	close(release)
	<-done
}

func TestEachTargetGetsItsOwnTimeout(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
	}))
	defer hung.Close()
	defer close(release)

	fast, fastHits := countingServer(t)

	var logs bytes.Buffer
	d, rec := newTestDispatcher([]Target{
		{ID: "yw_hung", URL: hung.URL, Events: "*"},
		{ID: "yw_fast", URL: fast.URL, Events: "*"},
	}, &logs)
	d.maxAttempts = 2
	d.attemptCtx = func(ctx context.Context, target Target) (context.Context, context.CancelFunc) {
		if target.ID != "yw_hung" {
			return context.WithCancel(ctx)
		}
		attemptCtx, cancel := context.WithCancelCause(ctx)
		go func() {
			select {
			case <-entered:
				cancel(context.DeadlineExceeded)
			case <-attemptCtx.Done():
			}
		}()
		return attemptCtx, func() { cancel(context.Canceled) }
	}

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if got := fastHits.Load(); got != 1 {
		t.Fatalf("fast target: got %d deliveries, want 1", got)
	}
	if got := len(rec.recorded()); got != 1 {
		t.Fatalf("hung target: got %d backoff waits, want 1", got)
	}
	if got := strings.Count(logs.String(), "id=yw_hung"); got != 2 {
		t.Fatalf("hung target: got %d logged failures, want 2: %s", got, logs.String())
	}
	if strings.Contains(logs.String(), "id=yw_fast") {
		t.Fatalf("fast target was logged as failed: %s", logs.String())
	}
}

func TestDefaultAttemptContextUsesThePerAttemptTimeout(t *testing.T) {
	d, _ := newTestDispatcher(nil, io.Discard)
	d.attemptTimeout = time.Hour
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()

	before := time.Now()
	first, cancelFirst := d.attemptCtx(parent, Target{ID: "yw_a"})
	defer cancelFirst()
	second, cancelSecond := d.attemptCtx(parent, Target{ID: "yw_b"})
	after := time.Now()

	deadline, ok := first.Deadline()
	if !ok || deadline.Before(before.Add(time.Hour)) || deadline.After(after.Add(time.Hour)) {
		t.Fatalf("attempt context deadline %v is not one attempt timeout from now", deadline)
	}
	cancelSecond()
	if second.Err() == nil {
		t.Fatal("canceled attempt context must be done")
	}
	if first.Err() != nil || parent.Err() != nil {
		t.Fatal("canceling one target's attempt must not cancel another target or the parent")
	}
}

func TestDispatchLogsLoaderFailure(t *testing.T) {
	var logs bytes.Buffer
	d := NewDispatcher(func(ctx context.Context) ([]Target, error) {
		return nil, errors.New("store unavailable")
	}, slog.New(slog.NewTextHandler(&logs, nil)))

	d.dispatch(context.Background(), testEvent("sandbox.created"))

	if !strings.Contains(logs.String(), "store unavailable") {
		t.Fatalf("loader failure was not logged: %s", logs.String())
	}
}

func TestEventMatchesAcceptsPrefixesSpacesAndCase(t *testing.T) {
	cases := []struct {
		events, ev string
		want       bool
	}{
		{"", "sandbox.created", true},
		{"*", "sandbox.created", true},
		{"sandbox.*", "sandbox.created", true},
		{"sandbox", "sandbox.deleted", true},
		{"sandbox.created sandbox.deleted", "sandbox.deleted", true},
		{"Sandbox.Created", "sandbox.created", true},
		{"snapshot.*, exec.finished", "exec.finished", true},
		{"snapshot.*", "sandbox.created", false},
		{"sandbox.created", "sandbox.deleted", false},
		{"sand", "sandbox.created", false},
	}
	for _, c := range cases {
		if got := eventMatches(c.events, c.ev); got != c.want {
			t.Fatalf("eventMatches(%q, %q) = %v, want %v", c.events, c.ev, got, c.want)
		}
	}
}
