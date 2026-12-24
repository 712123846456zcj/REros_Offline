package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func stageFixtureServer(t *testing.T) *Server {
	t.Helper()
	s := gachaFixture(t)
	if len(s.stageRewards) == 0 {
		t.Skip("login 顶层 #3 关卡奖励表缺失，跳过")
	}
	return s
}

// stageEntryOf 从执行到 module 11 的 campaign 消息里取指定关卡条目 + 当前章节星数合计。
func stageEntryOf(t *testing.T, campaign []byte, stageID string) ([]byte, uint64) {
	t.Helper()
	for _, group := range stageProjectionChildren(t, campaign, 1) {
		if protoStringField(group, 1) != "Easy" {
			continue
		}
		for _, chapters := range stageProjectionChildren(t, group, 2) {
			for _, chapter := range stageProjectionChildren(t, chapters, 1) {
				if protoStringField(chapter, 1) != stageEasyChapter1 {
					continue
				}
				total := stageProjectionVar(t, chapter, 5)
				for _, st := range stageProjectionChildren(t, chapter, 3) {
					if protoStringField(st, 1) == stageID {
						return st, total
					}
				}
			}
		}
	}
	t.Fatalf("stage %s not found in campaign", stageID)
	return nil, 0
}

func stageCount(t *testing.T, entry []byte, num int) int {
	t.Helper()
	return len(stageProjectionChildren(t, entry, num))
}

func stageSettlementBody(id string) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte("Main"))
	b = pbwire.AppendBytes(b, 2, []byte(stageEasyChapter1))
	b = pbwire.AppendBytes(b, 3, []byte(id))
	data := pbwire.AppendUvarint(nil, 1, 1)
	data = pbwire.AppendBytes(data, 2, pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 1, []byte("ActionCount"))))
	return pbwire.AppendBytes(b, 4, data)
}

// stageStorySettlementBody 复刻 15:52 日志里 PATCH /stage/MainStageAvg01C 的 88B 请求：
// {#1 "Main", #2 "MainEasy1", #3 id, #4{ #1: 1 }, #5 base64, #8 "[]"}。
func stageStorySettlementBody(id string) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte("Main"))
	b = pbwire.AppendBytes(b, 2, []byte(stageEasyChapter1))
	b = pbwire.AppendBytes(b, 3, []byte(id))
	b = pbwire.AppendBytes(b, 4, pbwire.AppendUvarint(nil, 1, 1))
	b = pbwire.AppendBytes(b, 5, []byte("g4brljVjLyUyrfQvj4CTs5N7YgqwbtkRfRGMqaoqeA="))
	b = pbwire.AppendBytes(b, 8, []byte("[]"))
	return b
}

