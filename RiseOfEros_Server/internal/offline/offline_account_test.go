package offline

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const freshTutorialChain = "ErosmenututorialFin_Finish"

func testOfflineAccountServer(t *testing.T) *Server {
	t.Helper()
	state := t.TempDir()
	profile := pbwire.AppendBytes(nil, 4, []byte("captured nickname"))
	profile = pbwire.AppendBytes(profile, 6, pbwire.AppendUvarint(nil, 1, 1))
	profile = pbwire.AppendBytes(profile, 12, pbwire.AppendUvarint(nil, 1, 1))
	mail := pbwire.AppendBytes(nil, 1, []byte("old-mail"))
	mail = pbwire.AppendBytes(mail, 15, []byte("global_mail:old-mail"))
	mail = pbwire.AppendBytes(mail, 17, []byte("captured title"))
	module := pbwire.AppendUvarint(pbwire.AppendBytes(nil, 1, mail), 2, 1)
	inner := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 2, profile))
	inner = pbwire.AppendBytes(inner, 2, pbwire.AppendBytes(nil, 10, module))
	starter := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("local-token")), 2, inner)
	return &Server{
		stateDir: state, offlineStateRoot: state, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		offlineStarterLogin: starter, loginBody: starter, offlineMailTemplate: mail,
		sdkPlayerJSON:   []byte(`{"app_id":"offline","id":"sdk-id","identities":{"erolabs":{"id":"ER-GUEST","mode":"guest","email":""}},"user_facing_id":"GUEST","prefixed_user_facing_id":"GUEST"}`),
		offlineAccounts: make(map[string]offlineAccountState),
	}

}

func TestOfflineAccountRegisterLoginNicknameAndPassword(t *testing.T) {
	s := testOfflineAccountServer(t)
	first, err := s.registerOfflineAccountLocked("Alice", "correct horse battery", "Alice 原名")
	if err != nil {
		t.Fatal(err)
	}
	if first.Username != "alice" || first.Nickname != "Alice 原名" || first.Mode != "email" {
		t.Fatalf("account = %+v", first)
	}
	if first.PasswordHash == "" || first.PasswordSalt == "" {
		t.Fatal("stored account must have a salted password hash")
	}
	if _, err := s.registerOfflineAccountLocked("ALICE", "correct horse battery", "duplicate"); err != errOfflineAccountExists {
		t.Fatalf("duplicate registration error = %v", err)
	}
	if _, err := s.loginOfflineAccountLocked("alice", "wrong password"); err == nil {
		t.Fatal("wrong password was accepted")
	}
	if got, err := s.loginOfflineAccountLocked("alice", "correct horse battery"); err != nil || got.ID != first.ID {
		t.Fatalf("login = %+v, %v", got, err)
	}
	updated, err := s.updateOfflineNicknameLocked("alice", "correct horse battery", "新昵称")
	if err != nil || updated.Nickname != "新昵称" {
		t.Fatalf("nickname update = %+v, %v", updated, err)
	}
	var player map[string]any
	if err := json.Unmarshal(s.sdkPlayerJSON, &player); err != nil {
		t.Fatal(err)
	}
	if player["offline_nickname"] != "新昵称" || player["user_facing_id"] != first.UserFacingID {
		t.Fatalf("player projection = %#v", player)
	}
	encoded, err := os.ReadFile(s.offlineAccountPath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("correct horse battery")) {
		t.Fatal("plaintext password persisted")
	}
	var stored offlineAccountStore
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Accounts) != 1 || stored.ActiveID != first.ID {
		t.Fatalf("stored account registry = %+v", stored)
	}
}

