package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	defaultLoadTimeout    = 15 * time.Second
	defaultAttemptTimeout = 10 * time.Second
	defaultMaxAttempts    = 3
	defaultBaseBackoff    = time.Second
)

// Target represents a registered webhook endpoint.
type Target struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Secret string `json:"-"`
	Events string `json:"events"` // comma-separated or "*"
}

// Dispatcher delivers HMAC-SHA256 signed webhook events asynchronously.
type Dispatcher struct {
	client         *http.Client
	logger         *slog.Logger
	loader         func(ctx context.Context) ([]Target, error)
	loadTimeout    time.Duration
	attemptTimeout time.Duration
	maxAttempts    int
	baseBackoff    time.Duration
	sleepFn        func(ctx context.Context, d time.Duration) error
	attemptCtx     func(ctx context.Context, t Target) (context.Context, context.CancelFunc)
}

func NewDispatcher(loader func(ctx context.Context) ([]Target, error), logger *slog.Logger) *Dispatcher {
	d := &Dispatcher{
		client:         &http.Client{},
		logger:         logger,
		loader:         loader,
		loadTimeout:    defaultLoadTimeout,
		attemptTimeout: defaultAttemptTimeout,
		maxAttempts:    defaultMaxAttempts,
		baseBackoff:    defaultBaseBackoff,
		sleepFn:        sleepWithContext,
	}
	d.attemptCtx = func(ctx context.Context, _ Target) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, d.attemptTimeout)
	}
	return d
}

// Dispatch fans out an event to all matching registered webhooks in the background.
func (d *Dispatcher) Dispatch(ev protocol.Event) {
	if d == nil || d.loader == nil {
		return
	}
	go d.dispatch(context.Background(), ev)
}

func (d *Dispatcher) dispatch(ctx context.Context, ev protocol.Event) {
	loadCtx, cancel := context.WithTimeout(ctx, d.loadTimeout)
	targets, err := d.loader(loadCtx)
	cancel()
	if err != nil {
		d.logger.Warn("webhook targets could not be loaded", "event", ev.Type, "err", err)
		return
	}
	if len(targets) == 0 {
		return
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, t := range targets {
		if !eventMatches(t.Events, ev.Type) {
			continue
		}
		wg.Add(1)
		go func(t Target) {
			defer wg.Done()
			d.deliver(ctx, t, ev.Type, payload)
		}(t)
	}
	wg.Wait()
}

func eventMatches(events, evType string) bool {
	if strings.TrimSpace(events) == "" {
		return true
	}
	evType = strings.ToLower(evType)
	for _, pat := range strings.FieldsFunc(strings.ToLower(events), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if pat == "*" || pat == evType {
			return true
		}
		prefix := strings.TrimSuffix(strings.TrimSuffix(pat, "*"), ".")
		if prefix != "" && strings.HasPrefix(evType, prefix+".") {
			return true
		}
	}
	return false
}

func (d *Dispatcher) deliver(ctx context.Context, t Target, evType string, payload []byte) {
	for attempt := 1; attempt <= d.maxAttempts; attempt++ {
		status, err := d.attempt(ctx, t, evType, payload)
		if err == nil && status >= 200 && status < 300 {
			return
		}
		retry := attempt < d.maxAttempts && (err != nil || retryableStatus(status))
		if err != nil {
			d.logger.Warn("webhook delivery failed", "id", t.ID, "url", t.URL, "event", evType, "attempt", attempt, "will_retry", retry, "err", err)
		} else {
			d.logger.Warn("webhook delivery rejected", "id", t.ID, "url", t.URL, "event", evType, "status", status, "attempt", attempt, "will_retry", retry)
		}
		if !retry {
			return
		}
		if err := d.sleepFn(ctx, d.baseBackoff<<(attempt-1)); err != nil {
			return
		}
	}
}

func retryableStatus(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout
}

func (d *Dispatcher) attempt(ctx context.Context, t Target, evType string, payload []byte) (int, error) {
	reqCtx, cancel := d.attemptCtx(ctx, t)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.URL, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Yass-Event", evType)
	if t.Secret != "" {
		mac := hmac.New(sha256.New, []byte(t.Secret))
		mac.Write(payload)
		req.Header.Set("X-Yass-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
