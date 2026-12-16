//go:build !windows

package main

func maybeOfferDesktopShortcut(keyPath string, hwnd uintptr) {}
