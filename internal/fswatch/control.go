package fswatch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	socketName     = "sock"
	barrierDirName = "barrier"
	dialTimeout    = 2 * time.Second
	replyTimeout   = 20 * time.Second
)

type source interface {
	barrier() error
}

func socketPath(dir string) string { return filepath.Join(dir, socketName) }

func serve(ctx context.Context, ln net.Listener, t *tracker, src source, stop func()) {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(conn, t, src, stop)
	}
}

func handle(conn net.Conn, t *tracker, src source, stop func()) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(replyTimeout))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	arg := uint64(0)
	if len(fields) > 1 {
		arg, _ = strconv.ParseUint(fields[1], 10, 64)
	}
	switch fields[0] {
	case "begin":
		if err := src.barrier(); err != nil {
			t.invalidate()
		}
		state, token, paths := t.begin()
		w := bufio.NewWriter(conn)
		fmt.Fprintf(w, "%s %d %d\n", state, token, len(paths))
		for _, p := range paths {
			w.WriteString(p)
			w.WriteByte(0)
		}
		w.Flush()
	case "ack":
		fmt.Fprintf(conn, "%t\n", t.ack(arg))
	case "scanned":
		fmt.Fprintf(conn, "%t\n", t.scanned(arg))
	case "invalidate":
		t.invalidate()
		fmt.Fprintln(conn, "true")
	case "ping":
		fmt.Fprintln(conn, "pong")
	case "stop":
		fmt.Fprintln(conn, "true")
		stop()
	}
}

func call(dir, request string) (string, []byte, error) {
	conn, err := net.DialTimeout("unix", socketPath(dir), dialTimeout)
	if err != nil {
		return "", nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(replyTimeout))
	if _, err := io.WriteString(conn, request+"\n"); err != nil {
		return "", nil, err
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	if err != nil {
		return "", nil, err
	}
	rest, err := io.ReadAll(r)
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(line), rest, nil
}

func begin(dir string) (state string, token uint64, paths []string, err error) {
	line, rest, err := call(dir, "begin")
	if err != nil {
		return "", 0, nil, err
	}
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return "", 0, nil, errors.New("the watcher gave an unreadable answer")
	}
	token, _ = strconv.ParseUint(fields[1], 10, 64)
	want, _ := strconv.Atoi(fields[2])
	paths = splitNul(rest)
	if len(paths) != want {
		return "", 0, nil, errors.New("the watcher's answer was cut short")
	}
	return fields[0], token, paths, nil
}

func confirm(dir, verb string, token uint64) bool {
	line, _, err := call(dir, verb+" "+strconv.FormatUint(token, 10))
	return err == nil && line == "true"
}

func StageFromWatcher(ctx context.Context, dir string, g Git) string {
	state, token, paths, err := begin(dir)
	if err != nil {
		return "nowatch"
	}
	if state == "ok" {
		if len(paths) == 0 {
			confirm(dir, "ack", token)
			return "clean"
		}
		changed, serr := Stage(ctx, g, paths)
		if serr == nil && confirm(dir, "ack", token) {
			if changed {
				return "staged"
			}
			return "clean"
		}
		confirm(dir, "invalidate", 0)
		state, token, _, err = begin(dir)
		if err != nil {
			return "nowatch"
		}
	}
	if state == "rescan" {
		return "rescan " + strconv.FormatUint(token, 10)
	}
	return "rescan 0"
}

func Main(args []string) int {
	if len(args) == 0 {
		return 2
	}
	opts := map[string]string{}
	var rest []string
	for i := 1; i < len(args); i++ {
		if strings.HasPrefix(args[i], "--") && i+1 < len(args) {
			opts[strings.TrimPrefix(args[i], "--")] = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	dir := opts["dir"]
	if dir == "" {
		return 2
	}
	switch args[0] {
	case "run":
		if err := Run(context.Background(), opts["root"], dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "stage":
		fmt.Println(StageFromWatcher(context.Background(), dir, Git{Dir: opts["git"], WorkTree: opts["root"]}))
		return 0
	case "scanned", "ack":
		if len(rest) != 1 {
			return 2
		}
		token, _ := strconv.ParseUint(rest[0], 10, 64)
		confirm(dir, args[0], token)
		return 0
	case "invalidate":
		confirm(dir, "invalidate", 0)
		return 0
	case "stop":
		confirm(dir, "stop", 0)
		_ = os.RemoveAll(dir)
		return 0
	case "ping":
		if line, _, err := call(dir, "ping"); err != nil || line != "pong" {
			return 1
		}
		return 0
	}
	return 2
}
