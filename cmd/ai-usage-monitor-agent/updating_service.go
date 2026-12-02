// SPDX-License-Identifier: SUL-1.0

package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/agentupdate"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

const updateDirectory = "agent-updates"
const readyMessage = "agent-ready"

type updateState struct {
	Active    uint64 `json:"active"`
	Previous  uint64 `json:"previous"`
	Attempted uint64 `json:"attempted"`
}

type updatingService struct {
	launcher, dataDir, updatesDir string
	installed                     uint64
	source                        *agentupdate.Client
	state                         updateState
	stderr                        io.Writer
}

func serviceRunner(executable string) string {
	if (version.AgentUpdateKey != "" || version.AgentUpdateRepository != "") && serviceProfile(executable) != "" {
		return "service-run"
	}
	return "run"
}

func runManagedService(stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := managedService(ctx, stderr); err != nil {
		fmt.Fprintln(stderr, "service-run:", err)
		return 1
	}
	return 0
}

func managedService(ctx context.Context, stderr io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating Agent launcher: %w", err)
	}
	if serviceRunner(exe) != "service-run" {
		return runUnmanagedFallback(ctx, stderr)
	}
	key, err := base64.StdEncoding.Strict().DecodeString(version.AgentUpdateKey)
	sequence, sequenceErr := strconv.ParseUint(version.AgentReleaseSequence, 10, 64)
	if err != nil || sequenceErr != nil || sequence == 0 {
		fmt.Fprintln(stderr, "Agent update trust configuration is invalid")
		return runUnmanagedFallback(ctx, stderr)
	}
	dataDir := filepath.Dir(exe)
	source, err := agent.UpdateClient(dataDir, ed25519.PublicKey(key), version.AgentUpdateRepository)
	if err != nil {
		fmt.Fprintln(stderr, "Agent updates unavailable:", err)
		return runUnmanagedFallback(ctx, stderr)
	}
	u := updatingService{
		launcher: exe, dataDir: dataDir, updatesDir: filepath.Join(dataDir, updateDirectory),
		installed: sequence, source: source, stderr: stderr,
	}
	if err := checkOwnedPath(u.updatesDir); err != nil {
		fmt.Fprintln(stderr, "Agent updates paused:", err)
		return runUnmanagedFallback(ctx, stderr)
	}
	if err := os.MkdirAll(u.updatesDir, 0700); err != nil {
		fmt.Fprintln(stderr, "Agent updates paused:", err)
		return runUnmanagedFallback(ctx, stderr)
	}
	lock, err := agent.LockRunner(u.updatesDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	u.state, err = readUpdateState(u.updatesDir)
	if err != nil {
		fmt.Fprintln(stderr, "Agent updates paused:", err)
		return runUnmanagedFallback(ctx, stderr)
	}
	u.prune()
	return u.supervise(ctx)
}

func runUnmanagedFallback(ctx context.Context, stderr io.Writer) error {
	if runReporting(ctx, enrollFlags{}, stderr, nil) != 0 {
		return errors.New("reporting stopped")
	}
	return nil
}

func readUpdateState(dir string) (updateState, error) {
	var state updateState
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("opening Agent update directory: %w", err)
	}
	defer root.Close()
	raw, err := root.ReadFile("state.json")
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("reading Agent update state: %w", err)
	}
	if json.Unmarshal(raw, &state) != nil || state.Attempted < state.Active ||
		(state.Previous != 0 && state.Previous >= state.Active) {
		return updateState{}, errors.New("invalid Agent update state")
	}
	return state, nil
}

func (u *updatingService) save(state updateState) error {
	body, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encoding Agent update state: %w", err)
	}
	if err := writeSetupFile(filepath.Join(u.updatesDir, "state.json"), body, 0600); err != nil {
		return fmt.Errorf("saving Agent update state: %w", err)
	}
	u.state = state
	return nil
}

func releaseDir(updatesDir string, seq uint64) string {
	return filepath.Join(updatesDir, strconv.FormatUint(seq, 10))
}

func (u *updatingService) binary(seq uint64) string {
	if seq <= u.installed {
		return u.launcher
	}
	return filepath.Join(releaseDir(u.updatesDir, seq), agentupdate.ExecutableName())
}

