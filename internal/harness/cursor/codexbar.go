// SPDX-License-Identifier: SUL-1.0

package cursor

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"time"
)

const codexBarVersion = "v0.85.0"
const codexBarBinary = "CodexBarCLI"
const ManagedCLIDirectory = "aum-codexbar-cli"
const maxDownload = 100 << 20
const maxExpanded = 384 << 20
const codexBarInstallHelp = "https://github.com/steipete/CodexBar/blob/main/docs/cli.md#install"

func managedCLI(dataDir string) string {
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, ManagedCLIDirectory, codexBarBinary)
}

func cliCandidates(dataDir, home, platform string) []string {
	var paths []string
	if name, err := exec.LookPath("codexbar"); err == nil && filepath.IsAbs(name) {
		paths = append(paths, name)
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".local", "bin", "codexbar"),
			filepath.Join(home, ".local", "lib", "codexbar-cli", codexBarBinary))
	}
	switch platform {
	case "darwin":
		bundled := filepath.Join("CodexBar.app", "Contents", "Helpers", codexBarBinary)
		paths = append(paths, "/opt/homebrew/bin/codexbar", filepath.Join("/Applications", bundled))
		if home != "" {
			paths = append(paths, filepath.Join(home, "Applications", bundled))
		}
	case "linux":
		paths = append(paths, "/home/linuxbrew/.linuxbrew/bin/codexbar")
		if home != "" {
			paths = append(paths, filepath.Join(home, ".linuxbrew", "bin", "codexbar"))
		}
	}
	return append(paths, "/usr/local/bin/codexbar", "/usr/bin/codexbar", managedCLI(dataDir))
}

func runnableCLI(ctx context.Context, binary string) bool {
	if !filepath.IsAbs(binary) {
		return false
	}
	info, err := os.Stat(binary)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, binary, "--version") //nolint:gosec // executable comes from a local installation or the verified release
	probe.WaitDelay = time.Second
	return probe.Run() == nil
}

func findCLI(ctx context.Context, dataDir string) (string, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return "", errors.New("reporting for Cursor requires macOS or Linux")
	}
	home, _ := os.UserHomeDir()
	seen := make(map[string]bool)
	for _, binary := range cliCandidates(dataDir, home, runtime.GOOS) {
		if !seen[binary] && runnableCLI(ctx, binary) {
			return binary, nil
		}
		seen[binary] = true
	}
	return "", errors.New("no runnable CodexBar CLI found; rerun Cursor setup from the reporting portal")
}

type releaseAsset struct{ name, digest string }

// Pinned upstream GitHub Release asset digests. Linux uses upstream's static
// build so the installer works with either glibc or musl distributions.
func pinnedAsset(platform, cpu string) (releaseAsset, error) {
	switch platform + "/" + cpu {
	case "darwin/arm64":
		return releaseAsset{"macos-arm64", "741c2d6f18c895b1c2ccf79893f287deac1d62ececb31f5a338473eb1e69f308"}, nil
	case "darwin/amd64":
		return releaseAsset{"macos-x86_64", "d97ab99c5195d963a3385e3ca8c6e3f3bba846bf4b80fa70dd67f58bc9fc6abe"}, nil
	case "linux/arm64":
		return releaseAsset{"linux-musl-aarch64", "9516c5328d7d28cf1add71b56f926e47d4c219e8d16134965db6865a533dd1cf"}, nil
	case "linux/amd64":
		return releaseAsset{"linux-musl-x86_64", "65193fdc78f23d407592318b13b307782aea87721aa4eb25e525aaa7aefe19dc"}, nil
	default:
		return releaseAsset{}, errors.New("reporting for Cursor requires macOS or Linux on an ARM64 or x86-64 device")
	}
}

// PrepareCLI runs only during Cursor setup, outside the background polling loop.
// Background scans find an existing executable and never install software.
func PrepareCLI(ctx context.Context, dataDir string, progress io.Writer) error {
	asset, err := pinnedAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	if _, err := findCLI(ctx, dataDir); err == nil {
		return nil
	}
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("locating the Cursor reporting directory: %w", err)
	}
	fmt.Fprintf(progress, "未找到可运行的 CodexBar CLI。正在下载官方 %s，首次安装可能需要几分钟。\n", codexBarVersion)
	if err := installCLI(ctx, dataDir, asset); err != nil {
		return fmt.Errorf("无法准备 CodexBar CLI：%w。也可按官方说明安装后重试：%s", err, codexBarInstallHelp)
	}
	return nil
}

