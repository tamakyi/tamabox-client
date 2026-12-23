//go:build windows

package main

import "github.com/lxn/walk"

// attachSubmitShortcut 为多行输入框接入 Ctrl+Enter 提交。主窗口和输入框都不做
// 全局键盘钩子，快捷键只作用于当前光标所在的编辑框。
func attachSubmitShortcut(edit *walk.TextEdit, submit func()) {
	if edit == nil || submit == nil {
		return
	}
	edit.KeyDown().Attach(func(key walk.Key) {
		if key == walk.KeyReturn && walk.ControlDown() {
			submit()
		}
	})
}
