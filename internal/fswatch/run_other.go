//go:build !linux

package fswatch

import (
	"context"
	"errors"
)

func Run(ctx context.Context, root, dir string) error {
	return errors.New("the change watcher runs on Linux only")
}
