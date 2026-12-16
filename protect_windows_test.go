//go:build windows

package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDPAPIProtectRoundtrip(t *testing.T) {
	plain := []byte(`{"version":2,"profiles":[{"token":"tbk_dpapi_secret"}]}`)
	sealed, err := encodeSecret(plain)
	if err != nil {
		t.Fatalf("protect: %v", err)
	}
	if !bytes.HasPrefix(sealed, []byte(secretMagic)) {
		t.Fatal("缺少 DPAPI 头")
	}
	if strings.Contains(string(sealed), "tbk_dpapi_secret") {
		t.Fatal("密文不应包含明文 token")
	}
	back, err := decodeSecret(sealed)
	if err != nil {
		t.Fatalf("unprotect: %v", err)
	}
	if !bytes.Equal(back, plain) {
		t.Fatalf("roundtrip mismatch: %s", back)
	}
	// 旧版明文 JSON 无加密头，应原样通过（用于迁移）。
	legacy := []byte(`{"version":1,"token":"x"}`)
	if out, err := decodeSecret(legacy); err != nil || !bytes.Equal(out, legacy) {
		t.Fatalf("legacy decode = %s err=%v", out, err)
	}
}

func TestAcquireSingleInstance(t *testing.T) {
	name := fmt.Sprintf(`Local\WolfBoxClientTest-%d`, time.Now().UnixNano())
	release, already, err := acquireSingleInstance(name)
	if err != nil || already || release == nil {
		t.Fatalf("first acquire: releaseNil=%v already=%v err=%v", release == nil, already, err)
	}
	_, already2, err := acquireSingleInstance(name)
	if err != nil || !already2 {
		t.Fatalf("second acquire: already=%v err=%v", already2, err)
	}
	release()
	release3, already3, err := acquireSingleInstance(name)
	if err != nil || already3 || release3 == nil {
		t.Fatalf("re-acquire after release: already=%v err=%v", already3, err)
	}
	release3()
}

func TestRestrictFileACL(t *testing.T) {
	// 仅验证调用不 panic / 不阻塞；ACL 结果依赖环境权限，失败会被静默忽略。
	path := t.TempDir() + `\test.key`
	if err := saveKeyFile(path, &keyFile{Version: 1, Server: "https://box.example.com", Token: "tbk_acl"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	restrictFileACL(path)
}
