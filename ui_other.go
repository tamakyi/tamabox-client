//go:build !windows

package main

import (
	"fmt"
	"os"
)

func runGUI(debug bool, keyPath string) {
	_ = debug
	_ = keyPath
	fmt.Fprintln(os.Stderr, "狼的提问箱原生界面仅支持 Windows。")
}
