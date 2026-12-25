package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProfileStoreMultiSiteRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "TamaBox", "client.key")
	ps := &profileStoreFile{
		Version: profilesFileVersion,
		Active:  "site-a",
		Profiles: []*keyFile{
			{Version: 1, ID: "site-a", Server: "https://a.example.com", Token: "tbk_token_a_secret", Device: "电脑 A"},
			{Version: 1, ID: "site-b", Server: "https://b.example.com", Token: "tbk_token_b_secret", Device: "电脑 B"},
		},
	}
	if err := saveProfileStore(path, ps); err != nil {
		t.Fatalf("save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if runtime.GOOS == "windows" {
		if !bytes.HasPrefix(raw, []byte(secretMagic)) {
			t.Fatal("Windows 下落盘应带 DPAPI 加密头")
		}
		if strings.Contains(string(raw), "tbk_token_a_secret") {
			t.Fatal("落盘内容不应出现明文 token")
		}
	}
	loaded, err := loadProfileStore(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	active := loaded.activeProfile()
	if active == nil || active.Token != "tbk_token_a_secret" {
		t.Fatalf("active = %+v", active)
	}
	if len(loaded.Profiles) != 2 || loaded.Profiles[1].Device != "电脑 B" {
		t.Fatalf("profiles = %+v", loaded.Profiles)
	}
}

func TestLegacyPlaintextKeyMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.key")
	legacy := `{"version":1,"server":"https://box.example.com","token":"tbk_legacy","device":"旧电脑"}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadProfileStore(path)
	if err != nil {
		t.Fatalf("load legacy: %v", err)
	}
	active := loaded.activeProfile()
	if active == nil || active.Token != "tbk_legacy" || active.ID == "" {
		t.Fatalf("legacy migration failed: %+v", active)
	}
	if runtime.GOOS == "windows" {
		rawAfterLoad, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read migrated key: %v", err)
		}
		if !bytes.HasPrefix(rawAfterLoad, []byte(secretMagic)) {
			t.Fatal("loading legacy plaintext key must immediately migrate it to DPAPI format")
		}
		if strings.Contains(string(rawAfterLoad), "tbk_legacy") {
			t.Fatal("migrated key file must not retain the plaintext token")
		}
		again, err := loadProfileStore(path)
		if err != nil || again.activeProfile() == nil || again.activeProfile().Token != "tbk_legacy" {
			t.Fatalf("load after automatic migration failed: %+v err=%v", again, err)
		}
	}
	// 通过 manager 重新保存后应升级为加密格式，且仍可读回同一 token。
	mgr := newProfileManager(path)
	if err := mgr.AddProfile(&keyFile{Version: 1, Server: "https://box2.example.com", Token: "tbk_new"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	k, err := loadKeyFile(path)
	if err != nil || k.Token != "tbk_new" {
		t.Fatalf("load after save: %+v err=%v", k, err)
	}
	raw, _ := os.ReadFile(path)
	if runtime.GOOS == "windows" && strings.Contains(string(raw), "tbk_new") {
		t.Fatal("重新保存后不应保留明文 token")
	}
}

func TestProfileManagerOperations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.key")
	mgr := newProfileManager(path)
	if k, msg := mgr.Active(); k != nil || !strings.Contains(msg, "还没有导入客户端密钥") {
		t.Fatalf("empty manager: key=%v msg=%q", k, msg)
	}
	k1 := &keyFile{Version: 1, Server: "https://a.example.com", Token: "tbk_a", Device: "A"}
	k2 := &keyFile{Version: 1, Server: "https://b.example.com", Token: "tbk_b", Device: "B"}
	if err := mgr.AddProfile(k1); err != nil {
		t.Fatalf("add k1: %v", err)
	}
	if err := mgr.AddProfile(k2); err != nil {
		t.Fatalf("add k2: %v", err)
	}
	active, _ := mgr.Active()
	if active == nil || active.Token != "tbk_b" {
		t.Fatalf("active should be k2: %+v", active)
	}
	profiles, activeID := mgr.Profiles()
	if len(profiles) != 2 || activeID == "" {
		t.Fatalf("profiles = %+v activeID=%q", profiles, activeID)
	}
	var idA, idB string
	for _, p := range profiles {
		switch p.Token {
		case "tbk_a":
			idA = p.ID
		case "tbk_b":
			idB = p.ID
		}
	}
	if err := mgr.Activate(idA); err != nil {
		t.Fatalf("activate A: %v", err)
	}
	if active, _ := mgr.Active(); active == nil || active.Token != "tbk_a" {
		t.Fatalf("active after switch: %+v", active)
	}
	// 重新导入同一 token 应更新原条目而不是重复添加。
	if err := mgr.AddProfile(&keyFile{Version: 1, Server: "https://a.example.com", Token: "tbk_a", Device: "A2"}); err != nil {
		t.Fatalf("re-add A: %v", err)
	}
	if ps, _ := mgr.Profiles(); len(ps) != 2 || ps[0].Device != "A2" {
		t.Fatalf("re-add duplicated profile: %+v", ps)
	}
	// ResetActive 只移除当前失效站点并切到另一个站点。
	if err := mgr.ResetActive(); err != nil {
		t.Fatalf("reset active: %v", err)
	}
	if active, msg := mgr.Active(); active == nil || active.Token != "tbk_b" || !strings.Contains(msg, "客户端密钥已在后台失效或撤销") {
		t.Fatalf("after reset: active=%+v msg=%q", active, msg)
	}
	if err := mgr.Delete(idB); err != nil {
		t.Fatalf("delete B: %v", err)
	}
	if active, msg := mgr.Active(); active != nil || !strings.Contains(msg, "还没有导入客户端密钥") {
		t.Fatalf("after delete all: active=%+v msg=%q", active, msg)
	}
}