func installCLI(ctx context.Context, dataDir string, asset releaseAsset) error {
	stage, err := os.MkdirTemp(dataDir, ".codexbar-")
	if err != nil {
		return fmt.Errorf("creating a private installation directory: %w", err)
	}
	defer os.RemoveAll(stage)
	archive, err := os.CreateTemp(stage, "download-*.tar.gz")
	if err != nil {
		return fmt.Errorf("creating temporary CodexBar download: %w", err)
	}
	defer archive.Close()
	if err := downloadCLI(ctx, asset, archive); err != nil {
		return err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewinding the verified download: %w", err)
	}
	payload := filepath.Join(stage, "cli")
	if err := os.Mkdir(payload, 0700); err != nil {
		return fmt.Errorf("creating CodexBar release directory: %w", err)
	}
	if err := extractCLI(archive, payload); err != nil {
		return fmt.Errorf("extracting CodexBar release: %w", err)
	}
	if !runnableCLI(ctx, filepath.Join(payload, codexBarBinary)) {
		return errors.New("官方安装包已通过校验，但 CLI 无法启动。请检查系统版本、架构和执行权限")
	}
	binary := managedCLI(dataDir)
	if runnableCLI(ctx, binary) {
		return nil // another setup already completed
	}
	target := filepath.Dir(binary)
	previous := filepath.Join(stage, "previous")
	if err := os.Rename(target, previous); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("moving the unusable managed CLI: %w", err)
	}
	if err := os.Rename(payload, target); err != nil {
		if runnableCLI(ctx, binary) {
			return nil
		}
		_ = os.Rename(previous, target)
		return fmt.Errorf("installing the verified CLI: %w", err)
	}
	return nil
}

func downloadCLI(ctx context.Context, asset releaseAsset, archive io.Writer) error {
	endpoint := "https://github.com/steipete/CodexBar/releases/download/" + codexBarVersion +
		"/CodexBarCLI-" + codexBarVersion + "-" + asset.name + ".tar.gz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("preparing CodexBar download: %w", err)
	}
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 || req.URL.Scheme != "https" || req.URL.Host != "release-assets.githubusercontent.com" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	res, err := client.Do(req) //nolint:gosec // upstream host and allowed redirect are fixed
	if err != nil {
		return errors.New("下载 CodexBar 失败或超时，请确认这台电脑可以访问 GitHub Releases")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("下载 CodexBar 失败（HTTP %d）", res.StatusCode)
	}
	return verifyCLIArchive(res.Body, archive, asset.digest)
}

func verifyCLIArchive(input io.Reader, output io.Writer, expected string) error {
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(input, maxDownload+1))
	if err != nil {
		return fmt.Errorf("saving CodexBar archive: %w", err)
	}
	if size == 0 || size > maxDownload || hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("CodexBar 安装包 SHA-256 校验失败")
	}
	return nil
}

func extractCLI(input io.Reader, dir string) error {
	gz, err := gzip.NewReader(input)
	if err != nil {
		return fmt.Errorf("opening gzip archive: %w", err)
	}
	defer gz.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("opening private installation directory: %w", err)
	}
	defer root.Close()
	tarball := tar.NewReader(io.LimitReader(gz, maxExpanded))
	for {
		header, err := tarball.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading tar header: %w", err)
		}
		name := path.Clean(header.Name)
		if !filepath.IsLocal(name) {
			return errors.New("unsafe path in CodexBar archive")
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0700); err != nil {
				return fmt.Errorf("creating CodexBar resource directory: %w", err)
			}
		case tar.TypeReg:
			if err := extractCLIFile(root, name, tarball); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// The upstream launcher is an alias. We invoke the real binary.
			if name != "codexbar" || path.Clean(header.Linkname) != codexBarBinary {
				return errors.New("unexpected symbolic link in CodexBar archive")
			}
		default:
			return errors.New("unexpected entry in CodexBar archive")
		}
	}
}

func extractCLIFile(root *os.Root, name string, input io.Reader) error {
	if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
		return fmt.Errorf("creating CodexBar file directory: %w", err)
	}
	mode := os.FileMode(0600)
	if name == codexBarBinary {
		mode = 0700
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("opening CodexBar release file: %w", err)
	}
	_, err = io.Copy(file, input)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("writing CodexBar release file: %w", err)
	}
	return nil
}