func TestExistingOfflineAccountGetsErosTutorialSkipOnLogin(t *testing.T) {
	s := testOfflineAccountServer(t)
	alice, err := s.registerOfflineAccountLocked("alice", "alice-password", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.registerOfflineAccountLocked("bob", "bob-password", "Bob"); err != nil {
		t.Fatal(err)
	}
	value, ok := encodeTutorialFlags([]string{"A", "B"})
	if !ok {
		t.Fatal("encode legacy flags")
	}
	entry := pbwire.AppendBytes(nil, 1, []byte("TUTORIAL_FLAG_DATA"))
	entry = pbwire.AppendBytes(entry, 2, value)
	legacy := pbwire.AppendBytes(nil, 1, entry)
	path := filepath.Join(s.offlineProfileDir(alice.ID, s.offlinePrimaryID), "storage.proto")
	if err := os.WriteFile(path, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loginOfflineAccountLocked("alice", "alice-password"); err != nil {
		t.Fatal(err)
	}
	if got := tutorialFlagsOf(s.storageState); got != "A,B,ErosmenututorialFin_Finish" {
		t.Fatalf("migrated flags = %q", got)
	}
	disk, err := os.ReadFile(path)
	if err != nil || tutorialFlagsOf(disk) != "A,B,ErosmenututorialFin_Finish" {
		t.Fatalf("persisted flags = %q, %v", tutorialFlagsOf(disk), err)
	}
}

func TestOfflineAccountsKeepSeparateSaveProfiles(t *testing.T) {
	s := testOfflineAccountServer(t)
	rootLogin := filepath.Join(s.offlineRoot(), "login.proto")
	if err := os.WriteFile(rootLogin, []byte("old-guest-save"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.storageState = []byte("old-guest-storage")
	s.gachaCount = 9
	alice, err := s.registerOfflineAccountLocked("alice", "alice-password", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if s.offlinePrimaryID != "" || s.stateDir == s.offlineRoot() || s.gachaCount != 0 || tutorialFlagsOf(s.storageState) != freshTutorialChain {
		t.Fatal("first fresh registration inherited guest state or missed tutorial skip")
	}
	if got, err := os.ReadFile(rootLogin); err != nil || string(got) != "old-guest-save" {
		t.Fatalf("root save = %q, %v", got, err)
	}
	s.storageState = []byte("alice-storage")
	s.gachaCount = 2
	s.saveProgressLocked()
	s.loginBody, _, err = addMail(s.loginBody, s.offlineMailTemplate, "Alice mail", "", nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.registerOfflineAccountLocked("bob", "bob-password", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	if mails, err := Mails(s.loginBody); err != nil || len(mails) != 0 || tutorialFlagsOf(s.storageState) != freshTutorialChain || s.gachaCount != 0 {
		t.Fatalf("Bob inherited state: mails=%v, storage=%q, draws=%d, err=%v", mails, s.storageState, s.gachaCount, err)
	}
	if _, err := s.updateOfflineNicknameLocked("alice", "alice-password", "Alice updated"); err != nil {
		t.Fatal(err)
	}
	if s.currentOfflineAccountIDLocked() != bob.ID {
		t.Fatal("nickname changed the active save")
	}
	if _, err := s.loginOfflineAccountLocked("alice", "alice-password"); err != nil {
		t.Fatal(err)
	}
	if mails, err := Mails(s.loginBody); err != nil || len(mails) != 1 || mails[0].Title != "Alice mail" || string(s.storageState) != "alice-storage" || s.gachaCount != 2 {
		t.Fatalf("Alice state: mails=%v, storage=%q, draws=%d, err=%v", mails, s.storageState, s.gachaCount, err)
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, profile, err := loginModule(blocks, 2)
	if err != nil || protoStringField(profile, 4) != "Alice updated" {
		t.Fatalf("nickname projection = %q, %v", protoStringField(profile, 4), err)
	}
	if err := os.Remove(s.offlineProfilePath(bob.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loginOfflineAccountLocked("bob", "bob-password"); !errors.Is(err, os.ErrNotExist) || s.currentOfflineAccountIDLocked() != alice.ID {
		t.Fatalf("missing profile did not fail safely: %v", err)
	}
}

func TestOfflineAccountFreshStartFromReplaySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	replay := filepath.Join(dir, "replay")
	if err := os.Mkdir(replay, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login.proto", "login_initial.proto", "sdk_player.json", "storage.proto"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", name))
		if errors.Is(err, os.ErrNotExist) {
			t.Skipf("local replay fixture %s unavailable", name)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(replay, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := New(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.registerOfflineAccountLocked("fresh", "fresh-password", "新手测试")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if s.currentOfflineAccountIDLocked() != account.ID || !s.usesFreshStart() {
			t.Fatal("active fresh account lost")
		}
		if vip, exp := ProfileVip(s.loginBody); vip != StartVipLevel || exp != StartVipExp {
			t.Fatalf("fresh VIP=%d exp=%d, want %d/%d", vip, exp, StartVipLevel, StartVipExp)
		}
		_, blocks, err := splitBlk2(s.loginBody)
		if err != nil {
			t.Fatal(err)
		}
		_, _, profile, err := loginModule(blocks, 2)
		progress, ok := parseProfileProgress(profile)
		if err != nil || !ok || progress.level != 1 || protoStringField(profile, 4) != "新手测试" {
			t.Fatalf("fresh profile = %+v, %v", progress, err)
		}
		if mails, err := Mails(s.loginBody); err != nil || len(mails) != 0 {
			t.Fatalf("fresh mailbox=%v, %v", mails, err)
		}
		flags := tutorialFlagsOf(s.storageState)
		if flags != freshTutorialChain {
			t.Fatalf("fresh tutorial flags=%q", flags)
		}
		w := httptest.NewRecorder()
		s.handleStorage(w, httptest.NewRequest(http.MethodGet, "/player/storage", nil))
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), s.storageState) {
			t.Fatalf("fresh storage mismatch: body=%d state=%d status=%d", w.Body.Len(), len(s.storageState), w.Code)
		}
		s, err = New(dir, log)
		if err != nil {
			t.Fatal(err)
		}
	}
	updated, sent, err := addMail(s.loginBody, s.offlineMailTemplate, "first mail", "", nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	if mails, err := Mails(updated); err != nil || len(mails) != 1 || mails[0].ID != sent.ID {
		t.Fatalf("first mail=%v, %v", mails, err)
	}
}

func TestOfflineAccountLegacyVipPromotedOnActivation(t *testing.T) {
	s := testOfflineAccountServer(t)
	if _, err := s.registerOfflineAccountLocked("alice", "alice-password", "Alice"); err != nil {
		t.Fatal(err)
	}
	bob, err := s.registerOfflineAccountLocked("bob", "bob-password", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := applyOfflineNickname(s.offlineStarterLogin, bob.Nickname)
	if err != nil {
		t.Fatal(err)
	}
	if vip, exp := ProfileVip(legacy); vip != 1 || exp != 0 {
		t.Fatalf("legacy fixture VIP=%d exp=%d, want 1/0", vip, exp)
	}
	if _, err := s.loginOfflineAccountLocked("alice", "alice-password"); err != nil {
		t.Fatal(err)
	}
	if s.currentOfflineAccountIDLocked() == bob.ID {
		t.Fatal("bob is still active; switching precondition failed")
	}
	path := s.offlineProfilePath(bob.ID)
	if err := os.WriteFile(path, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loginOfflineAccountLocked("bob", "bob-password"); err != nil {
		t.Fatal(err)
	}
	if vip, exp := ProfileVip(s.loginBody); vip != StartVipLevel || exp != StartVipExp {
		t.Fatalf("activated legacy VIP=%d exp=%d, want %d/%d", vip, exp, StartVipLevel, StartVipExp)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if vip, exp := ProfileVip(disk); vip != StartVipLevel || exp != StartVipExp {
		t.Fatalf("persisted legacy VIP=%d exp=%d, want %d/%d", vip, exp, StartVipLevel, StartVipExp)
	}
}

func TestOfflineAccountLegacyVipPromotedOnStartup(t *testing.T) {
	dir := t.TempDir()
	replay := filepath.Join(dir, "replay")
	if err := os.Mkdir(replay, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login.proto", "login_initial.proto", "sdk_player.json", "storage.proto"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", name))
		if errors.Is(err, os.ErrNotExist) {
			t.Skipf("local replay fixture %s unavailable", name)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(replay, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	legacy, err := os.ReadFile(filepath.Join(replay, "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	top, blocks, err := splitBlk2(legacy)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, profile, err := loginModule(blocks, 2)
	if err != nil || idx < 0 {
		t.Fatalf("legacy fixture profile=%d, %v", idx, err)
	}
	blocks, err = setLoginModule(blocks, idx, 2, setProfileVip(profile, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	legacy = rebuildBlk2(top, blocks)
	if vip, exp := ProfileVip(legacy); vip != 1 || exp != 0 {
		t.Fatalf("legacy fixture VIP=%d exp=%d, want 1/0", vip, exp)
	}
	statePath := filepath.Join(dir, "state", "login.proto")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := New(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	if vip, exp := ProfileVip(s.loginBody); vip != StartVipLevel || exp != StartVipExp {
		t.Fatalf("startup legacy VIP=%d exp=%d, want %d/%d", vip, exp, StartVipLevel, StartVipExp)
	}
	disk, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if vip, exp := ProfileVip(disk); vip != StartVipLevel || exp != StartVipExp {
		t.Fatalf("persisted startup legacy VIP=%d exp=%d, want %d/%d", vip, exp, StartVipLevel, StartVipExp)
	}
}

func TestOfflineAccountLegacyPrimaryStillUsesRootSave(t *testing.T) {
	s := testOfflineAccountServer(t)
	account := offlineAccountIdentity("offline-player", time.Now())
	legacy, err := json.Marshal(map[string]any{"name": "旧档", "id": account.ID, "user_facing_id": account.UserFacingID, "mode": "email"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.offlineAccountPath(), legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.offlineRoot(), "login.proto"), s.loginBody, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.loadOfflineAccountLocked(); err != nil {
		t.Fatal(err)
	}
	migrated, err := s.registerOfflineAccountLocked("offline-player", "old-password", "旧档")
	if err != nil || migrated.FreshStart || migrated.ID != account.ID || s.stateDir != s.offlineRoot() {
		t.Fatalf("migrated = %+v, %v", migrated, err)
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, profile, err := loginModule(blocks, 2)
	if err != nil || protoStringField(profile, 4) != "旧档" {
		t.Fatalf("legacy game nickname=%q, %v", protoStringField(profile, 4), err)
	}

}

func TestOfflineAccountGMEndpoints(t *testing.T) {
	s := testOfflineAccountServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/offline/account", s.gmOfflineAccount)
	mux.HandleFunc("/api/offline/account/register", s.gmOfflineAccountRegister)
	mux.HandleFunc("/api/offline/account/login", s.gmOfflineAccountLogin)
	mux.HandleFunc("/api/offline/account/nickname", s.gmOfflineAccountNickname)
	mux.HandleFunc("/api/offline/account/delete", s.gmOfflineAccountDelete)
	request := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	registered := request("/api/offline/account/register", `{"username":"tester","password":"password-123","nickname":"测试玩家"}`)
	if registered.Code != http.StatusOK {
		t.Fatalf("register status=%d body=%s", registered.Code, registered.Body.String())
	}
	if bytes.Contains(registered.Body.Bytes(), []byte("password_hash")) || bytes.Contains(registered.Body.Bytes(), []byte("password_salt")) {
		t.Fatalf("secret returned to client: %s", registered.Body.String())
	}
	login := request("/api/offline/account/login", `{"username":"tester","password":"password-123"}`)
	if login.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", login.Code, login.Body.String())
	}
	get := httptest.NewRecorder()
	mux.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/offline/account", nil))
	if get.Code != http.StatusOK || !bytes.Contains(get.Body.Bytes(), []byte(`"guest":false`)) || !bytes.Contains(get.Body.Bytes(), []byte(`"username":"tester"`)) {
		t.Fatalf("account status=%d body=%s", get.Code, get.Body.String())
	}
	deleted := request("/api/offline/account/delete", `{"username":"tester"}`)
	if deleted.Code != http.StatusOK || !bytes.Contains(deleted.Body.Bytes(), []byte(`"guest":true`)) {
		t.Fatalf("delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	after := httptest.NewRecorder()
	mux.ServeHTTP(after, httptest.NewRequest(http.MethodGet, "/api/offline/account", nil))
	if after.Code != http.StatusOK || !bytes.Contains(after.Body.Bytes(), []byte(`"guest":true`)) || bytes.Contains(after.Body.Bytes(), []byte(`"username":"tester"`)) {
		t.Fatalf("account status after delete=%d body=%s", after.Code, after.Body.String())
	}
	again := request("/api/offline/account/delete", `{"username":"tester"}`)
	if again.Code == http.StatusOK {
		t.Fatalf("second delete unexpectedly succeeded: %s", again.Body.String())
	}
}

func TestOfflineAccountDeleteRemovesAccountAndProfile(t *testing.T) {
	s := testOfflineAccountServer(t)
	alice, err := s.registerOfflineAccountLocked("alice", "alice-password", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.registerOfflineAccountLocked("bob", "bob-password", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	s.gachaCount = 3
	s.saveProgressLocked()

	if _, err := s.deleteOfflineAccountLocked("alice", "wrong-password"); err == nil {
		t.Fatal("wrong password accepted for delete")
	}
	if _, err := s.deleteOfflineAccountLocked("nobody", ""); err == nil {
		t.Fatal("unknown account accepted for delete")
	}
	if _, ok := s.offlineAccounts["alice"]; !ok {
		t.Fatal("failed delete removed the account")
	}
	deleted, err := s.deleteOfflineAccountLocked("alice", "alice-password")
	if err != nil || deleted.ID != alice.ID {
		t.Fatalf("delete alice = %+v, %v", deleted, err)
	}
	if _, ok := s.offlineAccounts["alice"]; ok {
		t.Fatal("alice still registered")
	}
	if _, err := os.Stat(filepath.Join(s.offlineRoot(), offlineProfileDir, alice.ID)); !os.IsNotExist(err) {
		t.Fatalf("alice profile still exists: %v", err)
	}
	if s.currentOfflineAccountIDLocked() != bob.ID || s.gachaCount != 3 {
		t.Fatalf("deleting an inactive account changed the active save: id=%s draws=%d", s.currentOfflineAccountIDLocked(), s.gachaCount)
	}

	if _, err := s.deleteOfflineAccountLocked("bob", "bob-password"); err != nil {
		t.Fatal(err)
	}
	if s.offlineAccount != nil || len(s.offlineAccounts) != 0 || s.offlinePrimaryID != "" {
		t.Fatalf("last account delete left state: account=%+v accounts=%d primary=%q", s.offlineAccount, len(s.offlineAccounts), s.offlinePrimaryID)
	}
	if _, err := os.Stat(s.offlineAccountPath()); !os.IsNotExist(err) {
		t.Fatalf("account registry still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.offlineRoot(), offlineProfileDir, bob.ID)); !os.IsNotExist(err) {
		t.Fatalf("bob profile still exists: %v", err)
	}
	if s.gachaCount != 0 || s.cleared || s.signedIn || s.stateDir != s.offlineRoot() {
		t.Fatalf("guest state was not reset: draws=%d stateDir=%s", s.gachaCount, s.stateDir)
	}

	carol, err := s.registerOfflineAccountLocked("carol", "carol-password", "Carol")
	if err != nil {
		t.Fatal(err)
	}
	if s.currentOfflineAccountIDLocked() != carol.ID || s.offlinePrimaryID != "" {
		t.Fatalf("new account after wipe = %+v primary=%q", s.offlineAccount, s.offlinePrimaryID)
	}
	if _, err := os.Stat(s.offlineProfilePath(carol.ID)); err != nil {
		t.Fatalf("new account profile missing: %v", err)
	}
}

func TestOfflineAccountLegacyPrimaryDeleteKeepsSharedState(t *testing.T) {
	s := testOfflineAccountServer(t)
	account := offlineAccountIdentity("offline-player", time.Now())
	legacy, err := json.Marshal(map[string]any{"name": "旧档", "id": account.ID, "user_facing_id": account.UserFacingID, "mode": "email"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.offlineAccountPath(), legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.offlineRoot(), "login.proto"), s.loginBody, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.loadOfflineAccountLocked(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.registerOfflineAccountLocked("offline-player", "old-password", "旧档"); err != nil {
		t.Fatal(err)
	}
	if s.stateDir != s.offlineRoot() {
		t.Fatalf("legacy primary stateDir = %s", s.stateDir)
	}
	s.saveProgressLocked()
	modes := filepath.Join(s.offlineRoot(), gachaModeFile)
	if err := os.WriteFile(modes, []byte(`{"*":{"mode":"random_ssr"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deleteOfflineAccountLocked("offline-player", "old-password"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login.proto", "storage.proto", "progress.json", offlineAccountFile} {
		if _, err := os.Stat(filepath.Join(s.offlineRoot(), name)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after primary delete: %v", name, err)
		}
	}
	if _, err := os.Stat(modes); err != nil {
		t.Fatalf("shared gacha modes removed with primary profile: %v", err)
	}
}
