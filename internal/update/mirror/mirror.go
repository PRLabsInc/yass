package mirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const (
	HeaderTimeout = 15 * time.Second
	StallTimeout  = 30 * time.Second
)

var ErrStalled = errors.New("the download stopped sending data")

type StatusError struct {
	Code int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.Code)
}

func NewClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: HeaderTimeout, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = HeaderTimeout
	tr.ResponseHeaderTimeout = HeaderTimeout
	return &http.Client{Transport: tr}
}

type watched struct {
	body    io.Reader
	timer   *time.Timer
	stall   time.Duration
	stalled *atomic.Bool
}

func (w *watched) Read(p []byte) (int, error) {
	w.timer.Reset(w.stall)
	n, err := w.body.Read(p)
	w.timer.Stop()
	if err != nil && err != io.EOF && w.stalled.Load() {
		return n, ErrStalled
	}
	return n, err
}

func Get(ctx context.Context, client *http.Client, base, name string, stall time.Duration, use func(io.Reader) error) error {
	if client == nil {
		client = NewClient()
	}
	if stall <= 0 {
		stall = StallTimeout
	}
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, strings.TrimRight(base, "/")+"/"+name, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &StatusError{Code: resp.StatusCode}
	}
	var stalled atomic.Bool
	timer := time.AfterFunc(stall, func() {
		stalled.Store(true)
		cancel()
	})
	defer timer.Stop()
	err = use(&watched{body: resp.Body, timer: timer, stall: stall, stalled: &stalled})
	if err != nil && stalled.Load() {
		return ErrStalled
	}
	return err
}