func (u *updatingService) prune() {
	entries, _ := os.ReadDir(u.updatesDir)
	for _, entry := range entries {
		n, err := strconv.ParseUint(entry.Name(), 10, 64)
		oldVersion := err == nil && (n <= u.installed || (n != u.state.Active && n != u.state.Previous))
		if oldVersion || strings.HasPrefix(entry.Name(), ".stage-") {
			_ = os.RemoveAll(filepath.Join(u.updatesDir, entry.Name()))
		}
	}
}

func (u *updatingService) stage(ctx context.Context) (agentupdate.Release, error) {
	release, err := u.source.Latest(ctx)
	if err != nil || release.Sequence <= max(u.installed, u.state.Attempted) {
		return agentupdate.Release{}, err
	}
	dir, err := os.MkdirTemp(u.updatesDir, ".stage-")
	if err != nil {
		return agentupdate.Release{}, fmt.Errorf("staging Agent update: %w", err)
	}
	defer os.RemoveAll(dir)
	exe, err := u.source.Stage(ctx, release, dir)
	if err != nil {
		return agentupdate.Release{}, err
	}
	if err := checkReleaseBinary(ctx, exe, release); err != nil {
		return agentupdate.Release{}, err
	}
	target := releaseDir(u.updatesDir, release.Sequence)
	if err := os.Rename(dir, target); err != nil {
		return agentupdate.Release{}, fmt.Errorf("preparing Agent release directory: %w", err)
	}
	next := u.state
	next.Attempted = release.Sequence
	if err := u.save(next); err != nil {
		_ = os.RemoveAll(target)
		return agentupdate.Release{}, err
	}
	return release, nil
}

func checkReleaseBinary(ctx context.Context, executable string, release agentupdate.Release) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, executable, "release-version").Output() //nolint:gosec // binary passed signature and SHA-256 validation
	if err != nil || strings.TrimSpace(string(out)) != fmt.Sprintf("%s %d", release.Version, release.Sequence) {
		return errors.New("verified Agent archive does not contain the expected version")
	}
	return nil
}

// A failed trial never becomes active. Recording Attempted before starting it
// also prevents rebooting the device into a loop with the same bad release.
func (u *updatingService) trial(ctx context.Context, release agentupdate.Release) (*serviceWorker, error) {
	worker, err := startServiceWorker(u.binary(release.Sequence), u.dataDir, u.stderr)
	if err != nil {
		return nil, err
	}
	if err := worker.waitReady(ctx, time.Minute); err != nil {
		worker.stop()
		return nil, err
	}
	state := u.state
	state.Previous = state.Active
	if state.Previous <= u.installed {
		state.Previous = 0
	}
	state.Active = release.Sequence
	if err := u.save(state); err != nil {
		worker.stop()
		return nil, err
	}
	return worker, nil
}

func (u *updatingService) restorePrevious() error {
	state := u.state
	state.Active, state.Previous = state.Previous, 0
	fmt.Fprintln(u.stderr, "Restoring the previous Agent release")
	return u.save(state)
}

func (u *updatingService) supervise(ctx context.Context) error {
	var worker *serviceWorker
	var ready <-chan struct{}
	var healthy, hasChecked bool
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	defer func() {
		if worker != nil {
			worker.stop()
		}
	}()

	for ctx.Err() == nil {
		if worker == nil {
			next, err := startServiceWorker(u.binary(u.state.Active), u.dataDir, u.stderr)
			if err != nil {
				if u.state.Active <= u.installed {
					return err
				}
				if err := u.restorePrevious(); err != nil {
					return err
				}
				continue
			}
			worker, ready, healthy = next, next.ready, false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ready:
			healthy, ready = true, nil
			if !hasChecked {
				timer.Reset(5 * time.Second)
			}
		case <-worker.done:
			if ctx.Err() != nil {
				return nil
			}
			if healthy || u.state.Active <= u.installed {
				return worker.exitError("Agent worker stopped")
			}
			if err := u.restorePrevious(); err != nil {
				return err
			}
			worker = nil
		case <-timer.C:
			timer.Reset(30*time.Minute + time.Duration(rand.IntN(300))*time.Second) //nolint:gosec // scheduling jitter only
			if !healthy {
				continue
			}
			hasChecked = true
			u.prune()
			release, err := u.stage(ctx)
			if err != nil {
				fmt.Fprintln(u.stderr, "Agent update check failed:", err)
				continue
			}
			if release.Sequence == 0 || ctx.Err() != nil {
				continue
			}
			worker.stop()
			worker, err = u.trial(ctx, release)
			ready, healthy = nil, worker != nil
			if err != nil {
				fmt.Fprintf(u.stderr, "Agent %s did not start; keeping the previous release: %v\n", release.Version, err)
			} else {
				fmt.Fprintf(u.stderr, "Agent updated to %s\n", release.Version)
			}
			u.prune()
		}
	}
	return nil
}

