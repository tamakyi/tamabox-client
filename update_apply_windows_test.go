//go:build windows

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRunApplyUpdateReplacesTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "app.exe")
	if err := os.WriteFile(target, []byte("old"), 0o700); err != nil {
		t.Fatalf("write old target: %v", err)
	}
	plan := &applyUpdatePlan{
		Target:     target,
		WaitPID:    0,
		LaunchArgs: []string{"-test.run=^$"},
	}
	if err := runApplyUpdate(plan); err != nil {
		t.Fatalf("runApplyUpdate: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	want, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("read self: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if len(got) != len(want) || !bytes.Equal(got[:64], want[:64]) {
		t.Fatalf("target not replaced: got %d bytes want %d", len(got), len(want))
	}
	if _, err := os.Stat(target + ".old"); !os.IsNotExist(err) {
		t.Fatalf("backup should be removed: %v", err)
	}
}
