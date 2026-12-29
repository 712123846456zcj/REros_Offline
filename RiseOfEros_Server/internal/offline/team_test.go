package offline

import (
	"bytes"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// teamSetReqHex 是客户端 2026-12-24 14:19 实测的 /team/set 请求（182 字节）：
// 第 1 队 = suit_Lynn_2 / suit_Ines_3 / suit_wafuuwarior_003 / suit_Rana_1。
const teamSetReqHex = "1207e7acac31e9989f1a270a0b737569745f4c796e6e5f3212183432636663613132626133366161393936393339353065361a270a0b737569745f496e65735f3312186632623736663265353338616435636365373664363039661a300a14737569745f7761667575776172696f725f30303312183866353331303735663138646138643162333464333339641a270a0b737569745f52616e615f311218366164626238323632623838653239373764333534366265"

func teamFixture(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	replay := filepath.Join(dir, "replay")
	if err := os.MkdirAll(replay, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login.proto", "gacha_play.proto", "gacha_play2.proto", "team_set_easy0102.proto", "team_set.proto"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", name))
		if err != nil {
			t.Skipf("data/replay/%s 缺失，跳过", name)
		}
		if err := os.WriteFile(filepath.Join(replay, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadItemTable(filepath.Join("..", "..", "data", "tables", "items.csv")); err != nil {
		t.Skipf("items.csv 缺失，跳过: %v", err)
	}
	return s, dir
}

func postTeamSet(t *testing.T, s *Server, body []byte) (int, []byte) {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/team/set", bytes.NewReader(body)))
	return w.Code, w.Body.Bytes()
}

func teamModuleOf(t *testing.T, login []byte) []pbwire.Field {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, 4)
	if err != nil || idx < 0 {
		t.Fatalf("module 4 missing: %v", err)
	}
	teams, err := pbwire.Decode(mod)
	if err != nil {
		t.Fatal(err)
	}
	return teams
}

func teamSlots(t *testing.T, teamField pbwire.Field) []string {
	t.Helper()
	ent, err := pbwire.Decode(teamField.Data)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range ent {
		if f.Num == 3 && f.Wire == 2 && len(f.Data) > 0 {
			ids = append(ids, protoStringField(f.Data, 1))
		}
	}
	return ids
}

func TestTeamSetPersistsAndNoTutorialKart(t *testing.T) {
	s, dir := teamFixture(t)
	s.cleared102 = true
	req, err := hex.DecodeString(teamSetReqHex)
	if err != nil {
		t.Fatal(err)
	}
	code, body := postTeamSet(t, s, req)
	if code != http.StatusOK {
		t.Fatalf("status = %d body=%s", code, body)
	}
	if bytes.Contains(body, []byte("suit_Kart_1")) {
		t.Fatal("响应里仍然带未拥有的 suit_Kart_1")
	}
	// 响应 delta：#2 里带模块 4，队 0 槽位 = 请求提交的 4 个套装。
	df, err := pbwire.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	var mod4 []byte
	for _, f := range df {
		if f.Num == 2 && f.Wire == 2 {
			inner, err := pbwire.Decode(f.Data)
			if err == nil && len(inner) == 1 && inner[0].Num == 4 {
				mod4 = inner[0].Data
			}
		}
	}
	if len(mod4) == 0 {
		t.Fatal("响应 delta 没带模块 4")
	}
	teams, err := pbwire.Decode(mod4)
	if err != nil {
		t.Fatal(err)
	}
	var first pbwire.Field
	for _, f := range teams {
		if f.Num == 1 && f.Wire == 2 {
			first = f
			break
		}
	}
	got := teamSlots(t, first)
	want := []string{"suit_Lynn_2", "suit_Ines_3", "suit_wafuuwarior_003", "suit_Rana_1"}
	if len(got) != len(want) {
		t.Fatalf("队 0 槽位 = %v，想要 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("队 0 槽位[%d] = %q，想要 %q", i, got[i], want[i])
		}
	}

	// 持久化：重新从磁盘读 state/login.proto，模块 4 队 0 已是新阵容。
	state, err := os.ReadFile(filepath.Join(dir, "state", "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(teamModuleOf(t, state)[0].Data, []byte("suit_Kart_1")) {
		t.Fatal("落盘状态里仍有 suit_Kart_1")
	}
	persisted := teamModuleOf(t, state)
	got = teamSlots(t, persisted[0])
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("落盘队 0 槽位[%d] = %q，想要 %q", i, got[i], want[i])
		}
	}
}

