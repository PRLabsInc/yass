package webhooks_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/webhooks"
)

func TestWebhookHMACSignatureDelivery(t *testing.T) {
	const secret = "whsec_test_123"
	gotSig := make(chan string, 1)
	gotBody := make(chan []byte, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotSig <- r.Header.Get("X-Yass-Signature")
		gotBody <- b
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := webhooks.NewDispatcher(func(ctx context.Context) ([]webhooks.Target, error) {
		return []webhooks.Target{{ID: "yw_1", URL: srv.URL, Secret: secret, Events: "*"}}, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	d.Dispatch(protocol.Event{ID: "ev_1", Type: "sandbox.created", SandboxID: "yx_1", Timestamp: time.Now().UTC()})

	select {
	case sig := <-gotSig:
		body := <-gotBody
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if sig != want {
			t.Fatalf("signature mismatch: got %s, want %s", sig, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for webhook delivery")
	}
}
