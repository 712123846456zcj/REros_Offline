package offline

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func gachaFixture(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	replay := filepath.Join(dir, "replay")
	if err := os.MkdirAll(replay, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login.proto", "gacha_play.proto", "gacha_play2.proto"} {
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
	if err := s.LoadExchangeTable(filepath.Join("..", "..", "data", "tables", "item_exchange.csv")); err != nil {
		t.Skipf("item_exchange.csv 缺失，跳过: %v", err)
	}
	if err := s.LoadPlayerLevels(filepath.Join("..", "..", "data", "tables", "player_levels.csv")); err != nil {
		t.Skipf("player_levels.csv 缺失，跳过: %v", err)
	}
	if err := s.LoadStageExp(filepath.Join("..", "..", "data", "tables", "stage_exp.csv")); err != nil {
		t.Skipf("stage_exp.csv 缺失，跳过: %v", err)
	}
	if err := s.LoadEquipmentTables(filepath.Join("..", "..", "data", "tables")); err != nil {
		t.Skipf("equipment*.csv 缺失，跳过: %v", err)
	}
	if err := s.LoadBattleSuitExp(filepath.Join("..", "..", "data", "tables", "battle_suit_exp_to_level.csv"), filepath.Join("..", "..", "data", "tables", "battle_suit_exp_items.csv")); err != nil {
		t.Skipf("battle_suit_exp*.csv 缺失，跳过: %v", err)
	}
	s.cleared102 = true
	return s
}

// giveAllGachaCurrency 给所有池涉及的消耗/抽卡/保底货币都塞满 5000。
func giveAllGachaCurrency(t *testing.T, s *Server) {
	t.Helper()
	need := map[string]string{}
	for _, id := range []string{"gem", "diamond", "gold", "luck_resident", "luck_event001", "luck_artifact", "luck_event003"} {
		if typ, ok := gachaItemType(s, id); ok {
			need[id] = typ
		}
	}
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pools {
		for _, u := range p.units {
			for _, c := range u.costs {
				if typ, ok := gachaItemType(s, c.id); ok {
					need[c.id] = typ
				}
			}
		}
		for _, id := range []string{p.luckID, p.ticketID} {
			if id == "" {
				continue
			}
			if typ, ok := gachaItemType(s, id); ok {
				need[id] = typ
			}
		}
	}
	for id, typ := range need {
		cur := itemCountOf(t, s.loginBody, id)
		if cur >= 100000 {
			continue
		}
		next, _, err := GiveItem(s.loginBody, id, typ, int64(100000-cur))
		if err != nil {
			t.Fatalf("give %s: %v", id, err)
		}
		s.loginBody = next
	}
	synced, err := syncAllPoolBalances(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = synced
	if refreshed, err := s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	} else {
		s.loginBody = refreshed
	}
}

func gachaItemType(s *Server, id string) (string, bool) {
	for _, it := range s.items {
		if it.ID == id {
			return it.Type, true
		}
	}
	return "", false
}

func itemCountOf(t *testing.T, login []byte, id string) uint64 {
	t.Helper()
	inv, err := Inventory(login)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range inv {
		if it.ID == id {
			return it.Count
		}
	}
	return 0
}

func poolOf(t *testing.T, login []byte, id string) *gachaPool {
	t.Helper()
	pools, err := parseGachaPools(login)
	if err != nil {
		t.Fatal(err)
	}
	p := pools[id]
	if p == nil {
		t.Fatalf("pool %s missing", id)
	}
	return p
}

func moduleEntryCount(t *testing.T, login []byte, num int) int {
	t.Helper()
	mods := loginMods(t, login)
	data := gachaBytes(mods[num], num)
	if len(data) == 0 {
		return 0
	}
	n := 0
	for _, e := range gachaEntriesOf(data) {
		if e.Num == 1 {
			n++
		}
	}
	return n
}

func deltaRecords(t *testing.T, delta []byte) [][]byte {
	t.Helper()
	top := gachaBytes(delta, 1)
	grp := gachaBytes(top, 1)
	if grp == nil {
		return nil
	}
	fs, err := pbwire.Decode(grp)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]byte, 0, len(fs))
	for _, f := range fs {
		if f.Num == 1 && f.Wire == 2 {
			out = append(out, f.Data)
		}
	}
	return out
}

