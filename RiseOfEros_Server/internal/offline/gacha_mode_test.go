package offline

import (
	"net/http"
	"sort"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func protoVarintField(b []byte, num int) uint64 {
	fs, err := pbwire.Decode(b)
	if err != nil {
		return 0
	}
	for _, f := range fs {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	return 0
}

func TestGachaModeApplies(t *testing.T) {
	if gachaModeApplies(gachaMode{}, 1) {
		t.Fatal("empty mode must not apply")
	}
	if gachaModeApplies(gachaMode{Mode: "default"}, 10) {
		t.Fatal("default mode must not apply")
	}
	if !gachaModeApplies(gachaMode{Mode: "random_ssr"}, 1) || !gachaModeApplies(gachaMode{Mode: "random_ssr"}, 10) {
		t.Fatal("mult=0 must apply to both")
	}
	if gachaModeApplies(gachaMode{Mode: "random_ssr", Mult: 10}, 1) {
		t.Fatal("mult=10 must not apply to single draw")
	}
	if !gachaModeApplies(gachaMode{Mode: "random_ssr", Mult: 10}, 10) {
		t.Fatal("mult=10 must apply to ten draw")
	}
}

func TestGachaModePersistence(t *testing.T) {
	s := gachaFixture(t)
	s.gachaModes = map[string]gachaMode{
		"*":          {Mode: "random_ssr"},
		residentPool: {Mode: "pick_ssr", Target: "suit_Ines_7", Mult: 10},
		"GachaClear": {Mode: "default"},
	}
	if err := s.saveGachaModesLocked(); err != nil {
		t.Fatal(err)
	}
	r := &Server{stateDir: s.stateDir, log: s.log}
	r.loadGachaModesLocked()
	if _, ok := r.gachaModes["GachaClear"]; ok {
		t.Fatal("default mode should not be persisted")
	}
	m := r.gachaModeForLocked(residentPool)
	if m.Mode != "pick_ssr" || m.Target != "suit_Ines_7" || m.Mult != 10 {
		t.Fatalf("resident mode = %+v", m)
	}
	if got := r.gachaModeForLocked("SomeOtherPool"); got.Mode != "random_ssr" {
		t.Fatalf("wildcard fallback = %+v", got)
	}
}

func TestGachaModeRandomSSRDraw(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	s.gachaModes = map[string]gachaMode{residentPool: {Mode: "random_ssr", Mult: 10}}
	delta, status, err := s.commitGachaDrawLocked(residentPool, "ResidentBattlesuitUnit10", func() float64 { return 0.37 })
	if status != http.StatusOK || err != nil {
		t.Fatalf("draw: status=%d err=%v", status, err)
	}
	items := drawRecords(t, delta)
	if len(items) != 10 {
		t.Fatalf("items=%d, want 10", len(items))
	}
	for _, it := range items {
		if lv := s.rewardLevel(it.id, it.kind); lv != 2 {
			t.Fatalf("record %s (%s) level=%d, want SSR(2)", it.id, it.kind, lv)
		}
	}
}

type drawRecord struct{ id, kind string }

// drawRecords 只取抽卡结果里的实例奖励（BattleSuit/Artifact），忽略 Luck/货币类记录。
func drawRecords(t *testing.T, delta []byte) []drawRecord {
	t.Helper()
	var out []drawRecord
	for _, rec := range deltaRecords(t, delta) {
		item := gachaBytes(gachaBytes(rec, 1), 1)
		id, kind := protoStringField(item, 1), protoStringField(item, 2)
		if kind == "BattleSuit" || kind == "Artifact" {
			out = append(out, drawRecord{id: id, kind: kind})
		}
	}
	return out
}

func TestGachaModePickSSRDraw(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	pool := pools[residentPool]
	if pool == nil {
		t.Fatal("resident pool missing")
	}
	var ssr []string
	for _, r := range pool.effectiveRewards() {
		if s.rewardLevel(r.id, r.kind) == 2 {
			ssr = append(ssr, r.id)
		}
	}
	if len(ssr) == 0 {
		t.Fatal("no SSR reward in resident pool")
	}
	sort.Strings(ssr)
	target := ssr[0]

	s.gachaModes = map[string]gachaMode{residentPool: {Mode: "pick_ssr", Target: target, Mult: 1}}
	delta, status, err := s.commitGachaDrawLocked(residentPool, residentUnit, func() float64 { return 0.42 })
	if status != http.StatusOK || err != nil {
		t.Fatalf("single draw: status=%d err=%v", status, err)
	}
	items := drawRecords(t, delta)
	if len(items) != 1 {
		t.Fatalf("single draw items=%d, want 1", len(items))
	}
	if items[0].id != target {
		t.Fatalf("pick_ssr got %q, want %q", items[0].id, target)
	}

	// 十连指定：mult=10 模式对十连生效，首条必须是指定 SSR。
	s.gachaModes[residentPool] = gachaMode{Mode: "pick_ssr", Target: target, Mult: 10}
	giveAllGachaCurrency(t, s)
	delta, status, err = s.commitGachaDrawLocked(residentPool, "ResidentBattlesuitUnit10", func() float64 { return 0.42 })
	if status != http.StatusOK || err != nil {
		t.Fatalf("ten draw: status=%d err=%v", status, err)
	}
	// 目标已拥有：十连抽到的 10 只全部按重复角色折算为战装铭印（不再生成新实例）。
	// 每条记录的 source 仍是该战装（客户端据此出结果卡/演出），items[0] 是实际入账的铭印。
	items = drawRecords(t, delta)
	if len(items) != 10 {
		t.Fatalf("ten dup draw source records=%d, want 10", len(items))
	}
	for i, it := range items {
		if it.id != target || it.kind != "BattleSuit" {
			t.Fatalf("record %d source=%s/%s, want %s/BattleSuit", i, it.id, it.kind, target)
		}
	}
	for i, rec := range deltaRecords(t, delta) {
		item := gachaBytes(gachaBytes(rec, 1), 1)
		if protoStringField(item, 2) != "BattleSuit" {
			continue
		}
		real := gachaBytes(gachaBytes(rec, 2), 1)
		if protoStringField(real, 1) != suitEnergyID(target) || protoStringField(real, 2) != suitEnergyKind {
			t.Fatalf("record %d real item=%s/%s, want %s/%s", i, protoStringField(real, 1), protoStringField(real, 2), suitEnergyID(target), suitEnergyKind)
		}
		if protoVarintField(real, 3) != gachaSuitEnergyPerDup {
			t.Fatalf("record %d real qty=%d, want %d", i, protoVarintField(real, 3), gachaSuitEnergyPerDup)
		}
	}
	if got := invCount(t, s.loginBody, suitEnergyID(target)); got != 10*gachaSuitEnergyPerDup {
		t.Fatalf("inscription after ten dup draws = %d, want %d", got, 10*gachaSuitEnergyPerDup)
	}
}

func TestGachaModeMultFilter(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	s.gachaModes = map[string]gachaMode{residentPool: {Mode: "pick_ssr", Target: "suit_Ines_7", Mult: 1}}
	// 十连不受 mult=1 的覆盖：走默认权重，首条不应被强制成 suit_Ines_7。
	delta, status, err := s.commitGachaDrawLocked(residentPool, "ResidentBattlesuitUnit10", func() float64 { return 0.9 })
	if status != http.StatusOK || err != nil {
		t.Fatalf("draw: status=%d err=%v", status, err)
	}
	items := drawRecords(t, delta)
	if len(items) == 0 {
		t.Fatal("no records")
	}
	if items[0].id == "suit_Ines_7" {
		t.Fatalf("mult=1 mode leaked into ten draw: got %q", items[0].id)
	}
}
