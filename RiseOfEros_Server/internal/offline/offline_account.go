package offline

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

var errOfflineAccountExists = errors.New("用户名已存在")

const (
	offlineAccountFile   = "offline_account.json"
	offlineProfileDir    = "accounts"
	offlinePasswordIters = 600_000
	offlinePasswordBytes = 32
)

type offlineAccountState struct {
	Username      string `json:"username"`
	Nickname      string `json:"nickname"`
	ID            string `json:"id"`
	UserFacingID  string `json:"user_facing_id"`
	Mode          string `json:"mode"`
	Email         string `json:"email"`
	PasswordSalt  string `json:"password_salt,omitempty"`
	PasswordHash  string `json:"password_hash,omitempty"`
	FreshStart    bool   `json:"fresh_start,omitempty"`
	NeedsPassword bool   `json:"needs_password,omitempty"`
	CreatedAtUnix int64  `json:"created_at"`
}

type offlineAccountStore struct {
	PrimaryID string                `json:"primary_id"`
	ActiveID  string                `json:"active_id"`
	Accounts  []offlineAccountState `json:"accounts"`
}

func normalizeOfflineUsername(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if n := utf8.RuneCountInString(value); n < 3 || n > 24 {
		return "", errors.New("用户名长度需要为 3～24 个字符")
	}
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.') {
			return "", errors.New("用户名只允许字母、数字、下划线、短横线和点")
		}
	}
	return value, nil
}

func normalizeOfflineNickname(value string) (string, error) {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	if value == "" {
		return "", errors.New("请输入用户昵称")
	}
	if utf8.RuneCountInString(value) > 24 {
		return "", errors.New("用户昵称不能超过 24 个字符")
	}
	return value, nil
}

func offlineAccountIdentity(username string, now time.Time) offlineAccountState {
	h := sha256.Sum256([]byte("re-ros-offline-account:" + username))
	digest := strings.ToUpper(hex.EncodeToString(h[:]))
	return offlineAccountState{
		Username:      username,
		Nickname:      username,
		ID:            "ER-OFFLINE-" + digest[:16],
		UserFacingID:  "OFFLINE" + digest[16:24],
		Mode:          "email",
		Email:         username + "@offline.local",
		CreatedAtUnix: now.Unix(),
	}
}

func deriveOfflinePassword(password string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, offlinePasswordIters, offlinePasswordBytes)
}

func writeAtomicFile(dir, path string, contents []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".offline-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(contents); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Server) offlineRoot() string {
	if s.offlineStateRoot != "" {
		return s.offlineStateRoot
	}
	return s.stateDir
}

func (s *Server) offlineAccountPath() string {
	return filepath.Join(s.offlineRoot(), offlineAccountFile)
}

func (s *Server) offlineProfileDir(id, primaryID string) string {
	if id == primaryID {
		return s.offlineRoot()
	}
	return filepath.Join(s.offlineRoot(), offlineProfileDir, id)
}

func (s *Server) offlineProfilePath(id string) string {
	return filepath.Join(s.offlineProfileDir(id, s.offlinePrimaryID), "login.proto")
}

func (s *Server) offlineProfileStoragePath(id string) string {
	return filepath.Join(s.offlineProfileDir(id, s.offlinePrimaryID), "storage.proto")
}

