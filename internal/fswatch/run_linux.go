//go:build linux

package fswatch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	treeMask       = unix.IN_CREATE | unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_ATTRIB | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW
	barrierMask    = unix.IN_CREATE | unix.IN_ONLYDIR
	barrierTimeout = 10 * time.Second
)

type watcher struct {
	fd   int
	root string
	dir  string
	t    *tracker
	gone chan struct{}

	mu        sync.Mutex
	wds       map[int]string
	paths     map[string]int
	barrierWd int
	waiters   map[string]chan struct{}
	seq       uint64
	failed    bool
}

func Run(ctx context.Context, root, dir string) error {
	if root == "" || dir == "" {
		return errors.New("root and dir are required")
	}
	root = filepath.Clean(root)
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a folder", root)
	}
	barrierDir := filepath.Join(dir, barrierDirName)
	if err := os.MkdirAll(barrierDir, 0o700); err != nil {
		return err
	}
	if line, _, err := call(dir, "ping"); err == nil && line == "pong" {
		return nil
	}
	_ = os.Remove(socketPath(dir))
	old := unix.Umask(0o077)
	ln, err := net.Listen("unix", socketPath(dir))
	unix.Umask(old)
	if err != nil {
		return err
	}
	defer ln.Close()

	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	w := &watcher{fd: fd, root: root, dir: dir, t: newTracker(), gone: make(chan struct{}), wds: map[int]string{}, paths: map[string]int{}, waiters: map[string]chan struct{}{}}
	bwd, err := unix.InotifyAddWatch(fd, barrierDir, barrierMask)
	if err != nil {
		return err
	}
	w.barrierWd = bwd
	go w.loop()
	if err := w.watchDir(""); err != nil {
		return err
	}
	w.addChildren("")
	w.t.setReady()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-w.gone:
			cancel()
		case <-ctx.Done():
		}
	}()
	serve(ctx, ln, w.t, w, cancel)
	return nil
}

func (w *watcher) abs(rel string) string {
	if rel == "" {
		return w.root
	}
	return filepath.Join(w.root, filepath.FromSlash(rel))
}

func (w *watcher) watchDir(rel string) error {
	wd, err := unix.InotifyAddWatch(w.fd, w.abs(rel), treeMask)
	if err != nil {
		return err
	}
	w.mu.Lock()
	if old, ok := w.paths[rel]; ok && old != wd {
		delete(w.wds, old)
	}
	w.wds[wd] = rel
	w.paths[rel] = wd
	w.mu.Unlock()
	return nil
}

func (w *watcher) fail() {
	w.mu.Lock()
	w.failed = true
	w.mu.Unlock()
	w.t.invalidate()
}

func (w *watcher) addTree(rel string) {
	if err := w.watchDir(rel); err != nil {
		if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.ENOMEM) {
			w.fail()
		}
		return
	}
	w.addChildren(rel)
}

func (w *watcher) addChildren(rel string) {
	entries, err := os.ReadDir(w.abs(rel))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == ".git" {
			continue
		}
		w.addTree(path.Join(rel, e.Name()))
	}
}

func (w *watcher) dropTree(rel string) {
	w.mu.Lock()
	var drop []int
	for p, wd := range w.paths {
		if p == rel || strings.HasPrefix(p, rel+"/") {
			drop = append(drop, wd)
			delete(w.paths, p)
			delete(w.wds, wd)
		}
	}
	w.mu.Unlock()
	for _, wd := range drop {
		_, _ = unix.InotifyRmWatch(w.fd, uint32(wd))
	}
}

func (w *watcher) loop() {
	buf := make([]byte, 256*1024)
	for {
		n, err := unix.Read(w.fd, buf)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			close(w.gone)
			return
		}
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			size := unix.SizeofInotifyEvent + int(ev.Len)
			name := ""
			if ev.Len > 0 && off+size <= n {
				name = strings.TrimRight(string(buf[off+unix.SizeofInotifyEvent:off+size]), "\x00")
			}
			off += size
			if w.handle(int(ev.Wd), ev.Mask, name) {
				close(w.gone)
				return
			}
		}
	}
}

func (w *watcher) handle(wd int, mask uint32, name string) bool {
	if mask&unix.IN_Q_OVERFLOW != 0 {
		w.t.invalidate()
		return false
	}
	if wd == w.barrierWd {
		w.mu.Lock()
		if ch, ok := w.waiters[name]; ok {
			close(ch)
			delete(w.waiters, name)
		}
		w.mu.Unlock()
		return false
	}
	w.mu.Lock()
	dir, known := w.wds[wd]
	if mask&unix.IN_IGNORED != 0 && known {
		delete(w.wds, wd)
		if w.paths[dir] == wd {
			delete(w.paths, dir)
		}
	}
	w.mu.Unlock()
	if !known || mask&unix.IN_IGNORED != 0 {
		return false
	}
	if name == "" {
		return dir == "" && mask&(unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0
	}
	if name == ".git" {
		return false
	}
	rel := path.Join(dir, name)
	if name == ".gitignore" {
		w.t.invalidate()
	}
	if mask&unix.IN_ISDIR != 0 {
		switch {
		case mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0:
			w.addTree(rel)
		case mask&unix.IN_MOVED_FROM != 0:
			w.dropTree(rel)
		case mask&unix.IN_DELETE != 0:
		default:
			return false
		}
	}
	w.t.mark(rel)
	return false
}

func (w *watcher) barrier() error {
	w.mu.Lock()
	if w.failed {
		w.mu.Unlock()
		return errors.New("the watcher ran out of watches")
	}
	w.seq++
	name := fmt.Sprintf("b%d", w.seq)
	ch := make(chan struct{})
	w.waiters[name] = ch
	w.mu.Unlock()

	file := filepath.Join(w.dir, barrierDirName, name)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err == nil {
		f.Close()
		defer os.Remove(file)
	}
	if err != nil {
		w.mu.Lock()
		delete(w.waiters, name)
		w.mu.Unlock()
		return err
	}
	timer := time.NewTimer(barrierTimeout)
	defer timer.Stop()
	select {
	case <-ch:
		return nil
	case <-w.gone:
		return errors.New("the watcher stopped")
	case <-timer.C:
		w.mu.Lock()
		delete(w.waiters, name)
		w.mu.Unlock()
		return errors.New("the watcher did not catch up in time")
	}
}