func TestGachaPoolConfig(t *testing.T) {
	s := gachaFixture(t)
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) < 10 {
		t.Fatalf("expected all pools parsed, got %d", len(pools))
	}
	p := pools[residentPool]
	if p == nil {
		t.Fatal("GachaResident missing")
	}
	u1, ok := p.findUnit(residentUnit)
	if !ok || u1.mult != 1 || len(u1.costs) != 1 || u1.costs[0].id != residentTicket || u1.costs[0].count != 1 {
		t.Fatalf("unit01 parsed wrong: %+v", u1)
	}
	u10, ok := p.findUnit("ResidentBattlesuitUnit10")
	if !ok || u10.mult != 10 {
		t.Fatalf("unit10 parsed wrong: %+v", u10)
	}
	if p.luckID != residentLuck || p.ticketID != residentTicket || p.counterID != residentPool {
		t.Fatalf("pool state parsed wrong: luck=%q ticket=%q counterID=%q", p.luckID, p.ticketID, p.counterID)
	}
	// 26 现有战装 + 111 补齐的可玩战装 + 48 神器 = 185。
	if len(p.rewards) != 185 {
		t.Fatalf("resident rewards=%d, want 185", len(p.rewards))
	}
}

func TestGachaDrawAllPoolsAndUnits(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(pools))
	for id := range pools {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		for _, u := range pools[id].units {
			before := s.loginBody
			drawsBefore := poolOf(t, before, id).draws
			counterBefore := poolOf(t, before, id).counter
			suitsBefore := moduleEntryCount(t, before, 5)
			artsBefore := moduleEntryCount(t, before, 7)
			luckBefore := itemCountOf(t, before, pools[id].luckID)

			delta, status, err := s.commitGachaDrawLocked(id, u.name, func() float64 { return 0.5 })
			if status != http.StatusOK || err != nil {
				t.Fatalf("%s/%s: status=%d err=%v", id, u.name, status, err)
			}
			after := s.loginBody
			p := poolOf(t, after, id)
			if p.draws != drawsBefore+u.mult {
				t.Fatalf("%s/%s: draws %d -> %d", id, u.name, drawsBefore, p.draws)
			}
			if p.counter != counterBefore+u.mult {
				t.Fatalf("%s/%s: counter %d -> %d", id, u.name, counterBefore, p.counter)
			}
			for _, c := range u.costs {
				if got, want := itemCountOf(t, after, c.id), itemCountOf(t, before, c.id)-c.count*u.mult; got != want {
					t.Fatalf("%s/%s: %s %d -> %d want %d", id, u.name, c.id, itemCountOf(t, before, c.id), got, want)
				}
			}
			recs := deltaRecords(t, delta)
			if len(recs) < int(u.mult) {
				t.Fatalf("%s/%s: delta records=%d, want >= %d", id, u.name, len(recs), u.mult)
			}
			t.Logf("%s/%s: records=%d suits %d->%d arts %d->%d luck %d->%d",
				id, u.name, len(recs), suitsBefore, moduleEntryCount(t, after, 5), artsBefore, moduleEntryCount(t, after, 7),
				luckBefore, itemCountOf(t, after, pools[id].luckID))
			dm := deltaMods(t, delta)
			if dm[6] == nil || dm[3] == nil {
				t.Fatalf("%s/%s: delta missing pool/inventory module", id, u.name)
			}
		}
	}
}

