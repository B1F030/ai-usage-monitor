// SPDX-License-Identifier: SUL-1.0

//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var processLine = regexp.MustCompile(`^\s*(\d+)\s+(\d+)\s+(.*)$`)

func stopAgentStartup(paths installations) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if err := updateService("uninstall", "", "", home, "", nil); err != nil {
		return err
	}
	for _, dataDir := range paths.dataDirs {
		profile := serviceProfile(filepath.Join(dataDir, "ai-monitor-agent"))
		if profile == "" {
			continue
		}
		if err := updateService("uninstall", profile, "", home, "", nil); err != nil {
			return err
		}
	}
	return nil
}

func ownedAgentProcesses(known map[string]string) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "ps", "-ww", "-axo", "pid=,uid=,comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing local processes: %w", err)
	}
	var ids []int
	uid := strconv.Itoa(os.Getuid())
	for _, line := range strings.Split(string(output), "\n") {
		fields := processLine.FindStringSubmatch(line)
		if fields == nil || fields[2] != uid {
			continue
		}
		pid, _ := strconv.Atoi(fields[1])
		if pid <= 1 || pid == os.Getpid() {
			continue
		}
		file := fields[3]
		if runtime.GOOS == "linux" {
			file, err = os.Readlink("/proc/" + fields[1] + "/exe")
			if err != nil {
				continue
			}
			file = strings.TrimSuffix(file, " (deleted)")
		}
		if _, ok := known[file]; ok {
			ids = append(ids, pid)
		}
	}
	return ids, nil
}

func stopAgentProcesses(known map[string]string) error {
	ids, err := ownedAgentProcesses(known)
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, pid := range ids {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("stopping agent %d: %w", pid, err)
		}
	}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		ids, err = ownedAgentProcesses(known)
		if err != nil || len(ids) == 0 {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("an agent is still running; close its terminal or supervisor and retry")
}