func TestTeamSetSecondTeamByName(t *testing.T) {
	s, _ := teamFixture(t)
	s.cleared102 = true
	req, _ := hex.DecodeString(teamSetReqHex)
	if code, _ := postTeamSet(t, s, req); code != http.StatusOK {
		t.Fatalf("first set status = %d", code)
	}
	// 第 2 队（#1=1，队名 GBK「第2队」）放两个槽位。
	slot := func(suit, uid string) []byte {
		b := pbwire.AppendBytes(nil, 1, []byte(suit))
		return pbwire.AppendBytes(b, 2, []byte(uid))
	}
	req2 := pbwire.AppendUvarint(nil, 1, 1)
	req2 = pbwire.AppendBytes(req2, 2, []byte{0xb5, 0xda, '2', 0xb6, 0xd3})
	req2 = pbwire.AppendBytes(req2, 3, slot("suit_Lynn_2", "aaaa00000000000000000001"))
	req2 = pbwire.AppendBytes(req2, 3, slot("suit_Rana_1", "aaaa00000000000000000002"))
	if code, _ := postTeamSet(t, s, req2); code != http.StatusOK {
		t.Fatalf("second set status = %d", code)
	}
	teams := teamModuleOf(t, s.loginBody)
	var entries []pbwire.Field
	for _, f := range teams {
		if f.Num == 1 && f.Wire == 2 {
			entries = append(entries, f)
		}
	}
	if len(entries) != 6 {
		t.Fatalf("队伍数 = %d，想要 6", len(entries))
	}
	if got := teamSlots(t, entries[1]); len(got) != 2 || got[0] != "suit_Lynn_2" || got[1] != "suit_Rana_1" {
		t.Fatalf("队 1 槽位 = %v", got)
	}
	if got := teamSlots(t, entries[0]); len(got) != 4 || got[0] != "suit_Lynn_2" || got[3] != "suit_Rana_1" {
		t.Fatalf("队 0 被误改：%v", got)
	}
}

func TestTeamSetTutorialReplayDuringTutorial(t *testing.T) {
	s, _ := teamFixture(t)
	s.cleared102 = false
	code, body := postTeamSet(t, s, []byte{})
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if !bytes.Contains(body, []byte("suit_Kart_1")) {
		t.Fatal("教学阶段应回放含教学角色的抓包")
	}
}

func TestTeamSetTutorialReplayGrantsKartSuitBeforeGacha(t *testing.T) {
	s, _ := teamFixture(t)
	s.cleared102 = false
	s.offlineAccount = &offlineAccountState{FreshStart: true}
	s.loginBody = replayForProgress(t, "login_initial")
	s.offlineStarterLogin = s.loginBody
	s.gachaCount = 0
	if bytes.Contains(loginModuleBlock(s.loginBody, 5), []byte("suit_Kart_1")) {
		t.Fatal("login_initial fixture 已含 suit_Kart_1，测试前提不成立")
	}
	code, body := postTeamSet(t, s, []byte{})
	if code != http.StatusOK {
		t.Fatalf("status = %d body=%s", code, body)
	}
	if !bytes.Contains(body, []byte("suit_Kart_1")) {
		t.Fatal("教学队伍回放应仍含 suit_Kart_1")
	}
	if !bytes.Contains(loginModuleBlock(s.loginBody, 5), []byte("suit_Kart_1")) {
		t.Fatal("教学队伍回放前未把 suit_Kart_1 补进当前账号登录快照")
	}
	assertSavedProgress(t, s)
}

func TestLoginSeedsKartSuitBeforeTutorialStage(t *testing.T) {
	s, _ := teamFixture(t)
	s.cleared102 = false
	s.offlineAccount = &offlineAccountState{FreshStart: true}
	s.loginBody = replayForProgress(t, "login_initial")
	s.offlineStarterLogin = s.loginBody
	s.gachaCount = 0
	login := func() []byte {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/login", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("login status = %d body=%s", w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	body := login()
	if !bytes.Contains(loginModuleBlock(body, 5), []byte("suit_Kart_1")) {
		t.Fatal("/login 响应未携带 1-1 教学队伍所需的 suit_Kart_1")
	}
	if again := loginModuleBlock(login(), 5); !bytes.Equal(again, loginModuleBlock(body, 5)) {
		t.Fatal("重复登录不应重复追加 suit_Kart_1 条目")
	}
}
