package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

func filesRequest(t *testing.T, method, url string, body []byte) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func TestPutFilesStreamsPastTheBodyCapAndRecordsAStep(t *testing.T) {
	payload := make([]byte, 3<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var gotDir string
	var got []byte
	mb := &runtime.MockBackend{CopyInFunc: func(ctx context.Context, id, dir string, r io.Reader) error {
		gotDir = dir
		b, err := io.ReadAll(r)
		got = b
		return err
	}}
	env := newPlaybackEnv(t, mb)
	env.create(t, "box")

	resp := filesRequest(t, http.MethodPut, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace%2Fapp", payload)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	var res protocol.CopyResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatal(err)
	}
	if res.Path != "/workspace/app" || res.Bytes != int64(len(payload)) || gotDir != "/workspace/app" || !bytes.Equal(got, payload) {
		t.Fatalf("result %+v dir %q bytes %d", res, gotDir, len(got))
	}

	pb := env.playback(t, "box", "")
	if len(pb.Steps) != 1 || pb.Steps[0].Command != "yass cp → /workspace/app" || pb.Steps[0].ExitCode != 0 || pb.Steps[0].Status != "ok" {
		t.Fatalf("playback steps = %+v", pb.Steps)
	}
}

func TestExecBodyCapStillApplies(t *testing.T) {
	env := newPlaybackEnv(t, &runtime.MockBackend{})
	env.create(t, "box")
	resp := filesRequest(t, http.MethodPost, env.ts.URL+"/v1/sandboxes/box/exec", make([]byte, 2<<20))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestPutFilesReportsAFailedUnpack(t *testing.T) {
	mb := &runtime.MockBackend{CopyInFunc: func(ctx context.Context, id, dir string, r io.Reader) error {
		_, _ = io.Copy(io.Discard, r)
		return errors.New("unpack into /workspace: exit status 2: tar: short read")
	}}
	env := newPlaybackEnv(t, mb)
	env.create(t, "box")
	resp := filesRequest(t, http.MethodPut, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace", []byte("not an archive"))
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(raw), "short read") {
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
}

func TestGetFilesStreamsTheArchive(t *testing.T) {
	var gotPath string
	mb := &runtime.MockBackend{CopyOutFunc: func(ctx context.Context, id, p string, w io.Writer) error {
		gotPath = p
		_, err := w.Write([]byte("archive-bytes"))
		return err
	}}
	env := newPlaybackEnv(t, mb)
	env.create(t, "box")
	resp := filesRequest(t, http.MethodGet, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace%2Fout", nil)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(raw) != "archive-bytes" || gotPath != "/workspace/out" || resp.Header.Get("Content-Type") != "application/gzip" {
		t.Fatalf("status %d type %q body %q path %q", resp.StatusCode, resp.Header.Get("Content-Type"), raw, gotPath)
	}
	if pb := env.playback(t, "box", ""); len(pb.Steps) != 0 {
		t.Fatalf("a copy out was recorded as a step: %+v", pb.Steps)
	}
}

func TestGetFilesSaysWhenThePathIsMissing(t *testing.T) {
	env := newPlaybackEnv(t, &runtime.MockBackend{})
	env.create(t, "box")
	resp := filesRequest(t, http.MethodGet, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace%2Fnope", nil)
	defer resp.Body.Close()
	var apiErr protocol.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&apiErr)
	if resp.StatusCode != http.StatusNotFound || apiErr.Code != "path_not_found" || !strings.Contains(apiErr.Error, "/workspace/nope") {
		t.Fatalf("status %d err %+v", resp.StatusCode, apiErr)
	}
}

func TestGetFilesCutsTheStreamWhenPackingFailsHalfway(t *testing.T) {
	mb := &runtime.MockBackend{CopyOutFunc: func(ctx context.Context, id, p string, w io.Writer) error {
		if _, err := w.Write(bytes.Repeat([]byte("x"), 64<<10)); err != nil {
			return err
		}
		if f, ok := w.(interface{ Flush() }); ok {
			f.Flush()
		}
		return errors.New("pack /workspace: exit status 2")
	}}
	env := newPlaybackEnv(t, mb)
	env.create(t, "box")
	resp := filesRequest(t, http.MethodGet, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace", nil)
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("a half-sent archive was delivered as complete")
	}
}

func TestFilesNeedAnAbsolutePathARunningSandboxAndASupportedRuntime(t *testing.T) {
	env := newPlaybackEnv(t, &runtime.MockBackend{})
	env.create(t, "box")
	for _, q := range []string{"", "?path=relative", "?path=%2Fa%0Ab"} {
		resp := filesRequest(t, http.MethodPut, env.ts.URL+"/v1/sandboxes/box/files"+q, []byte("x"))
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%q: status %d", q, resp.StatusCode)
		}
	}
	resp := filesRequest(t, http.MethodGet, env.ts.URL+"/v1/sandboxes/missing/files?path=%2Fworkspace", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing sandbox: status %d", resp.StatusCode)
	}

	stop := doAuthed(t, "POST", env.ts.URL+"/v1/sandboxes/box/stop", nil)
	stop.Body.Close()
	for _, method := range []string{http.MethodPut, http.MethodGet} {
		resp := filesRequest(t, method, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace", []byte("x"))
		var apiErr protocol.ErrorResponse
		_ = json.NewDecoder(resp.Body).Decode(&apiErr)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict || apiErr.Code != "not_running" {
			t.Fatalf("%s on a stopped sandbox: status %d %+v", method, resp.StatusCode, apiErr)
		}
	}

	bare := newPlaybackEnvWith(t, struct{ runtime.Backend }{&runtime.MockBackend{}})
	bare.create(t, "box")
	resp = filesRequest(t, http.MethodPut, bare.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace", []byte("x"))
	var apiErr protocol.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&apiErr)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented || apiErr.Code != "not_supported" {
		t.Fatalf("unsupported runtime: status %d %+v", resp.StatusCode, apiErr)
	}
}

func TestFilesRequireTheToken(t *testing.T) {
	env := newPlaybackEnv(t, &runtime.MockBackend{})
	env.create(t, "box")
	req, _ := http.NewRequest(http.MethodPut, env.ts.URL+"/v1/sandboxes/box/files?path=%2Fworkspace", strings.NewReader("x"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
