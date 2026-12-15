package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

func putFileScript(path string, mode uint32) (string, error) {
	if !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") || strings.ContainsAny(path, "'\n\x00") {
		return "", errors.New("the file path is not usable")
	}
	return fmt.Sprintf(`set -e
umask 077
p='%s'
d=$(dirname "$p")
mkdir -p "$d"
t=$(mktemp "$d/.put.XXXXXX")
trap 'rm -f "$t"' EXIT
cat > "$t"
chmod %o "$t"
mv -f "$t" "$p"
`, path, mode&0o777), nil
}

func (b *Backend) PutFile(ctx context.Context, id string, path string, mode uint32, content io.Reader) error {
	script, err := putFileScript(path, mode)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, b.cli, "exec", "-i", containerName(id), "/bin/sh", "-c", script)
	cmd.Stdin = content
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("put %s in %s: %w: %s", path, id, err, strings.TrimSpace(string(out)))
	}
	return nil
}