// TestStageStoryClearSettles 剧情（AVG）关通关：按表发首通（无星、无掉落）、写清况、不涨星数、不可扫荡。
func TestStageStoryClearSettles(t *testing.T) {
	s := stageFixtureServer(t)
	s.stageStars = map[string]int{stage102ID: stageClearStars, stage103ID: stageClearStars}
	beforeGem := itemCountOf(t, s.loginBody, "gem")
	beforeGold := itemCountOf(t, s.loginBody, "gold")

	const storyID = "MainStageAvg01C"
	body := stageStorySettlementBody(storyID)
	if id, ok := stageStoryClearRequest(body); !ok || id != storyID {
		t.Fatalf("stageStoryClearRequest = (%q, %v), want (%s, true)", id, ok, storyID)
	}
	if _, ok := stageClearRequest(body); ok {
		t.Fatal("stageClearRequest should not claim a story request (no battle stats)")
	}

	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/stage/"+storyID, bytes.NewReader(body)))
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("PATCH /stage/%s: status %d len %d", storyID, w.Code, w.Body.Len())
	}
	if groups := stageProjectionChildren(t, w.Body.Bytes(), 1); len(groups) != 1 {
		t.Fatalf("story delta groups = %d, want 1 (first-clear only)", len(groups))
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeGem+30 {
		t.Fatalf("gem after story = %d, want %d", got, beforeGem+30)
	}
	if got := itemCountOf(t, s.loginBody, "gold"); got != beforeGold {
		t.Fatalf("gold after story = %d, want %d (story has no drops)", got, beforeGold)
	}
	if stars, ok := s.stageStars[storyID]; !ok || stars != 0 {
		t.Fatalf("stageStars[%s] = (%d, %v), want (0, true)", storyID, stars, ok)
	}

	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, campaign, err := loginModule(blocks, 11)
	if err != nil || len(campaign) == 0 {
		t.Fatalf("campaign module missing: %v", err)
	}
	entry, total := stageEntryOf(t, campaign, storyID)
	if stageProjectionVar(t, entry, 2) != 1 || total != 6+2*stageClearStars {
		t.Fatalf("story not settled in snapshot: total=%d entry=%x", total, entry)
	}
	avgB, _ := stageEntryOf(t, campaign, "MainStageAvg01B")
	if stageProjectionVar(t, avgB, 2) != 1 {
		t.Fatalf("story node before settled story should be marked cleared: %x", avgB)
	}

	// 再次进入剧情关：不重复发首通。
	w2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(w2, httptest.NewRequest(http.MethodPatch, "/stage/"+storyID, bytes.NewReader(body)))
	if w2.Code != http.StatusOK {
		t.Fatalf("repeat story PATCH status %d", w2.Code)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeGem+30 {
		t.Fatalf("gem after repeat story = %d, want %d (no double first-clear)", got, beforeGem+30)
	}

	// 剧情关不进扫荡。
	skip := pbwire.AppendBytes(nil, 1, []byte("Main"))
	skip = pbwire.AppendBytes(skip, 3, []byte(stageEasyChapter1))
	skip = pbwire.AppendBytes(skip, 4, []byte(storyID))
	skip = pbwire.AppendUvarint(skip, 5, 1)
	w3 := httptest.NewRecorder()
	s.Handler().ServeHTTP(w3, httptest.NewRequest(http.MethodPost, "/stage_skip", bytes.NewReader(skip)))
	if w3.Code != http.StatusConflict {
		t.Fatalf("skip story stage status = %d, want 409", w3.Code)
	}
}

// TestStageRewardTableMatchesPreview 验证服务端解析出的关卡奖励表与客户端「固定奖励」面板同源（/login #3）。
func TestStageRewardTableMatchesPreview(t *testing.T) {
	s := stageFixtureServer(t)
	if len(s.stageRewards) < 5000 {
		t.Fatalf("stage reward table has %d entries, want the full preview table (5450)", len(s.stageRewards))
	}
	rw := s.stageRewards["MainStageEasy0104"]
	if rw == nil {
		t.Fatal("MainStageEasy0104 missing from reward table")
	}
	wantFirst := []stageRewardItem{
		{ID: "gem", Kind: "Gem", Count: 30},
		{ID: "gold", Kind: "Gold", Count: 1500},
		{ID: "exp_suit_0", Kind: "BattleSuitExp", Count: 5},
	}
	if len(rw.First) != len(wantFirst) {
		t.Fatalf("first clear items = %+v, want %+v", rw.First, wantFirst)
	}
	for i, want := range wantFirst {
		if rw.First[i] != want {
			t.Fatalf("first clear item %d = %+v, want %+v", i, rw.First[i], want)
		}
	}
	if len(rw.Drops) != 1 || rw.Drops[0].Item != (stageRewardItem{ID: "gold", Kind: "Gold", Count: 1000}) || rw.Drops[0].Prob != 1 {
		t.Fatalf("drops = %+v, want gold x1000 prob 1", rw.Drops)
	}
}

// TestStageClearGrantsPreviewRewards 验证通关结算按预览表发首通+固定掉落、写回战役进度且二次通关不重复发。
func TestStageClearGrantsPreviewRewards(t *testing.T) {
	s := stageFixtureServer(t)
	s.stageStars[stage102ID] = stageClearStars
	s.stageStars[stage103ID] = stageClearStars

	const stageID = "MainStageEasy0104"
	before := map[string]uint64{}
	for _, id := range []string{"gem", "gold", "exp_suit_0"} {
		before[id] = itemCountOf(t, s.loginBody, id)
	}

	s.mu.Lock()
	delta, status, err := s.commitStageClearLocked(stageID, stageID, func() float64 { return 0.5 })
	s.mu.Unlock()
	if err != nil || status != http.StatusOK || len(delta) == 0 {
		t.Fatalf("commitStageClearLocked = (%d bytes, %d, %v)", len(delta), status, err)
	}

	// 1) 发奖：首通 gem 30 / gold 1500 / exp_suit_0 5 + 固定掉落 gold 1000。
	for id, add := range map[string]uint64{"gem": 30, "gold": 2500, "exp_suit_0": 5} {
		if got := itemCountOf(t, s.loginBody, id); got != before[id]+add {
			t.Fatalf("item %s = %d, want %d (+%d)", id, got, before[id]+add, add)
		}
	}

	// 2) 战役进度写进快照模块 11：1-2/1-3 投影落盘 + 1-4 通关，星数合计 6+3*3=15。
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, campaign, err := loginModule(blocks, 11)
	if err != nil || len(campaign) == 0 {
		t.Fatalf("campaign module missing: %v", err)
	}
	entry, total := stageEntryOf(t, campaign, stageID)
	if stageProjectionVar(t, entry, 2) != 1 || stageCount(t, entry, 3) != 3 || total != 15 {
		t.Fatalf("stage 0104 not settled in snapshot: total=%d entry=%x", total, entry)
	}
	if _, seen := s.stageStars[stageID]; !seen {
		t.Fatal("stageStars missing settled stage")
	}

	// 3) 响应 delta：3 个 #1 组（首通/掉落/星标）+ #2 背包与战役模块 + #4/#5。
	top, err := pbwire.Decode(delta)
	if err != nil {
		t.Fatal(err)
	}
	groups, modules := 0, map[int]bool{}
	var rev, five uint64
	for _, f := range top {
		switch {
		case f.Num == 1 && f.Wire == 2:
			groups++
		case f.Num == 2 && f.Wire == 2:
			if fs, err := pbwire.Decode(f.Data); err == nil && len(fs) > 0 {
				modules[fs[0].Num] = true
			}
		case f.Num == 4:
			rev = f.Var
		case f.Num == 5:
			five = f.Var
		}
	}
	if groups != 3 || rev == 0 || five != 1 {
		t.Fatalf("delta shape: groups=%d rev=%d five=%d", groups, rev, five)
	}
	if !modules[3] || !modules[11] {
		t.Fatalf("delta modules = %v, want inventory(3) + campaign(11)", modules)
	}

	// 4) 二次通关：只发固定掉落（gold 1000），星数不重复累计。
	s.mu.Lock()
	delta2, status2, err2 := s.commitStageClearLocked(stageID, stageID, func() float64 { return 0.5 })
	s.mu.Unlock()
	if err2 != nil || status2 != http.StatusOK || len(delta2) == 0 {
		t.Fatalf("second clear = (%d bytes, %d, %v)", len(delta2), status2, err2)
	}
	if got := itemCountOf(t, s.loginBody, "gold"); got != before["gold"]+3500 {
		t.Fatalf("gold after repeat = %d, want %d", got, before["gold"]+3500)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != before["gem"]+30 {
		t.Fatalf("gem after repeat = %d, want %d (no double first-clear)", got, before["gem"]+30)
	}
	_, blocks, _ = splitBlk2(s.loginBody)
	_, _, campaign, _ = loginModule(blocks, 11)
	entry, total = stageEntryOf(t, campaign, stageID)
	if total != 15 || stageCount(t, entry, 3) != 3 {
		t.Fatalf("repeat clear changed stars: total=%d entry=%x", total, entry)
	}
}

// TestStageSkipGrantsDrops 扫荡：已通关关卡按掉落表发固定掉落（不发首通），未通关关卡 409。
func TestStageSkipGrantsDrops(t *testing.T) {
	s := stageFixtureServer(t)
	s.stageStars = map[string]int{stage102ID: stageClearStars, stage103ID: stageClearStars}
	beforeGold := itemCountOf(t, s.loginBody, "gold")
	beforeGem := itemCountOf(t, s.loginBody, "gem")

	body := pbwire.AppendBytes(nil, 1, []byte("Main"))
	body = pbwire.AppendBytes(body, 3, []byte(stageEasyChapter1))
	body = pbwire.AppendBytes(body, 4, []byte(stage103ID))
	body = pbwire.AppendUvarint(body, 5, 1)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/stage_skip", bytes.NewReader(body)))
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("POST /stage_skip: status %d len %d", w.Code, w.Body.Len())
	}
	if groups := len(stageProjectionChildren(t, w.Body.Bytes(), 1)); groups != 1 {
		t.Fatalf("skip response groups = %d, want 1 (drops only)", groups)
	}
	if got := itemCountOf(t, s.loginBody, "gold"); got != beforeGold+1000 {
		t.Fatalf("gold after skip = %d, want %d", got, beforeGold+1000)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeGem {
		t.Fatalf("gem after skip = %d, want %d (no first-clear)", got, beforeGem)
	}

	body2 := pbwire.AppendBytes(nil, 1, []byte("Main"))
	body2 = pbwire.AppendBytes(body2, 3, []byte(stageEasyChapter1))
	body2 = pbwire.AppendBytes(body2, 4, []byte("MainStageEasy0104"))
	body2 = pbwire.AppendUvarint(body2, 5, 1)
	w2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(w2, httptest.NewRequest(http.MethodPost, "/stage_skip", bytes.NewReader(body2)))
	if w2.Code != http.StatusConflict {
		t.Fatalf("skip uncleared stage status = %d, want 409", w2.Code)
	}
}

// TestStageClearRequestShape 用 1-1 抓包请求验证结算形态判定。
func TestStageClearRequestShape(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "stage_easy0101_req.proto"))
	if err != nil {
		t.Skipf("stage_easy0101_req.proto 缺失，跳过: %v", err)
	}
	id, ok := stageClearRequest(body)
	if !ok || id != "MainStageEasy0101" {
		t.Fatalf("stageClearRequest = (%q, %v), want (MainStageEasy0101, true)", id, ok)
	}
	for name, b := range map[string][]byte{
		"nil":      nil,
		"garbage":  {0xff, 0xff},
		"no stats": pbwire.AppendBytes(pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("Main")), 3, []byte("MainStageEasy0104")), 4, pbwire.AppendUvarint(nil, 1, 1)),
		"not Main": stageSettlementBody("MainStageEasy0104")[2:],
	} {
		if _, ok := stageClearRequest(b); ok {
			t.Fatalf("%s: stageClearRequest should reject", name)
		}
	}
}

