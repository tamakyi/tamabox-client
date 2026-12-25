package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const profilesFileVersion = 2

// profileStoreFile 是本地密钥文件（默认 <配置目录>/TamaBox/client.key）的存储结构。
// 版本 2 支持多站点/多账号配置；旧版单密钥 JSON（version=1）读取时会自动迁移为单站点配置。
type profileStoreFile struct {
	Version  int        `json:"version"`
	Active   string     `json:"active,omitempty"`
	Profiles []*keyFile `json:"profiles"`
}

type scanSession struct {
	Server    string
	Device    string
	Code      string
	URL       string
	ExpiresAt time.Time
}

func newProfileID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("p%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func cloneKey(k *keyFile) *keyFile {
	if k == nil {
		return nil
	}
	cp := *k
	return &cp
}

func (ps *profileStoreFile) activeProfile() *keyFile {
	if ps == nil || len(ps.Profiles) == 0 {
		return nil
	}
	for _, p := range ps.Profiles {
		if p != nil && p.ID == ps.Active {
			return p
		}
	}
	// Active 丢失/指向不存在的条目时回退到第一个可用配置，避免客户端卡在导入页。
	return ps.Profiles[0]
}

func (ps *profileStoreFile) clone() *profileStoreFile {
	cp := &profileStoreFile{Version: profilesFileVersion, Active: ps.Active}
	cp.Profiles = make([]*keyFile, 0, len(ps.Profiles))
	for _, p := range ps.Profiles {
		cp.Profiles = append(cp.Profiles, cloneKey(p))
	}
	return cp
}