func validOfflineID(id string) bool {
	digest, ok := strings.CutPrefix(id, "ER-OFFLINE-")
	if !ok || len(digest) != 16 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func (s *Server) loadOfflineAccountLocked() error {
	b, err := os.ReadFile(s.offlineAccountPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	var stored offlineAccountStore
	if err := json.Unmarshal(b, &stored); err != nil {
		return fmt.Errorf("decode offline account store: %w", err)
	}
	// Migrate the first launcher format: one account with a display name and no password.
	if len(stored.Accounts) == 0 {
		var legacy struct {
			Name         string `json:"name"`
			Nickname     string `json:"nickname"`
			ID           string `json:"id"`
			UserFacingID string `json:"user_facing_id"`
			Mode         string `json:"mode"`
			Email        string `json:"email"`
			CreatedAt    int64  `json:"created_at"`
		}
		if err := json.Unmarshal(b, &legacy); err != nil || legacy.Name == "" || !validOfflineID(legacy.ID) {
			return errors.New("offline account store contains invalid identity")
		}
		username, err := normalizeOfflineUsername("offline-player")
		if err != nil {
			return err
		}
		stored = offlineAccountStore{
			PrimaryID: legacy.ID,
			ActiveID:  legacy.ID,
			Accounts: []offlineAccountState{{
				Username: username, Nickname: legacy.Name, ID: legacy.ID,
				UserFacingID: legacy.UserFacingID, Mode: legacy.Mode, Email: legacy.Email,
				CreatedAtUnix: legacy.CreatedAt,
			}},
		}
	}

	accounts := make(map[string]offlineAccountState, len(stored.Accounts))
	ids := make(map[string]bool, len(stored.Accounts))
	var active offlineAccountState
	foundActive := false
	for _, account := range stored.Accounts {
		username, err := normalizeOfflineUsername(account.Username)
		if err != nil || !validOfflineID(account.ID) || account.UserFacingID == "" || ids[account.ID] {
			return errors.New("offline account store contains invalid identity")
		}
		account.Username = username
		if account.Nickname == "" {
			account.Nickname = username
		}
		if _, exists := accounts[username]; exists {
			return errors.New("offline account store contains duplicate username")
		}
		accounts[username] = account
		ids[account.ID] = true
		if account.ID == stored.ActiveID {
			active, foundActive = account, true
		}
	}
	if (stored.PrimaryID != "" && !ids[stored.PrimaryID]) || !foundActive {
		return errors.New("offline account store contains missing active or primary account")
	}

	player, err := offlinePlayerJSON(s.sdkPlayerJSON, active)
	if err != nil {
		return err
	}
	s.offlineAccounts = accounts
	s.offlinePrimaryID = stored.PrimaryID
	s.offlineAccount = &active
	s.stateDir = s.offlineProfileDir(active.ID, stored.PrimaryID)
	s.sdkPlayerJSON = player
	return nil
}

func (s *Server) saveOfflineAccountsLocked(activeID, primaryID string, accounts map[string]offlineAccountState) error {
	store := offlineAccountStore{ActiveID: activeID, PrimaryID: primaryID, Accounts: make([]offlineAccountState, 0, len(accounts))}
	for _, account := range accounts {
		store.Accounts = append(store.Accounts, account)
	}
	sort.Slice(store.Accounts, func(i, j int) bool { return store.Accounts[i].Username < store.Accounts[j].Username })
	b, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicFile(s.offlineRoot(), s.offlineAccountPath(), append(b, '\n'))
}

func offlinePlayerJSON(body []byte, account offlineAccountState) ([]byte, error) {
	if len(body) == 0 {
		return nil, errors.New("sdk player response is empty")
	}
	var player map[string]any
	if err := json.Unmarshal(body, &player); err != nil {
		return nil, fmt.Errorf("decode sdk player response: %w", err)
	}
	identities, ok := player["identities"].(map[string]any)
	if !ok {
		identities = map[string]any{}
		player["identities"] = identities
	}
	erolabs, ok := identities["erolabs"].(map[string]any)
	if !ok {
		erolabs = map[string]any{}
		identities["erolabs"] = erolabs
	}
	erolabs["id"] = account.ID
	erolabs["mode"] = account.Mode
	erolabs["email"] = account.Email
	player["id"] = account.ID
	player["user_facing_id"] = account.UserFacingID
	player["prefixed_user_facing_id"] = account.UserFacingID
	player["offline_account"] = true
	player["offline_nickname"] = account.Nickname
	return json.Marshal(player)
}

func validOfflinePassword(password string) bool {
	n := utf8.RuneCountInString(password)
	return n >= 8 && n <= 128
}

func cloneOfflineAccounts(existing map[string]offlineAccountState, updated offlineAccountState) map[string]offlineAccountState {
	accounts := make(map[string]offlineAccountState, len(existing)+1)
	for key, value := range existing {
		accounts[key] = value
	}
	accounts[updated.Username] = updated
	return accounts
}

func (s *Server) saveCurrentOfflineProfileLocked() error {
	if s.offlineAccount == nil {
		return nil
	}
	if err := writeAtomicFile(s.stateDir, filepath.Join(s.stateDir, "login.proto"), s.loginBody); err != nil {
		return err
	}
	if len(s.storageState) > 0 {
		if err := writeAtomicFile(s.stateDir, filepath.Join(s.stateDir, "storage.proto"), s.storageState); err != nil {
			return err
		}
	}
	s.saveProgressLocked()
	return nil
}

func (s *Server) usesFreshStart() bool {
	return s.offlineAccount != nil && s.offlineAccount.FreshStart
}

// newOfflineLogin retains the observed pre-tutorial state, without the captured inbox.
func (s *Server) newOfflineLogin() ([]byte, error) {
	if len(s.offlineStarterLogin) == 0 {
		return nil, errors.New("缺少新手起始快照 replay/login_initial.proto")
	}
	top, blocks, err := splitBlk2(s.offlineStarterLogin)
	if err != nil {
		return nil, err
	}
	idx := findMailBlock(blocks)
	if idx < 0 {
		return nil, errors.New("新手起始快照缺少邮箱模块")
	}
	field, entries, err := mailEntriesField(blocks, idx)
	if err != nil {
		return nil, err
	}
	kept := make([]pbwire.Field, 0, len(entries))
	for _, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			kept = append(kept, e)
		}
	}
	fs, err := blockFields(blocks, idx)
	if err != nil {
		return nil, err
	}
	fs[field].Data = encodeFields(kept)
	if err := setBlockFields(blocks, idx, fs); err != nil {
		return nil, err
	}
	if findMailBlock(blocks) < 0 {
		return nil, errors.New("新手起始快照缺少空邮箱所需元数据")
	}
	login := rebuildBlk2(top, blocks)
	// Only account creation uses this path. Keep profile-only templates valid.
	if findInventoryBlock(blocks) >= 0 {
		for _, gift := range []shopItem{{"diamond", "Diamond", 10000}, {"gem", "Gem", 10000}, {"gold", "Gold", 100000}} {
			login, _, err = GiveItem(login, gift.ID, gift.Kind, int64(gift.Count))
			if err != nil {
				return nil, err
			}
		}
	}
	if len(loginModuleBlock(login, passModule)) > 0 {
		p, err := readPassSnapshot(login)
		if err != nil {
			return nil, err
		}
		p.event = setPassVarint(p.event, 9, 1)
		login, err = p.unlockLevels(0, missionValue(p.event, 5)*uint64(len(pass026Levels)))
		if err != nil {
			return nil, err
		}
	}
	return s.prepareLoginSnapshot(login, true), nil
}

