package tunnel

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type countingReader struct {
	src  io.Reader
	read int
	eof  bool
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.src.Read(p)
	c.read += n
	if err == io.EOF {
		c.eof = true
	}
	return n, err
}

func TestNgrokLogIsDrainedAfterTheURL(t *testing.T) {
	later := strings.Repeat(`{"lvl":"info","msg":"request","url":"https://later.example.test"}`+"\n", 4096)
	log := `{"lvl":"info","msg":"starting"}` + "\nnot json\n" + `{"msg":"started tunnel","url":"https://first.example.test"}` + "\n" + later
	src := &countingReader{src: strings.NewReader(log)}
	urlCh := make(chan string, 1)
	errCh := make(chan error, 1)
	watchNgrokLog(src, urlCh, errCh)
	if got := <-urlCh; got != "https://first.example.test" {
		t.Fatalf("url = %q", got)
	}
	if !src.eof || src.read != len(log) {
		t.Fatalf("the log must be read to the end so ngrok never blocks on a full pipe: read %d of %d bytes", src.read, len(log))
	}
	if len(errCh) != 0 || len(urlCh) != 0 {
		t.Fatalf("no error and no second URL expected, got %d errors, %d URLs", len(errCh), len(urlCh))
	}
}

func TestNgrokLogIsDrainedPastAnOverlongLine(t *testing.T) {
	log := `{"msg":"started tunnel","url":"https://first.example.test"}` + "\n" + strings.Repeat("x", 256*1024) + "\n" + strings.Repeat("tail\n", 1024)
	src := &countingReader{src: strings.NewReader(log)}
	urlCh := make(chan string, 1)
	errCh := make(chan error, 1)
	watchNgrokLog(src, urlCh, errCh)
	if !src.eof || src.read != len(log) || len(urlCh) != 1 || len(errCh) != 0 {
		t.Fatalf("a line too long to scan must not stop the drain: read %d of %d bytes, eof=%v", src.read, len(log), src.eof)
	}
}

func TestNgrokLogReportsFailures(t *testing.T) {
	urlCh := make(chan string, 1)
	errCh := make(chan error, 1)
	src := &countingReader{src: strings.NewReader(`{"err":"ERR_NGROK_4018: authtoken required"}` + "\n" + `{"msg":"bye"}` + "\n")}
	watchNgrokLog(src, urlCh, errCh)
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "authtoken") {
		t.Fatalf("err = %v", err)
	}
	if !src.eof {
		t.Fatal("the log must still be drained after an error")
	}

	watchNgrokLog(strings.NewReader(`{"msg":"starting"}`+"\n"), urlCh, errCh)
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "exited before") {
		t.Fatalf("err = %v", err)
	}
}

func fakeNgrok(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ngrok"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
}

func TestStartNgrokKeepsReadingAChattyProcess(t *testing.T) {
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	done := filepath.Join(dir, "done")
	fakeNgrok(t, `echo "$@" > `+args+`
echo '{"msg":"started tunnel","url":"https://chatty.example.test"}'
i=0
while [ $i -lt 4096 ]; do
  echo '{"lvl":"info","msg":"request handled 0123456789012345678901234567890123456789012345678901234567890123456789"}'
  i=$((i+1))
done
echo finished > `+done+`
`)
	if out, err := exec.Command("mkfifo", done).CombinedOutput(); err != nil {
		t.Skipf("mkfifo unavailable: %v (%s)", err, out)
	}
	fifo, err := os.OpenFile(done, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fifo.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	url, cleanup, err := StartNgrok(ctx, 8443)
	if err != nil || url != "https://chatty.example.test" {
		t.Fatalf("StartNgrok = %q, %v", url, err)
	}
	defer cleanup()
	line, err := bufio.NewReader(fifo).ReadString('\n')
	if err != nil || line != "finished\n" {
		t.Fatalf("ngrok was blocked on its log pipe and never finished: %q, %v", line, err)
	}
	if raw, _ := os.ReadFile(args); string(raw) != "http 8443 --log=stdout --log-format=json\n" {
		t.Fatalf("args = %q", raw)
	}
}

func TestStartNgrokFailures(t *testing.T) {
	fakeNgrok(t, `echo '{"err":"authtoken missing"}'`+"\n")
	if _, _, err := StartNgrok(t.Context(), 1); err == nil || !strings.Contains(err.Error(), "authtoken") {
		t.Fatalf("err = %v", err)
	}
	fakeNgrok(t, "exit 0\n")
	if _, _, err := StartNgrok(t.Context(), 1); err == nil || !strings.Contains(err.Error(), "exited before") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, _, err := StartNgrok(t.Context(), 1); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
}