// parseStoreBytes 解析落盘内容（已解密）：同时兼容旧版单密钥 JSON 与新版多站点格式。
func parseStoreBytes(data []byte) (*profileStoreFile, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return &profileStoreFile{Version: profilesFileVersion}, nil
	}
	var probe struct {
		Version  int               `json:"version"`
		Profiles []json.RawMessage `json:"profiles"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, errors.New("密钥文件不是有效的 JSON")
	}
	switch probe.Version {
	case 1:
		k, err := parseKeyFile(data)
		if err != nil {
			return nil, err
		}
		k.ID = newProfileID()
		return &profileStoreFile{
			Version:  profilesFileVersion,
			Active:   k.ID,
			Profiles: []*keyFile{k},
		}, nil
	case profilesFileVersion:
		var ps profileStoreFile
		if err := json.Unmarshal(data, &ps); err != nil {
			return nil, errors.New("密钥文件不是有效的 JSON")
		}
		seen := map[string]bool{}
		out := make([]*keyFile, 0, len(ps.Profiles))
		for _, raw := range probe.Profiles {
			k, err := parseKeyFile(raw)
			if err != nil {
				return nil, err
			}
			if k.ID == "" || seen[k.ID] {
				k.ID = newProfileID()
			}
			seen[k.ID] = true
			out = append(out, k)
		}
		ps.Profiles = out
		if len(out) == 0 {
			ps.Active = ""
		} else if !seen[ps.Active] {
			ps.Active = out[0].ID
		}
		ps.Version = profilesFileVersion
		return &ps, nil
	default:
		return nil, fmt.Errorf("不支持的密钥文件版本：%d", probe.Version)
	}
}

func loadProfileStore(path string) (*profileStoreFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	plain, err := decodeSecret(raw)
	if err != nil {
		return nil, fmt.Errorf("无法解密本地密钥文件：%w", err)
	}
	ps, err := parseStoreBytes(plain)
	if err != nil {
		return nil, err
	}
	// 旧版明文 JSON 在 Windows 上首次成功加载后自动单向迁移为 DPAPI 加密 +
	// 当前用户 ACL。先解析成功再原子写入；迁移失败时保留旧文件与内存结果，
	// 下次启动继续尝试，绝不丢密钥。迁移后不回写/不保留明文备份。
	if !secretIsSealed(raw) {
		if saveErr := saveProfileStore(path, ps); saveErr != nil {
			fmt.Fprintf(os.Stderr, "旧明文客户端密钥自动迁移失败，本次使用内存中的配置继续运行：%v\n", saveErr)
		}
	}
	return ps, nil
}

func saveProfileStore(path string, ps *profileStoreFile) error {
	if ps.Version == 0 {
		ps.Version = profilesFileVersion
	}
	payload, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	sealed, err := encodeSecret(payload)
	if err != nil {
		return fmt.Errorf("加密本地密钥文件失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, sealed, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	_ = os.Chmod(path, 0o600)
	restrictFileACL(path)
	return nil
}

// loadKeyFile 读取当前激活站点的密钥（compat：供旧测试与单密钥场景使用）。
func loadKeyFile(path string) (*keyFile, error) {
	ps, err := loadProfileStore(path)
	if err != nil {
		return nil, err
	}
	active := ps.activeProfile()
	if active == nil {
		return nil, os.ErrNotExist
	}
	return cloneKey(active), nil
}

// saveKeyFile 以单站点形式保存密钥（覆盖原文件并设为激活）。
func saveKeyFile(path string, k *keyFile) error {
	cp := cloneKey(k)
	if cp.ID == "" {
		cp.ID = newProfileID()
	}
	ps := &profileStoreFile{
		Version:  profilesFileVersion,
		Active:   cp.ID,
		Profiles: []*keyFile{cp},
	}
	return saveProfileStore(path, ps)
}

// profileManager 管理客户端本地多站点配置与当前扫码会话。
type profileManager struct {
	mu      sync.RWMutex
	path    string
	data    *profileStoreFile
	message string
	scan    *scanSession
}

func newProfileManager(path string) *profileManager {
	m := &profileManager{
		path: path,
		data: &profileStoreFile{Version: profilesFileVersion},
	}
	ps, err := loadProfileStore(path)
	switch {
	case err == nil:
		m.data = ps
		if ps.activeProfile() == nil {
			m.message = "还没有导入客户端密钥。"
		}
	case os.IsNotExist(err):
		m.message = "还没有导入客户端密钥。"
	default:
		m.message = "已保存的密钥文件无法读取：" + err.Error()
	}
	return m
}

func (m *profileManager) Active() (*keyFile, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneKey(m.data.activeProfile()), m.message
}

func (m *profileManager) Profiles() ([]*keyFile, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*keyFile, 0, len(m.data.Profiles))
	for _, p := range m.data.Profiles {
		out = append(out, cloneKey(p))
	}
	return out, m.data.Active
}

func (m *profileManager) SetMessage(msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.message = msg
}

func (m *profileManager) AddProfile(k *keyFile) error {
	if k == nil {
		return errors.New("缺少密钥")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.data.clone()
	cp := cloneKey(k)
	cp.Device = strings.TrimSpace(cp.Device)
	cp.Target = strings.TrimSpace(cp.Target)
	var existing *keyFile
	for _, p := range next.Profiles {
		if p.Server == cp.Server && p.Token == cp.Token {
			existing = p
			break
		}
	}
	if existing != nil {
		existing.Device = cp.Device
		existing.Target = cp.Target
		cp.ID = existing.ID
	} else {
		if cp.ID == "" {
			cp.ID = newProfileID()
		}
		for _, p := range next.Profiles {
			if p.ID == cp.ID {
				cp.ID = newProfileID()
				break
			}
		}
		next.Profiles = append(next.Profiles, cp)
	}
	next.Active = cp.ID
	if err := saveProfileStore(m.path, next); err != nil {
		return err
	}
	m.data = next
	m.message = ""
	return nil
}

func (m *profileManager) Activate(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.data.clone()
	found := false
	for _, p := range next.Profiles {
		if p.ID == id {
			found = true
			break
		}
	}
	if !found {
		return errors.New("找不到该站点配置")
	}
	next.Active = id
	if err := saveProfileStore(m.path, next); err != nil {
		return err
	}
	m.data = next
	m.message = ""
	return nil
}

func (m *profileManager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.data.clone()
	kept := make([]*keyFile, 0, len(next.Profiles))
	for _, p := range next.Profiles {
		if p.ID != id {
			kept = append(kept, p)
		}
	}
	if len(kept) == len(next.Profiles) {
		return errors.New("找不到该站点配置")
	}
	next.Profiles = kept
	if next.Active == id {
		if len(kept) > 0 {
			next.Active = kept[0].ID
		} else {
			next.Active = ""
		}
	}
	if len(kept) == 0 {
		// 没有任何站点时直接移除密钥文件，保持与旧版「重置即删除本地 key」一致的行为。
		if err := os.Remove(m.path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err := saveProfileStore(m.path, next); err != nil {
		return err
	}
	m.data = next
	if len(kept) == 0 {
		m.message = "还没有导入客户端密钥。"
	}
	return nil
}

// ResetActive 处理服务端判定密钥失效后的本机重置：只移除失效的那个站点，
// 若还有其他站点则自动切换，避免一次失效把全部站点都清掉。
func (m *profileManager) ResetActive() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.data.clone()
	active := next.activeProfile()
	if active != nil {
		kept := make([]*keyFile, 0, len(next.Profiles))
		for _, p := range next.Profiles {
			if p.ID != active.ID {
				kept = append(kept, p)
			}
		}
		next.Profiles = kept
		if len(kept) > 0 {
			next.Active = kept[0].ID
		} else {
			next.Active = ""
		}
		if len(kept) == 0 {
			if err := os.Remove(m.path); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else if err := saveProfileStore(m.path, next); err != nil {
			return err
		}
		m.data = next
	}
	if len(next.Profiles) > 0 {
		m.message = "客户端密钥已在后台失效或撤销，已切换到其他站点。"
	} else {
		m.message = "客户端密钥已在后台失效或撤销，请重新导出密钥文件或扫码登录。"
	}
	return nil
}

func (m *profileManager) SetScan(scan *scanSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scan = scan
}

func (m *profileManager) PendingScan() *scanSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.scan == nil {
		return nil
	}
	cp := *m.scan
	return &cp
}

func (m *profileManager) ClearScan() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scan = nil
}
