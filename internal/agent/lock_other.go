// SPDX-License-Identifier: SUL-1.0

//go:build !darwin && !linux && !dragonfly && !freebsd && !netbsd && !openbsd && !windows

package agent

import (
	"errors"
	"os"
)

func lockFile(*os.File) error {
	return errors.New("agent runner locking is unavailable on this platform")
}
