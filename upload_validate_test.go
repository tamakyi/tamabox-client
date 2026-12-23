package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateUploadImageFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.png")
	if err := os.WriteFile(good, testPNGBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadImageFile(good); err != nil {
		t.Fatalf("valid PNG rejected: %v", err)
	}

	bad := filepath.Join(dir, "bad.png")
	if err := os.WriteFile(bad, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadImageFile(bad); err == nil || !strings.Contains(err.Error(), "格式") {
		t.Fatalf("invalid image should fail with format message, got %v", err)
	}

	large := filepath.Join(dir, "large.png")
	f, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxUploadImageBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if err := validateUploadImageFile(large); err == nil || !strings.Contains(err.Error(), "5MB") {
		t.Fatalf(">5MB image should use server-aligned limit, got %v", err)
	}
}