func TestGachaNotEnough(t *testing.T) {
	s := gachaFixture(t)
	// 把古神契约清零。
	cur := itemCountOf(t, s.loginBody, residentTicket)
	if cur > 0 {
		next, _, err := GiveItem(s.loginBody, residentTicket, "GachaTicket", -int64(cur))
		if err != nil {
			t.Fatal(err)
		}
		s.loginBody = next
	}
	before := append([]byte(nil), s.loginBody...)
	_, status, err := s.commitGachaDrawLocked(residentPool, residentUnit, func() float64 { return 0.5 })
	if status != http.StatusConflict || err == nil {
		t.Fatalf("status=%d err=%v, want 409", status, err)
	}
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("login mutated on rejected draw")
	}
}

func TestGachaPityForcesHighRarity(t *testing.T) {
	s := gachaFixture(t)
	p := poolOf(t, s.loginBody, residentPool)
	// 找一条保底：把 remain 压到 1（下一抽触发）。
	for i := range p.promises {
		if p.promises[i].level == 2 {
			p.promises[i].remain = 1
		}
	}
	for _, d := range []float64{0.0, 0.01, 0.3, 0.5, 0.99} {
		r := s.pickGachaReward(p, d)
		if s.rewardLevel(r.id, r.kind) != 2 {
			t.Fatalf("draw=%.2f picked %s(%s) level=%d, want SSR(2)", d, r.id, r.kind, s.rewardLevel(r.id, r.kind))
		}
	}
	p.updateGachaPromises("BattleSuit", 2)
	for _, pr := range p.promises {
		if pr.remain != pr.total {
			t.Fatalf("promise after SSR should reset to total=%d, got %d", pr.total, pr.remain)
		}
	}
	// 未命中任何保底：各级 remain 都 -1。
	p2 := poolOf(t, s.loginBody, residentPool)
	p2.promises[0].remain, p2.promises[1].remain = 5, 3
	p2.updateGachaPromises("Artifact", 0)
	if p2.promises[0].remain != 4 || p2.promises[1].remain != 2 {
		t.Fatalf("miss promise not decremented: %+v / %+v", p2.promises[0], p2.promises[1])
	}
	// 出 SSR（等级 2）同时满足 SSR 与 SR 两档保底，两档都重置。
	p2.promises[0].remain, p2.promises[1].remain = 5, 3
	p2.updateGachaPromises("BattleSuit", 2)
	if p2.promises[0].remain != p2.promises[0].total || p2.promises[1].remain != p2.promises[1].total {
		t.Fatalf("SSR hit should reset both promises: %+v / %+v", p2.promises[0], p2.promises[1])
	}
}