// TestStageClearRouteSettlesAndProjects 走完整路由：PATCH /stage/0104 发奖 + /player/partial 投影同步。
func TestStageClearRouteSettlesAndProjects(t *testing.T) {
	s := stageFixtureServer(t)
	s.stageStars[stage102ID] = stageClearStars
	s.stageStars[stage103ID] = stageClearStars
	partial, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "player_partial_after_gacha2.proto"))
	if err != nil {
		t.Skipf("player_partial_after_gacha2.proto 缺失，跳过: %v", err)
	}
	s.partialBody, s.partialAfterBody, s.partialAfterGacha2Body = partial, partial, partial
	s.cleared = true

	patch := httptest.NewRequest(http.MethodPatch, "/stage/MainStageEasy0104", bytes.NewReader(stageSettlementBody("MainStageEasy0104")))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, patch)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("PATCH /stage/MainStageEasy0104: status %d len %d", w.Code, w.Body.Len())
	}
	if groups := len(stageProjectionChildren(t, w.Body.Bytes(), 1)); groups != 3 {
		t.Fatalf("settlement response groups = %d, want 3", groups)
	}

	get := httptest.NewRecorder()
	s.Handler().ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/player/partial?proj=main_campaign", nil))
	if get.Code != http.StatusOK {
		t.Fatalf("partial status %d", get.Code)
	}
	body := get.Body.Bytes()
	var campaign []byte
	for _, mod := range stageProjectionChildren(t, body, 2) {
		for _, c := range stageProjectionChildren(t, mod, 11) {
			campaign = c
		}
	}
	if len(campaign) == 0 {
		t.Fatal("partial response missing campaign module")
	}
	entry, total := stageEntryOf(t, campaign, "MainStageEasy0104")
	if stageProjectionVar(t, entry, 2) != 1 || stageCount(t, entry, 3) != 3 || total != 15 {
		t.Fatalf("partial projection not updated: total=%d entry=%x", total, entry)
	}
	// 重开服务端（重新载入 progress.json）后进度仍在。
	reloaded := &Server{loginBody: s.loginBody, stateDir: s.stateDir}
	reloaded.log = s.log
	reloaded.loadProgress()
	if reloaded.stageStars["MainStageEasy0104"] != stageClearStars {
		t.Fatalf("progress.json lost settled stage: %+v", reloaded.stageStars)
	}
}

