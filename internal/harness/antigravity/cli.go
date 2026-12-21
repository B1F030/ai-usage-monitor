// SPDX-License-Identifier: SUL-1.0

package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/version"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// CLIPath also checks the default install directory outside a service's PATH.
func CLIPath() string {
	name := "agy"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	home, _ := os.UserHomeDir()
	for _, dir := range []string{filepath.Join(home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin"} {
		path := filepath.Join(dir, name)
		if filepath.IsAbs(path) {
			if found, err := exec.LookPath(path); err == nil {
				return found
			}
		}
	}
	if found, err := exec.LookPath(name); err == nil && filepath.IsAbs(found) {
		return found
	}
	return ""
}

type cliOutput struct{ buf bytes.Buffer }

func (b *cliOutput) Write(data []byte) (int, error) {
	if len(data) > maxInput-b.buf.Len() {
		return 0, errors.New("CLI output exceeds limit")
	}
	n, _ := b.buf.Write(data)
	return n, nil
}

// Run only standalone commands, with no terminal, project context or API keys.
func runCLI(ctx context.Context, path string, args ...string) []byte {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // absolute local executable, fixed subcommands
	cmd.Dir = filepath.VolumeName(path) + string(filepath.Separator)
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"NO_COLOR=1", "TERM=dumb"}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "TMP", "TEMP", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "SystemRoot", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "DBUS_SESSION_BUS_ADDRESS", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "SSL_CERT_FILE"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var output cliOutput
	cmd.Stdout = &output
	if cmd.Run() != nil {
		return nil
	}
	return output.buf.Bytes()
}

func loginEmail(ctx context.Context, path string) string {
	s := strings.TrimSpace(string(runCLI(ctx, path, "login", "--status")))
	s, ok := strings.CutPrefix(s, "Signed in as ")
	if !ok {
		return ""
	}
	s, ok = strings.CutSuffix(s, " (Google OAuth).")
	a, err := mail.ParseAddress(s)
	if !ok || err != nil || a.Address != s || a.Name != "" {
		return ""
	}
	return strings.ToLower(s)
}

func cliAccount(ctx context.Context) (path, email, reason string) {
	path = CLIPath()
	if path == "" {
		return "", "", "cli_missing"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	v := "go" + strings.TrimPrefix(strings.TrimSpace(string(runCLI(ctx, path, "--version"))), "v")
	if !version.IsValid(v) || version.Compare(v, "go1.5.22") < 0 {
		if ctx.Err() != nil {
			return "", "", "cli_timeout"
		}
		return "", "", "cli_unsupported"
	}
	email = loginEmail(ctx, path)
	if ctx.Err() != nil {
		return "", "", "cli_timeout"
	}
	if email == "" {
		return "", "", "cli_login"
	}
	return path, email, ""
}

// Usage does not include an identity. Never assign it to the last account
// seen on disk, or keep a response if sign-in changed during the query.
func cliUsage(ctx context.Context, path, email string) (localSnapshot, string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw := runCLI(ctx, path, "usage", "--json")
	at := time.Now().UTC()
	if ctx.Err() != nil {
		return localSnapshot{}, "cli_timeout"
	}
	buckets := cliBuckets(raw, at)
	if len(buckets) == 0 {
		return localSnapshot{}, "cli_failed"
	}
	if loginEmail(ctx, path) != email {
		return localSnapshot{}, "cli_changed"
	}
	return localSnapshot{Email: email, FetchedAt: at, Buckets: buckets}, ""
}

func cliBuckets(raw []byte, at time.Time) []localBucket {
	var response struct {
		Status  string
		Command struct {
			Name string
			Data struct {
				Groups []struct {
					Buckets []struct {
						ID       string
						Window   string
						Fraction *float64   `json:"remaining_fraction"`
						Reset    *time.Time `json:"reset_time"`
						Disabled bool
					}
				}
			}
		}
	}
	if json.Unmarshal(raw, &response) != nil || response.Status != "SUCCESS" || response.Command.Name != "usage" {
		return nil
	}
	seen := map[string]bool{}
	var buckets []localBucket
	for _, g := range response.Command.Data.Groups {
		for _, b := range g.Buckets {
			key := bucketKey(b.ID)
			switch key {
			case "gemini-5h", "3p-5h", "gemini-weekly", "3p-weekly":
			default:
				continue
			}
			if b.Disabled || b.Fraction == nil || *b.Fraction < 0 || *b.Fraction > 1 || b.Reset != nil && !b.Reset.After(at) {
				continue
			}
			if seen[key] || key != "gemini-"+b.Window && key != "3p-"+b.Window {
				return nil
			}
			seen[key] = true
			buckets = append(buckets, localBucket{Key: key, Remaining: b.Fraction, Reset: b.Reset})
		}
	}
	return buckets
}