func TestGachaDefaultOwnedSSRStillDrawsAndSettles(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	pool := poolOf(t, s.loginBody, residentPool)
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, suits, err := loginModule(blocks, 5)
	if err != nil || idx < 0 {
		t.Fatalf("suit module: %v", err)
	}
	suits = bytes.Clone(suits) // The decoded field aliases the full login snapshot.
	owned := ownedSuitStates(suits)
	ssr := make(map[string]bool)
	hasUnownedLower := false
	for _, r := range pool.effectiveRewards() {
		if r.kind != "BattleSuit" || r.weight <= 0 {
			continue
		}
		if s.rewardLevel(r.id, r.kind) != 2 {
			if owned[r.id] == nil {
				hasUnownedLower = true
			}
			continue
		}
		if ssr[r.id] {
			continue
		}
		ssr[r.id] = true
		if owned[r.id] != nil {
			continue
		}
		state, _, err := makeGachaInstance(s.gachaPlay2Body, r, r.id, "2", 1700000000)
		if err != nil {
			t.Fatal(err)
		}
		suits = pbwire.AppendBytes(suits, 1, gachaEntry(r.id, state))
	}
	if len(ssr) == 0 || !hasUnownedLower {
		t.Fatal("fixture needs SSR and an unowned lower-rarity suit")
	}
	blocks, err = setLoginModule(blocks, idx, 5, suits)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
	// First verify the normal lottery still includes SSRs even with no new SSR to award.
	hit := false
	for x := 0; x < 1000; x++ {
		r := s.pickGachaReward(pool, (float64(x)+0.5)/1000)
		if ssr[r.id] {
			hit = true
			break
		}
	}
	if !hit {
		t.Fatal("ordinary rolls no longer include SSR")
	}
	// Force the next SSR promise, leaving all lower rewards and weights untouched.
	for i, pr := range pool.promises {
		if pr.level == 2 {
			pr.remain = 1
			pool.fields[pool.promiseAt[i]].Data = encodeGachaPromise(pr)
		}
	}
	idx, _, module, err := loginModule(blocks, 6)
	if err != nil || idx < 0 {
		t.Fatalf("gacha module: %v", err)
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		if e.Num == 1 && e.Wire == 2 && protoStringField(e.Data, 1) == residentPool {
			entries[i].Data = gachaEntry(residentPool, encodeFields(pool.fields))
		}
	}
	blocks, err = setLoginModule(blocks, idx, 6, encodeFields(entries))
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
	before := s.loginBody
	delta, status, err := s.commitGachaDrawLocked(residentPool, residentUnit, func() float64 { return 0.5 })
	if status != http.StatusOK || err != nil {
		t.Fatalf("draw=%d, %v", status, err)
	}
	records := drawRecords(t, delta)
	if len(records) != 1 || !ssr[records[0].id] {
		t.Fatalf("owned SSR pity result=%v", records)
	}
	id := records[0].id
	expectedID, qty, err := s.duplicateSuitInscription(id, ownedSuitStates(suits)[id], gachaSuitEnergyPerDup)
	if err != nil {
		t.Fatal(err)
	}
	if got := invCount(t, s.loginBody, expectedID) - invCount(t, before, expectedID); got != qty {
		t.Fatalf("awaken inscription gain=%d, want %d", got, qty)
	}
	if !bytes.Equal(loginModuleBlock(s.loginBody, 5), loginModuleBlock(before, 5)) {
		t.Fatal("duplicate changed an owned suit, its rank or rarity")
	}
	for _, pr := range poolOf(t, s.loginBody, residentPool).promises {
		if pr.level == 2 && pr.remain != pr.total {
			t.Fatalf("SSR promise did not reset: %+v", pr)
		}
	}
}

func TestGachaTutorialReplayThenReal(t *testing.T) {
	s := gachaFixture(t)
	s.cleared102 = false
	body := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(residentPool)), 2, []byte(residentUnit))
	req := httptest.NewRequest(http.MethodPost, "/gacha/play", strings.NewReader(string(body)))
	w := httptest.NewRecorder()
	s.handleGachaPlay(w, req)
	if w.Code != http.StatusOK || s.gachaCount != 1 {
		t.Fatalf("tutorial replay: code=%d gachaCount=%d", w.Code, s.gachaCount)
	}
	if bytes.Equal(w.Body.Bytes(), s.loginBody) {
		t.Fatal("tutorial replay should not return the login snapshot")
	}
	s.cleared102 = true
	giveAllGachaCurrency(t, s)
	before := itemCountOf(t, s.loginBody, residentTicket)
	req = httptest.NewRequest(http.MethodPost, "/gacha/play", strings.NewReader(string(body)))
	w = httptest.NewRecorder()
	s.handleGachaPlay(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("real draw: code=%d body=%s", w.Code, w.Body.String())
	}
	if got := itemCountOf(t, s.loginBody, residentTicket); got != before-1 {
		t.Fatalf("ticket %d -> %d", before, got)
	}
	if len(w.Body.Bytes()) < 100 {
		t.Fatal("real draw response too small")
	}
	if s.gachaCount != 1 {
		t.Fatalf("real draw should not bump replay counter, got %d", s.gachaCount)
	}
}

