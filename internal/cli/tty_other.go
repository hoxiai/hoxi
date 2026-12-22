//go:build !darwin && !freebsd && !openbsd && !netbsd && !linux && !windows

package cli

import (
	"context"
	"errors"
	"os"
	"time"
)

func isTTYFile(*os.File) bool {
	return false
}

func enterRawTTY(*os.File) (func(), error) {
	return nil, errors.New("raw tty unsupported on this platform")
}

func ttyColumns(*os.File) int {
	return 80
}

func waitFileReadable(ctx context.Context, _ *os.File, _ time.Duration) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	return true, nil
}
