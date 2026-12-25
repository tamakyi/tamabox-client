package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDraftStorePersistsEncryptedDrafts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "drafts-test.dat")
	store := newDraftStore(path)
	if err := store.SetAnswer(515, "未发送的回答草稿\n带 Markdown **粗体**"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetFollowUp(515, 91, "追问回答草稿"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetChat("abc123", "私聊消息草稿"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("未发送的回答草稿")) || bytes.Contains(raw, []byte("私聊消息草稿")) {
		t.Fatal("draft file must not contain plaintext draft content")
	}

	restored := newDraftStore(path)
	if got := restored.Answer(515); got != "未发送的回答草稿\n带 Markdown **粗体**" {
		t.Fatalf("answer draft=%q", got)
	}
	if got := restored.FollowUp(515, 91); got != "追问回答草稿" {
		t.Fatalf("followup draft=%q", got)
	}
	if got := restored.Chat("abc123"); got != "私聊消息草稿" {
		t.Fatalf("chat draft=%q", got)
	}

	if err := restored.ClearAnswer(515); err != nil {
		t.Fatal(err)
	}
	if err := restored.SetChat("abc123", "   "); err != nil {
		t.Fatal(err)
	}
	restored = newDraftStore(path)
	if got := restored.Answer(515); got != "" {
		t.Fatalf("cleared answer draft=%q", got)
	}
	if got := restored.Chat("abc123"); got != "" {
		t.Fatalf("blank chat draft should be removed, got %q", got)
	}
	if got := restored.FollowUp(515, 91); got != "追问回答草稿" {
		t.Fatalf("unrelated draft lost: %q", got)
	}
}

func TestDraftsPathSanitizesKeyID(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "client.key")
	for _, bad := range []string{`..\..\evil`, "../evil", `x\..\y`, "evil/child", "a.b", "", strings.Repeat("x", 65)} {
		got := draftsPath(keyPath, bad)
		if filepath.Dir(got) != dir {
			t.Fatalf("draftsPath(%q) escaped dir: %q", bad, got)
		}
		if filepath.Base(got) == "drafts-.dat" {
			t.Fatalf("empty key id should map to a stable hashed id: %q", got)
		}
	}
	legacy := "a0a4f9b6ba033d53"
	if got, want := draftsPath(keyPath, legacy), filepath.Join(dir, "drafts-"+legacy+".dat"); got != want {
		t.Fatalf("safe legacy id changed path: got=%q want=%q", got, want)
	}
	if a, b := draftsPath(keyPath, "bad/id"), draftsPath(keyPath, "bad\\id"); a == b {
		t.Fatalf("distinct unsafe ids collided: %q", a)
	}
}
