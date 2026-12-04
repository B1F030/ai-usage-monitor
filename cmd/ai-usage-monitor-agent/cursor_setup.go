// SPDX-License-Identifier: SUL-1.0

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/harness/cursor"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func cursorSetupCommand(args []string, stdout, stderr io.Writer) int {
	preferCLI := len(args) == 1 && args[0] == "--cli"
	if len(args) != 0 && !preferCLI {
		fmt.Fprintln(stderr, "usage: aum-agent cursor-setup [--cli]")
		return 2
	}
	a, dir, err := newAgent(stderr)
	if err != nil || !a.Enrolled() {
		fmt.Fprintln(stderr, "请先通过平台的上报命令完成设备配对。")
		return 1
	}
	grants, err := sharing.Load(dir)
	if err != nil {
		fmt.Fprintln(stderr, "读取 Cursor 上报授权失败。")
		return 1
	}
	for ref := range grants {
		if ref.ProviderID == cursor.ID {
			return setupCursorReporting(dir, preferCLI, stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "请先在平台选择 Cursor 并执行对应的上报命令。")
	return 1
}

func cursorHookCommand(args []string, stderr io.Writer) int {
	dir, err := agent.DataDir()
	if len(args) != 1 || err != nil || !filepath.IsAbs(args[0]) || filepath.Clean(args[0]) != filepath.Clean(dir) {
		fmt.Fprintln(stderr, "Cursor App callback does not match this Agent profile")
		return 2
	}
	if err := cursor.AcceptAppUsage(dir, os.Stdin, time.Now()); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func setupCursorReporting(dir string, preferCLI bool, stdout, stderr io.Writer) int {
	appHook, err := cursor.HasAppHook(dir)
	if err != nil {
		fmt.Fprintln(stderr, "读取 Cursor 上报配置失败。")
		return 1
	}
	if (!appHook || preferCLI) && !prepareCursorReporting(dir, stdout, stderr) {
		return 1
	}
	started := time.Now()
	if err := manageService("install"); err != nil {
		fmt.Fprintln(stderr, "设备已配对。后台服务启动失败，修复后可执行平台上的启动命令：", err)
		return 1
	}
	if enabled, _ := cursor.HasAppHook(dir); enabled {
		fmt.Fprintln(stdout, "后台已启动。请在 CodexBar App 的 Cursor 卡片刷新一次，等待平台收到额度。")
	}
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if agent.CursorReceivedSince(dir, started) {
			fmt.Fprintln(stdout, "Cursor 额度已上报，Hub 已确认收到。可以关闭终端。")
			return 0
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			fmt.Fprintln(stdout, "后台上报已启动，首条 Cursor 额度仍待 Hub 确认。可稍后刷新平台的用量记录。")
			return 0
		}
	}
}

func prepareCursorReporting(dir string, stdout, stderr io.Writer) bool {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "无法确定 Agent 安装位置：", err)
		return false
	}
	for {
		binary, err := probeCursorCLI(dir, stdout)
		if err == nil {
			if err := cursor.UseCLI(dir, binary); err != nil {
				fmt.Fprintln(stderr, "保存已通过检查的 CodexBar CLI：", err)
				return false
			}
			fmt.Fprintln(stdout, "已从本机读取到 Cursor 额度，正在启动上报。")
			return true
		}
		fmt.Fprintln(stderr, "Cursor 上报尚未启动：", err)
		if binary != "" && runtime.GOOS == "darwin" {
			fmt.Fprintf(stderr, "确认 Cursor 已登录。如需授权，在钥匙串访问的 Cursor Safe Storage 条目中仅添加此可执行文件：\n%s\n", binary)
		}
		choice := cursorSetupChoice(stdout)
		if choice == "retry" {
			continue
		}
		if choice == "app" {
			if err := cursor.EnableAppHook(dir, executable); err != nil {
				fmt.Fprintln(stderr, "配置 CodexBar App 回调：", err)
			} else {
				return true
			}
		}
		fmt.Fprintf(stderr, "配对已保留。完成授权后继续执行：\n'%s' cursor-setup\n", strings.ReplaceAll(executable, "'", "'\\''"))
		return false
	}
}

func probeCursorCLI(dir string, stdout io.Writer) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	binary, err := cursor.SetupCLI(ctx, dir, stdout)
	if err != nil {
		return "", err
	}
	return binary, cursor.CheckCLI(ctx, binary)
}

func cursorSetupChoice(stdout io.Writer) string {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return ""
	}
	terminal, err := os.Open("/dev/tty")
	if err != nil {
		return ""
	}
	defer terminal.Close()
	fmt.Fprintln(stdout, "完成登录或授权后按回车重试。输入 q 稍后继续。")
	if runtime.GOOS == "darwin" {
		fmt.Fprintln(stdout, "如果 CodexBar App 已能读取 Cursor 额度，输入 app，授权把本机 Cursor 额度回调给 Agent。")
	}
	line, err := bufio.NewReader(terminal).ReadString('\n')
	if err != nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "":
		return "retry"
	case "app":
		if runtime.GOOS == "darwin" {
			return "app"
		}
	}
	return ""
}