type serviceWorker struct {
	cmd   *exec.Cmd
	input *os.File
	ready chan struct{}
	done  chan struct{}
	err   error
}

func startServiceWorker(executable, dataDir string, stderr io.Writer) (*serviceWorker, error) {
	input, write, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("opening Agent worker control pipe: %w", err)
	}
	output, report, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		_ = write.Close()
		return nil, fmt.Errorf("opening Agent worker readiness pipe: %w", err)
	}
	defer input.Close()
	defer report.Close()
	// The worker's stdin closes when its supervisor stops, including when the
	// OS kills a login task. It never inherits a handle to the write end.
	cmd := exec.Command(executable, "service-worker") //nolint:gosec,noctx // selected managed binary, stopped through stdin
	cmd.Env = append(os.Environ(), "AICM_AGENT_DATA="+dataDir)
	cmd.Dir = dataDir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, report, stderr
	if err := cmd.Start(); err != nil {
		_ = write.Close()
		_ = output.Close()
		return nil, fmt.Errorf("starting Agent worker: %w", err)
	}
	worker := &serviceWorker{cmd: cmd, input: write, ready: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer output.Close()
		line := bufio.NewScanner(output)
		if line.Scan() && line.Text() == readyMessage {
			close(worker.ready)
		}
	}()
	go func() {
		worker.err = cmd.Wait()
		close(worker.done)
	}()
	return worker, nil
}

func (w *serviceWorker) waitReady(ctx context.Context, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-w.ready:
		select {
		case <-w.done:
			return w.exitError("Agent worker exited during startup")
		default:
			return nil
		}
	case <-w.done:
		return w.exitError("Agent worker exited during startup")
	case <-timer.C:
		return errors.New("updated Agent did not authenticate to the Hub in time")
	case <-ctx.Done():
		return fmt.Errorf("upgrade canceled: %w", ctx.Err())
	}
}

func (w *serviceWorker) exitError(message string) error {
	if w.err == nil {
		return errors.New(message)
	}
	return fmt.Errorf("%s: %w", message, w.err)
}

func (w *serviceWorker) stop() {
	_ = w.input.Close()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
		_ = w.cmd.Process.Kill()
		<-w.done
	}
}

func runServiceWorker(stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		stop()
	}()
	return runReporting(ctx, enrollFlags{}, stderr, func() { _, _ = fmt.Fprintln(stdout, readyMessage) })
}

// The paths saved in Claude Code and Antigravity continue to point to the
// launcher. Forward only the existing statusline callback to the active build.
func runUpdatedStatusline(command string, stdout, stderr io.Writer) (int, bool) {
	executable, err := os.Executable()
	if err != nil || serviceRunner(executable) != "service-run" {
		return 0, false
	}
	installed, err := strconv.ParseUint(version.AgentReleaseSequence, 10, 64)
	if err != nil {
		return 0, false
	}
	dataDir := filepath.Dir(executable)
	dir := filepath.Join(dataDir, updateDirectory)
	state, err := readUpdateState(dir)
	if err != nil || state.Active <= installed {
		return 0, false
	}
	worker := filepath.Join(releaseDir(dir, state.Active), agentupdate.ExecutableName())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, worker, command) //nolint:gosec // committed release, existing statusline command
	cmd.Env = append(os.Environ(), "AICM_AGENT_DATA="+dataDir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	if err := cmd.Start(); err != nil {
		return 0, false
	}
	if err := cmd.Wait(); err != nil {
		return 1, true
	}
	return 0, true
}