func (s *Server) projectReplayNickname(delta []byte) []byte {
	s.mu.Lock()
	account := s.offlineAccount
	s.mu.Unlock()
	return projectReplayNickname(delta, account)
}

// Keep tutorial EXP and unlocks from the replay, but never its display name.
func projectReplayNickname(delta []byte, account *offlineAccountState) []byte {
	if account == nil || account.Nickname == "" {
		return delta
	}
	out, _ := rewriteProjectionChildren(delta, 2, func(block []byte) ([]byte, bool) {
		profile := gachaBytes(block, 2)
		if len(profile) == 0 {
			return block, false
		}
		updated, ok := pbwire.ReplaceBytes(profile, 4, []byte(account.Nickname))
		if !ok {
			return block, false
		}
		return pbwire.ReplaceBytes(block, 2, updated)
	})
	return out
}

func applyOfflineNickname(login []byte, nickname string) ([]byte, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, err
	}
	idx, _, profile, err := loginModule(blocks, 2)
	if err != nil {
		return nil, err
	}
	updated, ok := pbwire.ReplaceBytes(profile, 4, []byte(nickname))
	if idx < 0 || !ok {
		return nil, errors.New("档案缺少游戏昵称字段")
	}
	blocks, err = setLoginModule(blocks, idx, 2, updated)
	if err != nil {
		return nil, err
	}
	return rebuildBlk2(top, blocks), nil
}

