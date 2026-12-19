//go:build !windows

package main

func maybeApplyUpdate(args []string) bool { return false }
