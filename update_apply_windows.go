//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const applyWaitTimeout = 30 * time.Second

// maybeApplyUpdate 处理 --apply-update 模式（下载的新版程序以该模式启动）。
// 返回 true 表示当前进程是更新助手中继，处理完后应直接退出，不再启动 GUI。
func maybeApplyUpdate(args []string) bool {
	plan, handled, err := parseApplyUpdateArgs(args)
	if !handled {
		return false
	}
	if err != nil {
		showMessageBox(appTitle, "自动更新参数无效："+err.Error())
		return true
	}
	if err := runApplyUpdate(plan); err != nil {
		if _, statErr := os.Stat(plan.Target); statErr == nil {
			_ = startDetachedTarget(plan.Target, plan.LaunchArgs)
		}
		showMessageBox(appTitle, "自动更新失败："+err.Error()+"\n请重新打开客户端，或到 GitHub Releases 手动下载最新版。")
		return true
	}
	return true
}

func runApplyUpdate(plan *applyUpdatePlan) error {
	if plan.WaitPID > 0 {
		if err := waitProcessExit(uint32(plan.WaitPID), applyWaitTimeout); err != nil {
			return errors.New("等待旧版本退出超时")
		}
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位新版本文件失败：%w", err)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	target := filepath.Clean(plan.Target)
	if target == "" {
		return errors.New("目标程序路径为空")
	}
	tmp := target + ".new"
	backup := target + ".old"
	_ = os.Remove(tmp)
	if err := copyFileSync(self, tmp); err != nil {
		return fmt.Errorf("准备新版本文件失败：%w", err)
	}

	hadOld := false
	if _, err := os.Stat(target); err == nil {
		_ = os.Remove(backup)
		if err := os.Rename(target, backup); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("替换旧版本失败：%w", err)
		}
		hadOld = true
	}
	if err := os.Rename(tmp, target); err != nil {
		if hadOld {
			_ = os.Rename(backup, target)
		}
		_ = os.Remove(tmp)
		return fmt.Errorf("安装新版本失败：%w", err)
	}

	if err := startDetachedTarget(target, plan.LaunchArgs); err != nil {
		_ = os.Remove(target)
		if hadOld {
			_ = os.Rename(backup, target)
		}
		return fmt.Errorf("启动新版本失败：%w", err)
	}
	if hadOld {
		_ = os.Remove(backup)
	}
	return nil
}

func waitProcessExit(pid uint32, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, pid)
		if err != nil {
			return nil
		}
		event, waitErr := syscall.WaitForSingleObject(h, 500)
		_ = syscall.CloseHandle(h)
		if waitErr == nil && event == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("timeout")
		}
	}
}

func startDetachedTarget(target string, args []string) error {
	cmd := exec.Command(target, args...)
	cmd.Dir = filepath.Dir(target)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func copyFileSync(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
