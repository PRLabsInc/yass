package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// StartNgrok spawns the local `ngrok` CLI for localPort, waits for the public HTTPS URL,
// and tears down the process cleanly when ctx is canceled.
func StartNgrok(ctx context.Context, localPort int) (publicURL string, cleanup func(), err error) {
	ngrokBin, err := exec.LookPath("ngrok")
	if err != nil {
		return "", nil, fmt.Errorf("ngrok CLI not found in PATH (install ngrok or omit --public)")
	}

	cmd := exec.CommandContext(ctx, ngrokBin, "http", fmt.Sprintf("%d", localPort), "--log=stdout", "--log-format=json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, err
	}
	if err := cmd.Start(); err != nil {
		return "", nil, fmt.Errorf("start ngrok: %w", err)
	}

	stopFn := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}

	urlCh := make(chan string, 1)
	errCh := make(chan error, 1)

	go watchNgrokLog(stdout, urlCh, errCh)

	select {
	case u := <-urlCh:
		return u, stopFn, nil
	case e := <-errCh:
		stopFn()
		return "", nil, e
	case <-time.After(10 * time.Second):
		stopFn()
		return "", nil, fmt.Errorf("timed out waiting for ngrok public URL")
	case <-ctx.Done():
		stopFn()
		return "", nil, ctx.Err()
	}
}

func watchNgrokLog(log io.Reader, urlCh chan<- string, errCh chan<- error) {
	defer func() { _, _ = io.Copy(io.Discard, log) }()
	found := false
	sc := bufio.NewScanner(log)
	for sc.Scan() {
		if found {
			continue
		}
		var entry struct {
			Msg string `json:"msg"`
			URL string `json:"url"`
			Err string `json:"err"`
		}
		if json.Unmarshal(sc.Bytes(), &entry) != nil {
			continue
		}
		if strings.HasPrefix(entry.URL, "https://") {
			found = true
			select {
			case urlCh <- entry.URL:
			default:
			}
			continue
		}
		if entry.Err != "" && strings.Contains(strings.ToLower(entry.Err), "authtoken") {
			select {
			case errCh <- fmt.Errorf("ngrok error: %s", entry.Err):
			default:
			}
			return
		}
	}
	if found {
		return
	}
	select {
	case errCh <- fmt.Errorf("ngrok exited before returning a public URL"):
	default:
	}
}
