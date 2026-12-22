//go:build !darwin && !freebsd && !openbsd && !netbsd && !linux && !windows

package cli

import (
	"errors"
	"os"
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
