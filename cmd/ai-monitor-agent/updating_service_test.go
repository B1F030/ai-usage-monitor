// SPDX-License-Identifier: SUL-1.0

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/B1F030/ai-usage-monitor/internal/agentupdate"
)

func TestMain(m *testing.M) {
	if os.Getenv("AICM_TEST_UPDATER_WORKER") == "1" && len(os.Args) == 2 && os.Args[1] == "service-worker" {
		exe, err := os.Executable()
		if err != nil || filepath.Base(filepath.Dir(exe)) == "12" {
			os.Exit(1)
		}
		_, _ = fmt.Fprintln(os.Stdout, readyMessage)
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestAgentUpdateCommitsReadyWorkerAndKeepsItAfterFailure(t *testing.T) {
	t.Setenv("AICM_TEST_UPDATER_WORKER", "1")
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	u := updatingService{
		launcher: exe, dataDir: dataDir, updatesDir: filepath.Join(dataDir, updateDirectory),
		installed: 10, stderr: io.Discard,
	}
	for _, seq := range []uint64{11, 12} {
		dir := releaseDir(u.updatesDir, seq)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, agentupdate.ExecutableName()), binary, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := u.save(updateState{Attempted: 11}); err != nil {
		t.Fatal(err)
	}
	worker, err := u.trial(t.Context(), agentupdate.Release{Sequence: 11})
	if err != nil {
		t.Fatal(err)
	}
	worker.stop()
	next := u.state
	next.Attempted = 12
	if err := u.save(next); err != nil {
		t.Fatal(err)
	}
	if _, err := u.trial(t.Context(), agentupdate.Release{Sequence: 12}); err == nil {
		t.Fatal("worker that crashed before becoming ready was accepted")
	}
	state, err := readUpdateState(u.updatesDir)
	if err != nil || state != (updateState{Active: 11, Attempted: 12}) {
		t.Fatalf("expected to keep release 11 and skip retrying 12, got %+v, %v", state, err)
	}
	u.prune()
	if _, err := os.Stat(u.binary(12)); !os.IsNotExist(err) {
		t.Fatal("failed upgrade was not cleaned up")
	}
	if _, err := os.Stat(u.binary(11)); err != nil {
		t.Fatal("working release is missing", err)
	}
}
