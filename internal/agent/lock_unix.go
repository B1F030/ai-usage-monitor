// SPDX-License-Identifier: SUL-1.0

//go:build darwin || linux || dragonfly || freebsd || netbsd || openbsd

package agent

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockFile(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
