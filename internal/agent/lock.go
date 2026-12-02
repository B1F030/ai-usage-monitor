// SPDX-License-Identifier: SUL-1.0

package agent

import (
	"fmt"
	"os"
	"path/filepath"
)

// LockRunner allows one process to own a local runtime directory at a time.
func LockRunner(dir string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(dir, "runner.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("locking agent state (another runner may be active): %w", err)
	}
	return file, nil
}
