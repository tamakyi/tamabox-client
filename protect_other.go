//go:build !windows

package main

import "errors"

const secretMagic = "TBDPAPI1\n"

// 非 Windows 环境下退化为明文存储（客户端正式构建目标为 Windows）。
func encodeSecret(plain []byte) ([]byte, error) { return plain, nil }

func decodeSecret(raw []byte) ([]byte, error) { return raw, nil }

// 非 Windows 不启用 DPAPI（正式构建目标为 Windows），无需迁移。
func secretIsSealed([]byte) bool { return true }

func restrictFileACL(path string) {}

func openExternalURL(raw string) error { return errors.New("not supported") }

func showMessageBox(title, text string) {}

func showMessageBoxFor(owner uintptr, title, text string) {}

func confirmMessageBox(title, text string) bool { return false }

func confirmMessageBoxFor(owner uintptr, title, text string) bool { return false }

func acquireSingleInstance(name string) (release func(), already bool, err error) {
	return func() {}, false, nil
}
