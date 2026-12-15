package filecopy

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/PRLabsInc/yass/internal/protocol"
)

type Transfer interface {
	CopyIn(ctx context.Context, idOrName string, dir string, archive io.Reader) (*protocol.CopyResult, error)
	CopyOut(ctx context.Context, idOrName string, path string) (io.ReadCloser, error)
}

type Options struct {
	Excludes []string
	Stdin    io.Reader
	Stdout   io.Writer
}

type Summary struct {
	Files     int
	Skipped   int
	Direction string
	Target    string
}

type remote struct {
	sandbox string
	path    string
}

func parseRemote(s string) (remote, bool) {
	name, p, ok := strings.Cut(s, ":")
	if !ok || name == "" || strings.ContainsAny(name, `/\`) || !strings.HasPrefix(p, "/") {
		return remote{}, false
	}
	return remote{sandbox: name, path: p}, true
}

func Copy(ctx context.Context, t Transfer, src, dst string, opt Options) (Summary, error) {
	from, fromRemote := parseRemote(src)
	to, toRemote := parseRemote(dst)
	switch {
	case fromRemote && toRemote:
		return Summary{}, errors.New("copying between two sandboxes is not supported: copy to this machine first")
	case toRemote:
		return copyIn(ctx, t, src, to, opt)
	case fromRemote:
		return copyOut(ctx, t, from, dst, opt)
	}
	return Summary{}, errors.New("one side must be a sandbox path, written as <sandbox>:/absolute/path")
}

func copyIn(ctx context.Context, t Transfer, src string, to remote, opt Options) (Summary, error) {
	sum := Summary{Direction: "in"}
	pr, pw := io.Pipe()
	var dir string
	var pack func(w io.Writer) (int, int, error)
	if src == "-" {
		if opt.Stdin == nil {
			return sum, errors.New("no input to read the archive from")
		}
		dir = path.Clean(to.path)
		pack = func(w io.Writer) (int, int, error) { return 0, 0, gzipIfPlain(w, opt.Stdin) }
	} else {
		info, err := os.Stat(src)
		if err != nil {
			return sum, err
		}
		if info.IsDir() {
			dir = path.Clean(to.path)
			pack = func(w io.Writer) (int, int, error) { return packDir(w, src, opt.Excludes) }
		} else {
			name := path.Base(to.path)
			dir = path.Dir(path.Clean(to.path))
			if strings.HasSuffix(to.path, "/") {
				name = filepath.Base(src)
				dir = path.Clean(to.path)
			}
			pack = func(w io.Writer) (int, int, error) { return packFile(w, src, name) }
			to.path = path.Join(dir, name)
		}
	}
	sum.Target = to.sandbox + ":" + path.Clean(to.path)
	done := make(chan error, 1)
	go func() {
		files, skipped, err := pack(pw)
		sum.Files, sum.Skipped = files, skipped
		pw.CloseWithError(err)
		done <- err
	}()
	_, err := t.CopyIn(ctx, to.sandbox, dir, pr)
	pr.CloseWithError(errors.New("the copy ended"))
	packErr := <-done
	if err != nil {
		return sum, err
	}
	return sum, packErr
}

func copyOut(ctx context.Context, t Transfer, from remote, dst string, opt Options) (Summary, error) {
	sum := Summary{Direction: "out", Target: dst}
	body, err := t.CopyOut(ctx, from.sandbox, path.Clean(from.path))
	if err != nil {
		return sum, err
	}
	defer body.Close()
	if dst == "-" {
		if opt.Stdout == nil {
			return sum, errors.New("no output to write the archive to")
		}
		zr, err := gzip.NewReader(body)
		if err != nil {
			return sum, fmt.Errorf("read the archive: %w", err)
		}
		_, err = io.Copy(opt.Stdout, zr)
		return sum, err
	}
	files, skipped, target, err := unpack(body, dst)
	sum.Files, sum.Skipped = files, skipped
	if target != "" {
		sum.Target = target
	}
	return sum, err
}

func gzipIfPlain(w io.Writer, r io.Reader) error {
	br := bufio.NewReader(r)
	head, _ := br.Peek(2)
	if len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b {
		_, err := io.Copy(w, br)
		return err
	}
	zw := gzip.NewWriter(w)
	if _, err := io.Copy(zw, br); err != nil {
		return err
	}
	return zw.Close()
}

func excluded(rel string, patterns []string) bool {
	base := path.Base(rel)
	for _, p := range patterns {
		p = strings.TrimSuffix(filepath.ToSlash(p), "/")
		if p == "" {
			continue
		}
		if ok, _ := path.Match(p, base); ok {
			return true
		}
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
	}
	return false
}

func packDir(w io.Writer, src string, excludes []string) (int, int, error) {
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	files, skipped := 0, 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if excluded(rel, excludes) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		wrote, err := writeEntry(tw, p, rel, info)
		if err != nil {
			return err
		}
		if !wrote {
			skipped++
		} else if !info.IsDir() {
			files++
		}
		return nil
	})
	if err != nil {
		return files, skipped, err
	}
	if err := tw.Close(); err != nil {
		return files, skipped, err
	}
	return files, skipped, zw.Close()
}

func packFile(w io.Writer, src string, name string) (int, int, error) {
	info, err := os.Stat(src)
	if err != nil {
		return 0, 0, err
	}
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	if _, err := writeEntry(tw, src, name, info); err != nil {
		return 0, 0, err
	}
	if err := tw.Close(); err != nil {
		return 0, 0, err
	}
	return 1, 0, zw.Close()
}

func writeEntry(tw *tar.Writer, p string, name string, info fs.FileInfo) (bool, error) {
	mode := info.Mode()
	link := ""
	switch {
	case mode.IsRegular(), mode.IsDir():
	case mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(p)
		if err != nil {
			return false, err
		}
		link = target
	default:
		return false, nil
	}
	hdr, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return false, err
	}
	hdr.Name = name
	if info.IsDir() {
		hdr.Name = name + "/"
	}
	hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
	hdr.Mode = int64(mode.Perm())
	hdr.Format = tar.FormatPAX
	if err := tw.WriteHeader(hdr); err != nil {
		return false, err
	}
	if !mode.IsRegular() {
		return true, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if _, err := io.CopyN(tw, f, hdr.Size); err != nil {
		return false, fmt.Errorf("read %s: %w", p, err)
	}
	return true, nil
}

func entryName(name string) (string, bool) {
	name = strings.TrimPrefix(path.Clean(name), "./")
	if name == "." || name == "" {
		return "", true
	}
	return name, filepath.IsLocal(filepath.FromSlash(name))
}

func unpack(r io.Reader, dst string) (int, int, string, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return 0, 0, "", fmt.Errorf("read the archive: %w", err)
	}
	tr := tar.NewReader(zr)
	first, err := tr.Next()
	if err == io.EOF {
		return 0, 0, "", errors.New("the sandbox sent an empty archive")
	}
	if err != nil {
		return 0, 0, "", err
	}
	if name, _ := entryName(first.Name); name != "" && first.Typeflag != tar.TypeDir {
		return unpackFile(tr, first, dst)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return 0, 0, "", err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return 0, 0, "", err
	}
	defer root.Close()
	files, skipped := 0, 0
	for hdr := first; ; {
		wrote, err := unpackEntry(root, tr, hdr)
		if err != nil {
			return files, skipped, dst, err
		}
		if !wrote {
			skipped++
		} else if hdr.Typeflag != tar.TypeDir {
			files++
		}
		hdr, err = tr.Next()
		if err == io.EOF {
			return files, skipped, dst, nil
		}
		if err != nil {
			return files, skipped, dst, err
		}
	}
}

func unpackFile(tr *tar.Reader, hdr *tar.Header, dst string) (int, int, string, error) {
	if hdr.Typeflag != tar.TypeReg {
		return 0, 1, "", fmt.Errorf("%s is not a regular file or a directory, so it was not copied", hdr.Name)
	}
	target := dst
	if info, err := os.Stat(dst); strings.HasSuffix(dst, string(filepath.Separator)) || strings.HasSuffix(dst, "/") || (err == nil && info.IsDir()) {
		target = filepath.Join(dst, path.Base(hdr.Name))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, 0, "", err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(hdr.Mode).Perm())
	if err != nil {
		return 0, 0, "", err
	}
	if _, err := io.Copy(f, tr); err != nil {
		f.Close()
		return 0, 0, target, err
	}
	return 1, 0, target, f.Close()
}

func unpackEntry(root *os.Root, tr *tar.Reader, hdr *tar.Header) (bool, error) {
	name, ok := entryName(hdr.Name)
	if !ok {
		return false, fmt.Errorf("the archive has an entry outside the target folder: %q", hdr.Name)
	}
	if name == "" {
		return true, nil
	}
	local := filepath.FromSlash(name)
	perm := fs.FileMode(hdr.Mode).Perm()
	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := root.MkdirAll(local, 0o755); err != nil {
			return false, err
		}
		return true, root.Chmod(local, perm|0o700)
	case tar.TypeReg:
		if err := root.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return false, err
		}
		_ = root.Remove(local)
		f, err := root.OpenFile(local, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
		if err != nil {
			return false, err
		}
		if _, err := io.Copy(f, tr); err != nil {
			f.Close()
			return false, err
		}
		return true, f.Close()
	case tar.TypeSymlink:
		if path.IsAbs(hdr.Linkname) || !filepath.IsLocal(filepath.FromSlash(path.Join(path.Dir(name), hdr.Linkname))) {
			return false, nil
		}
		if err := root.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return false, err
		}
		_ = root.Remove(local)
		return true, root.Symlink(hdr.Linkname, local)
	case tar.TypeLink:
		old, ok := entryName(hdr.Linkname)
		if !ok || old == "" {
			return false, fmt.Errorf("the archive has a hard link outside the target folder: %q", hdr.Linkname)
		}
		if err := root.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return false, err
		}
		_ = root.Remove(local)
		return true, root.Link(filepath.FromSlash(old), local)
	}
	return false, nil
}
