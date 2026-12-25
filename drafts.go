package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// draftStore 保存尚未发送的回答、追问回答和私聊输入。内容可能涉及尚未公开的
// 长回答，落盘前复用设备密钥的 DPAPI 加密（Windows）；文件与当前站点密钥绑定，
// 换站点不会把草稿带到另一个站点。
type draftData struct {
	Version   int               `json:"version"`
	Answers   map[string]string `json:"answers,omitempty"`
	FollowUps map[string]string `json:"follow_ups,omitempty"`
	Chats     map[string]string `json:"chats,omitempty"`
}

type draftStore struct {
	mu   sync.Mutex
	path string
	data draftData
}

// safeDraftKeyID 把来自 .tbkey/服务端的 keyID 限制为单个安全文件名分量。
// 正常 profile id 只含字母数字下划线连字符，保持原样以兼容已有草稿文件；
// 其他值（路径分隔符、..、点号、超长串等）映射为稳定 SHA-256 前缀。
func safeDraftKeyID(keyID string) string {
	safe := keyID != "" && len(keyID) <= 64
	if safe {
		for _, r := range keyID {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
				safe = false
				break
			}
		}
	}
	if safe {
		return keyID
	}
	sum := sha256.Sum256([]byte(keyID))
	return "hashed-" + hex.EncodeToString(sum[:8])
}

func draftsPath(keyPath, keyID string) string {
	return filepath.Join(filepath.Dir(keyPath), "drafts-"+safeDraftKeyID(keyID)+".dat")
}

func newDraftStore(path string) *draftStore {
	s := &draftStore{path: path, data: draftData{Version: 1}}
	raw, err := os.ReadFile(path)
	if err == nil {
		if plain, derr := decodeSecret(raw); derr == nil {
			var d draftData
			if json.Unmarshal(plain, &d) == nil {
				s.data = d
			}
		}
	}
	s.data.Version = 1
	if s.data.Answers == nil {
		s.data.Answers = map[string]string{}
	}
	if s.data.FollowUps == nil {
		s.data.FollowUps = map[string]string{}
	}
	if s.data.Chats == nil {
		s.data.Chats = map[string]string{}
	}
	return s
}

func draftAnswerKey(id uint) string { return strconv.FormatUint(uint64(id), 10) }
func draftFollowUpKey(questionID, followUpID uint) string {
	return fmt.Sprintf("%d:%d", questionID, followUpID)
}

func (s *draftStore) Answer(id uint) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Answers[draftAnswerKey(id)]
}

func (s *draftStore) SetAnswer(id uint, text string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := draftAnswerKey(id)
	if strings.TrimSpace(text) == "" {
		delete(s.data.Answers, key)
	} else {
		s.data.Answers[key] = text
	}
	return s.saveLocked()
}

func (s *draftStore) ClearAnswer(id uint) error {
	return s.SetAnswer(id, "")
}

func (s *draftStore) FollowUp(questionID, followUpID uint) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.FollowUps[draftFollowUpKey(questionID, followUpID)]
}

func (s *draftStore) SetFollowUp(questionID, followUpID uint, text string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := draftFollowUpKey(questionID, followUpID)
	if strings.TrimSpace(text) == "" {
		delete(s.data.FollowUps, key)
	} else {
		s.data.FollowUps[key] = text
	}
	return s.saveLocked()
}

func (s *draftStore) ClearFollowUp(questionID, followUpID uint) error {
	return s.SetFollowUp(questionID, followUpID, "")
}

func (s *draftStore) Chat(token string) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Chats[token]
}

func (s *draftStore) SetChat(token, text string) error {
	if s == nil || token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(text) == "" {
		delete(s.data.Chats, token)
	} else {
		s.data.Chats[token] = text
	}
	return s.saveLocked()
}

func (s *draftStore) ClearChat(token string) error {
	return s.SetChat(token, "")
}

func (s *draftStore) saveLocked() error {
	if s == nil || s.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	sealed, err := encodeSecret(raw)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".drafts-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(sealed); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