// TestStageClearGrantsPlayerExp 通关按 Stages.StageExp 给玩家经验并写 profile 模块（#6/#7），delta 带模块 2。
func TestStageClearGrantsPlayerExp(t *testing.T) {
	s := stageFixtureServer(t)
	s.stageStars = map[string]int{stage102ID: stageClearStars, stage103ID: stageClearStars}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, prof, err := loginModule(blocks, 2)
	if err != nil || len(prof) == 0 {
		t.Fatalf("profile module missing: %v", err)
	}
	before, ok := parseProfileProgress(prof)
	if !ok || before.need == 0 {
		t.Fatalf("profile progress = %+v ok=%v", before, ok)
	}
	const id = "MainStageEasy0104"
	gain := s.stageExp[id]
	if gain == 0 {
		t.Fatalf("stageExp[%s] missing", id)
	}

	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/stage/"+id, bytes.NewReader(stageSettlementBody(id))))
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("PATCH /stage/%s: status %d len %d", id, w.Code, w.Body.Len())
	}

	wantLevel, wantExp, wantNeed := before.level, before.exp+gain, before.need
	for wantNeed > 0 && wantExp >= wantNeed {
		wantExp -= wantNeed
		wantLevel++
		wantNeed = s.expToNext(int(wantLevel))
	}
	_, blocks, err = splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, prof, err = loginModule(blocks, 2)
	if err != nil {
		t.Fatal(err)
	}
	after, ok := parseProfileProgress(prof)
	if !ok {
		t.Fatal("profile progress unreadable after clear")
	}
	if after.level != wantLevel || after.exp != wantExp || after.need != wantNeed {
		t.Fatalf("profile progress = %+v, want level=%d exp=%d need=%d", after, wantLevel, wantExp, wantNeed)
	}
	if after.level == before.level && after.exp == before.exp {
		t.Fatal("player exp did not change after stage clear")
	}
	mods := deltaMods(t, w.Body.Bytes())
	if _, ok := mods[2]; !ok {
		t.Fatalf("delta missing module 2 (profile): mods=%v", deltaModuleNums(mods))
	}
}