func (s *Server) activateOfflineAccountLocked(account offlineAccountState, accounts map[string]offlineAccountState, create bool) error {
	oldID := s.currentOfflineAccountIDLocked()
	targetDir := s.offlineProfileDir(account.ID, s.offlinePrimaryID)
	loginPath := filepath.Join(targetDir, "login.proto")
	player, err := offlinePlayerJSON(s.sdkPlayerJSON, account)
	if err != nil {
		return err
	}

	var nextLogin, nextStorage []byte
	switch {
	case create:
		nextLogin, err = s.newOfflineLogin()
		nextStorage = freshAccountTutorialStorage()
		if len(nextStorage) == 0 && err == nil {
			err = errors.New("无法初始化新档教学状态")
		}
	case oldID == account.ID:
		nextLogin, nextStorage = s.loginBody, s.storageState
	default:
		nextLogin, err = os.ReadFile(loginPath)
		if err == nil && len(nextLogin) == 0 {
			err = errors.New("empty login.proto")
		}
		if err == nil {
			nextStorage, err = os.ReadFile(filepath.Join(targetDir, "storage.proto"))
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		}
	}
	if err != nil {
		return fmt.Errorf("读取离线存档: %w", err)
	}
	if !create {
		// 0.1.0 → 0.1.1 覆盖升级：老档 VIP 低于开局值时，切号/登录同样自动抬到 VIP 17 并落盘。
		if vip, changed := applyStartVip(nextLogin); changed {
			nextLogin = vip
			if err := writeAtomicFile(targetDir, loginPath, nextLogin); err != nil {
				return fmt.Errorf("persist start vip: %w", err)
			}
			lv, exp := ProfileVip(nextLogin)
			if s.log != nil {
				s.log.Info("start vip applied on account activation", "account", account.ID, "level", lv, "exp", exp)
			}
		}
		if migrated, changed := completeBlockedErosTutorial(nextStorage); changed {
			if err := writeAtomicFile(targetDir, filepath.Join(targetDir, "storage.proto"), migrated); err != nil {
				return fmt.Errorf("persist Eros tutorial skip flag: %w", err)
			}
			nextStorage = migrated
			if s.log != nil {
				s.log.Info("skipped incomplete Eros tutorial on account activation", "account", account.ID)
			}
		}
	}
	nextLogin, err = applyOfflineNickname(nextLogin, account.Nickname)
	if err != nil {
		return err
	}
	if token := protoStringField(s.loginBody, 1); token != "" && oldID != account.ID {
		if patched, ok := pbwire.ReplaceBytes(nextLogin, 1, []byte(token)); ok {
			nextLogin = patched
		}
	}

	if oldID != "" && oldID != account.ID {
		if err := s.saveCurrentOfflineProfileLocked(); err != nil {
			return fmt.Errorf("save current offline profile: %w", err)
		}
	}
	if create {
		// Reserve a new directory so an orphaned or existing save can never be overwritten.
		if err := os.MkdirAll(filepath.Dir(targetDir), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(targetDir, 0o755); err != nil {
			return err
		}
		if err := writeAtomicFile(targetDir, loginPath, nextLogin); err != nil {
			_ = os.Remove(targetDir)
			return err
		}
		if len(nextStorage) > 0 {
			if err := writeAtomicFile(targetDir, filepath.Join(targetDir, "storage.proto"), nextStorage); err != nil {
				_ = os.RemoveAll(targetDir)
				return err
			}
		}
	}
	if err := s.saveOfflineAccountsLocked(account.ID, s.offlinePrimaryID, accounts); err != nil {
		if create {
			_ = os.Remove(loginPath)
			_ = os.Remove(targetDir)
		}
		return err
	}
	s.offlineAccount = &account
	s.offlineAccounts = accounts
	s.stateDir = targetDir
	s.loginBody = nextLogin
	s.storageState = nextStorage
	s.sdkPlayerJSON = player
	if oldID != account.ID {
		s.loadProgress()
	}
	return nil
}

func (s *Server) registerOfflineAccountLocked(username, password, nickname string) (offlineAccountState, error) {
	username, err := normalizeOfflineUsername(username)
	if err != nil {
		return offlineAccountState{}, err
	}
	if !validOfflinePassword(password) {
		return offlineAccountState{}, errors.New("密码长度需要为 8～128 个字符")
	}
	nickname, err = normalizeOfflineNickname(nickname)
	if err != nil {
		return offlineAccountState{}, err
	}
	account, exists := s.offlineAccounts[username]
	if exists && account.PasswordHash != "" {
		return offlineAccountState{}, errOfflineAccountExists
	}
	if !exists {
		account = offlineAccountIdentity(username, time.Now())
		account.FreshStart = true
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return offlineAccountState{}, err
	}
	hash, err := deriveOfflinePassword(password, salt)
	if err != nil {
		return offlineAccountState{}, err
	}
	account.Nickname = nickname
	account.PasswordSalt = hex.EncodeToString(salt)
	account.PasswordHash = hex.EncodeToString(hash)
	return account, s.activateOfflineAccountLocked(account, cloneOfflineAccounts(s.offlineAccounts, account), !exists)
}

func (s *Server) verifyOfflineAccountLocked(username, password string) (offlineAccountState, error) {
	invalid := errors.New("用户名或密码错误")
	username, err := normalizeOfflineUsername(username)
	if err != nil {
		return offlineAccountState{}, invalid
	}
	account, ok := s.offlineAccounts[username]
	if !ok || account.PasswordHash == "" {
		return offlineAccountState{}, invalid
	}
	salt, saltErr := hex.DecodeString(account.PasswordSalt)
	want, hashErr := hex.DecodeString(account.PasswordHash)
	if saltErr != nil || hashErr != nil || len(salt) != 16 || len(want) != offlinePasswordBytes {
		return offlineAccountState{}, invalid
	}
	got, err := deriveOfflinePassword(password, salt)
	if err != nil || subtle.ConstantTimeCompare(got, want) != 1 {
		return offlineAccountState{}, invalid
	}
	return account, nil
}

func (s *Server) loginOfflineAccountLocked(username, password string) (offlineAccountState, error) {
	account, err := s.verifyOfflineAccountLocked(username, password)
	if err != nil {
		return offlineAccountState{}, err
	}
	if err := s.activateOfflineAccountLocked(account, s.offlineAccounts, false); err != nil {
		return offlineAccountState{}, err
	}
	return account, nil
}

func (s *Server) currentOfflineAccountIDLocked() string {
	if s.offlineAccount == nil {
		return ""
	}
	return s.offlineAccount.ID
}

func (s *Server) updateOfflineNicknameLocked(username, password, nickname string) (offlineAccountState, error) {
	account, err := s.verifyOfflineAccountLocked(username, password)
	if err != nil {
		return offlineAccountState{}, err
	}
	nickname, err = normalizeOfflineNickname(nickname)
	if err != nil {
		return offlineAccountState{}, err
	}
	account.Nickname = nickname
	accounts := cloneOfflineAccounts(s.offlineAccounts, account)
	if s.currentOfflineAccountIDLocked() == account.ID {
		if err := s.activateOfflineAccountLocked(account, accounts, false); err != nil {
			return offlineAccountState{}, err
		}
	} else {
		if err := s.saveOfflineAccountsLocked(s.currentOfflineAccountIDLocked(), s.offlinePrimaryID, accounts); err != nil {
			return offlineAccountState{}, err
		}
		s.offlineAccounts = accounts
	}
	return account, nil
}

// removeOfflineProfile 删除某个账户的存档文件；主账户的存档直接落在状态根目录，
// 只能删 login.proto/storage.proto/progress.json，不能动同目录的账户注册表与 GM 卡池模式。
func (s *Server) removeOfflineProfile(id string, wasPrimary bool) {
	var err error
	if wasPrimary {
		for _, name := range []string{"login.proto", "storage.proto", "progress.json"} {
			if err = os.Remove(filepath.Join(s.offlineRoot(), name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				break
			}
		}
	} else {
		err = os.RemoveAll(filepath.Join(s.offlineRoot(), offlineProfileDir, id))
		_ = os.Remove(filepath.Join(s.offlineRoot(), offlineProfileDir)) // 仅当目录已空时才会成功
	}
	if err != nil && s.log != nil {
		s.log.Warn("remove offline profile failed", "account", id, "err", err)
	}
}

// deleteOfflineAccountLocked 永久删除指定本地账户及其独立存档。
// password 非空时先验证密码；启动器传入当前已登录账户名，不重复索要密码。
func (s *Server) deleteOfflineAccountLocked(username, password string) (offlineAccountState, error) {
	username, err := normalizeOfflineUsername(username)
	if err != nil {
		return offlineAccountState{}, errors.New("用户名不存在")
	}
	account, ok := s.offlineAccounts[username]
	if !ok {
		return offlineAccountState{}, errors.New("用户名不存在")
	}
	if password != "" {
		if _, err := s.verifyOfflineAccountLocked(username, password); err != nil {
			return offlineAccountState{}, err
		}
	}

	remaining := make(map[string]offlineAccountState, len(s.offlineAccounts)-1)
	for key, value := range s.offlineAccounts {
		if key != username {
			remaining[key] = value
		}
	}
	oldPrimaryID := s.offlinePrimaryID
	wasPrimary := account.ID == oldPrimaryID
	newPrimaryID := oldPrimaryID
	if wasPrimary {
		// 主账户的根目录存档随删除失效；剩余账户都在 accounts/<id> 下，无需搬移。
		newPrimaryID = ""
	}
	activeID := s.currentOfflineAccountIDLocked()

	if len(remaining) == 0 {
		if err := os.Remove(s.offlineAccountPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return offlineAccountState{}, fmt.Errorf("删除账户注册表: %w", err)
		}
		s.removeOfflineProfile(account.ID, wasPrimary)
		s.offlineAccounts = remaining
		s.offlineAccount = nil
		s.offlinePrimaryID = ""
		s.stateDir = s.offlineRoot()
		s.storageState = nil
		if len(s.guestLoginBody) > 0 {
			s.loginBody = bytes.Clone(s.guestLoginBody)
		}
		s.loadProgress()
		return account, nil
	}

	if activeID == account.ID {
		names := make([]string, 0, len(remaining))
		for name := range remaining {
			names = append(names, name)
		}
		sort.Strings(names)
		s.offlinePrimaryID = newPrimaryID
		// 切换会把被删账户的内存存档写回旧目录，所以存档文件必须在切换完成后才删除。
		if err := s.activateOfflineAccountLocked(remaining[names[0]], remaining, false); err != nil {
			s.offlinePrimaryID = oldPrimaryID
			return offlineAccountState{}, err
		}
	} else {
		if err := s.saveOfflineAccountsLocked(activeID, newPrimaryID, remaining); err != nil {
			return offlineAccountState{}, err
		}
		s.offlineAccounts = remaining
		s.offlinePrimaryID = newPrimaryID
	}
	s.removeOfflineProfile(account.ID, wasPrimary)
	return account, nil
}

func (s *Server) offlineAccountSnapshotLocked() (offlineAccountState, bool) {
	if s.offlineAccount == nil {
		return offlineAccountState{}, false
	}
	return *s.offlineAccount, true
}

func publicOfflineAccount(account offlineAccountState, ok bool) any {
	if !ok {
		return nil
	}
	account.NeedsPassword = account.PasswordHash == ""
	account.PasswordSalt = ""
	account.PasswordHash = ""
	return account
}

func (s *Server) offlineAccountListLocked() []offlineAccountState {
	out := make([]offlineAccountState, 0, len(s.offlineAccounts))
	for _, account := range s.offlineAccounts {
		account.NeedsPassword = account.PasswordHash == ""
		account.PasswordSalt = ""
		account.PasswordHash = ""
		out = append(out, account)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out
}