func unitAffordable(t *testing.T, login []byte, poolID, unitName string) bool {
	t.Helper()
	pools, err := parseGachaPools(login)
	if err != nil {
		t.Fatal(err)
	}
	p := pools[poolID]
	if p == nil {
		t.Fatalf("pool %s missing", poolID)
	}
	for _, f := range p.fields {
		if f.Num != 3 || f.Wire != 2 || protoStringField(f.Data, 1) != unitName {
			continue
		}
		fs, _ := pbwire.Decode(gachaBytes(f.Data, 2))
		for _, g := range fs {
			if g.Num == 4 && g.Wire == 0 {
				return g.Var != 0
			}
		}
		return false
	}
	t.Fatalf("unit %s/%s missing", poolID, unitName)
	return false
}

// refreshGachaAffordable 必须让 #4 Affordable 跟着背包走：给够货币→true，清零→false，十连需要 ×mult。
func TestGachaAffordableRefresh(t *testing.T) {
	s := gachaFixture(t)
	// New() 启动时已经刷新过一次：Event052 单抽（gem 60 ≤ 90）应为 true。
	if !unitAffordable(t, s.loginBody, "Event052", "GachaEvent311Unit01") {
		t.Fatal("New() should refresh affordable flags")
	}
	// 用原始快照验证：gem=90、票=3 → Resident 单抽 true，Resident 十连 false（3票+60gem ×10 不够）。
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	if !unitAffordable(t, raw, residentPool, "ResidentBattlesuitUnit01") {
		t.Fatal("fixture sanity: resident single should be affordable in capture")
	}
	if unitAffordable(t, raw, residentPool, "ResidentBattlesuitUnit10") {
		t.Fatal("fixture sanity: resident ten-pull should not be affordable in capture")
	}
	// Event052 单抽消耗 gem 60（>0）：快照没置 #4 但 gem 90 够 → 刷新后应变成 true。
	if unitAffordable(t, raw, "Event052", "GachaEvent311Unit01") {
		t.Fatal("Event052 single should be false before refresh (capture omitted #4)")
	}
	refreshed, err := s.refreshGachaAffordable(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !unitAffordable(t, refreshed, "Event052", "GachaEvent311Unit01") {
		t.Fatal("Event052 single should become affordable after refresh")
	}
	if unitAffordable(t, refreshed, residentPool, "ResidentBattlesuitUnit10") {
		t.Fatal("resident ten-pull still unaffordable (3<30 tickets)")
	}
	// 给够票（十连要 3票+60gem 各 ×10 → 30票+600gem）→ 十连变 true。
	next, _, err := GiveItem(refreshed, residentTicket, "GachaTicket", 100)
	if err != nil {
		t.Fatal(err)
	}
	if next, _, err = GiveItem(next, "gem", "Gem", 5000); err != nil {
		t.Fatal(err)
	}
	refreshed, err = s.refreshGachaAffordable(next)
	if err != nil {
		t.Fatal(err)
	}
	if !unitAffordable(t, refreshed, residentPool, "ResidentBattlesuitUnit10") {
		t.Fatal("resident ten-pull should become affordable with 100 tickets")
	}
	// 清零 gem → Event052 单抽变回 false。
	curGem := itemCountOf(t, refreshed, "gem")
	next, _, err = GiveItem(refreshed, "gem", "Gem", -int64(curGem))
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err = s.refreshGachaAffordable(next)
	if err != nil {
		t.Fatal(err)
	}
	if unitAffordable(t, refreshed, "Event052", "GachaEvent311Unit01") {
		t.Fatal("Event052 single should turn false with 0 gems")
	}
}

func TestNewBattleSuitHasClientSlotKeysBeforeRestart(t *testing.T) {
	s := gachaFixture(t)
	r := gachaReward{id: "suit_Erin_halloween_1", kind: "BattleSuit", count: 1}
	state, revealed, err := makeGachaInstance(s.gachaPlay2Body, r, r.id, "3", 1767000000)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range [][]byte{state, revealed} {
		kv := itemCustomDataMap(body)
		for _, k := range equipSlotLegacy {
			if v, found := kv[k]; !found || v != "" {
				t.Fatalf("new suit slot %s = %q, found %t", k, v, found)
			}
		}
		if normalizeSuitSlots(kv) {
			t.Fatal("new suit would need slot migration on restart")
		}
	}
}