func deltaModuleNums(m map[int][]byte) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestStageInstanceRewardsGoToOwnModules 1-8 首通含 1 件 BattleSuit（suit_Misa_3）与 6 件 Equipment（eqpt_*）：
// 实例类不进背包模块 3，写进模块 5 / 8；delta 带上这两个模块；背包里的堆叠货币照常累加。
func TestStageInstanceRewardsGoToOwnModules(t *testing.T) {
	s := stageFixtureServer(t)
	s.stageStars = map[string]int{stage102ID: stageClearStars, stage103ID: stageClearStars}
	const id = "MainStageEasy0108"
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/stage/"+id, bytes.NewReader(stageSettlementBody(id))))
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("PATCH /stage/%s: %d", id, w.Code)
	}
	body := w.Body.Bytes()
	if itemCountOf(t, s.loginBody, "suit_Misa_3") != 0 {
		t.Fatal("suit_Misa_3 leaked into inventory module 3")
	}
	if itemCountOf(t, s.loginBody, "eqpt_T1_Def_earrings_Green") != 0 {
		t.Fatal("equipment leaked into inventory module 3")
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, suitMod, err := loginModule(blocks, 5)
	if err != nil {
		t.Fatal(err)
	}
	foundSuit := false
	for _, e := range gachaEntriesOf(suitMod) {
		st := testBytesField(t, e.Data, 2)
		if protoStringField(st, 2) == "suit_Misa_3" {
			foundSuit = true
		}
	}
	if !foundSuit {
		t.Fatalf("module 5 missing suit_Misa_3 instance")
	}
	_, _, equipMod, err := loginModule(blocks, 8)
	if err != nil {
		t.Fatal(err)
	}
	equips := gachaEntriesOf(equipMod)
	if len(equips) != 6 {
		t.Fatalf("module 8 entries = %d, want 6", len(equips))
	}
	for _, e := range equips {
		st := testBytesField(t, e.Data, 2)
		if id := protoStringField(st, 2); !strings.HasPrefix(id, "eqpt_") {
			t.Fatalf("module 8 entry item = %q, want eqpt_*", id)
		}
		fs, derr := pbwire.Decode(st)
		if derr != nil {
			t.Fatal(derr)
		}
		statsOK := false
		for _, f := range fs {
			if f.Num != 5 || f.Wire != 2 {
				continue
			}
			kv, kerr := pbwire.Decode(f.Data)
			if kerr != nil {
				t.Fatal(kerr)
			}
			var k, v string
			for _, one := range kv {
				if one.Num == 1 {
					k = string(one.Data)
				}
				if one.Num == 2 {
					v = string(one.Data)
				}
			}
			if k == "Stats" && strings.Contains(v, "BaseValue") {
				statsOK = true
			}
		}
		if !statsOK {
			t.Fatalf("equipment state customData missing Stats json")
		}
	}
	mods := deltaMods(t, body)
	if _, ok := mods[5]; !ok {
		t.Fatal("delta missing battle suit module 5")
	}
	if _, ok := mods[8]; !ok {
		t.Fatal("delta missing equipment module 8")
	}
}

func testBytesField(t *testing.T, b []byte, num int) []byte {
	t.Helper()
	fs, err := pbwire.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if f.Num == num && f.Wire == 2 {
			return f.Data
		}
	}
	return nil
}
