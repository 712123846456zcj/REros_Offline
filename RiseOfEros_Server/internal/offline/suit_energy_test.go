package offline

import (
	"net/http"
	"sort"
	"strconv"
	"testing"
)

func TestDuplicateSuitInscription(t *testing.T) {
	s := gachaFixture(t)
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, mod, err := loginModule(blocks, 5)
	if err != nil {
		t.Fatal(err)
	}
	states := ownedSuitStates(mod)
	var suitID string
	var st []byte
	for id, v := range states {
		if _, ok := suitCharacterEnergyOverride[id]; !ok && suitCustomDataValue(v, "Rank") != "6" {
			suitID, st = id, v
			break
		}
	}
	if suitID == "" {
		t.Skip("no suitable suit in fixture")
	}
	rarity, _ := strconv.Atoi(suitCustomDataValue(st, "Rarity"))
	wantQty := uint64(rarity + 1)

	// 未满阶：战装专属铭印 ×10。
	if got := suitEnergyID(suitID); got != "energy_suit_"+suitID[5:] {
		t.Fatalf("suitEnergyID = %q", got)
	}
	if id, qty := duplicateSuitInscription(suitID, st); id != suitEnergyID(suitID) || qty != suitEnergyPerDup {
		t.Fatalf("dup = %q x%d, want %q x10", id, qty, suitEnergyID(suitID))
	}

	// 满阶（Rank=6）：人物神力铭印 ×(稀有度+1)=3。
	full, _, err := setSuitCustomData(st, map[string]string{"Rank": "6"})
	if err != nil {
		t.Fatal(err)
	}
	wantChar := suitCharacterEnergyID(suitID)
	if id, qty := duplicateSuitInscription(suitID, full); id != wantChar || qty != wantQty {
		t.Fatalf("max-rank dup = %q x%d, want %q x%d", id, qty, wantChar, wantQty)
	}

	// 特例角色映射（来自 BattleSuitInfo.CharacterEnergyId）。
	cases := map[string]string{
		"suit_crowdemon_003":     "energy_character_roboguard",
		"suit_mobileturrent_001": "energy_character_mechanimal",
		"suit_Diviner_1":         "energy_character_mystery",
		"suit_Ines_1":            "energy_character_Ines",
	}
	for sid, want := range cases {
		if got := suitCharacterEnergyID(sid); got != want {
			t.Fatalf("suitCharacterEnergyID(%q) = %q, want %q", sid, got, want)
		}
	}
}

func TestGachaDuplicateSuitConvertsToInscription(t *testing.T) {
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
	sort.Strings(ssr)
	target := ssr[0]
	_, blocks, _ := splitBlk2(s.loginBody)
	_, _, mod, _ := loginModule(blocks, 5)
	if _, owned := ownedSuitStates(mod)[target]; owned {
		t.Skipf("fixture already owns %s", target)
	}

	s.gachaModes = map[string]gachaMode{residentPool: {Mode: "pick_ssr", Target: target, Mult: 1}}
	if _, status, err := s.commitGachaDrawLocked(residentPool, residentUnit, func() float64 { return 0.42 }); err != nil || status != http.StatusOK {
		t.Fatalf("first draw: status=%d err=%v", status, err)
	}
	before := invCount(t, s.loginBody, suitEnergyID(target))
	if before != 0 {
		t.Fatalf("inscription before dup = %d, want 0", before)
	}

	// 再抽同一只：应折算为战装铭印 ×10，且不新增实例条目。
	if _, status, err := s.commitGachaDrawLocked(residentPool, residentUnit, func() float64 { return 0.42 }); err != nil || status != http.StatusOK {
		t.Fatalf("dup draw: status=%d err=%v", status, err)
	}
	after := invCount(t, s.loginBody, suitEnergyID(target))
	if after != before+suitEnergyPerDup {
		t.Fatalf("inscription after dup = %d, want %d", after, before+suitEnergyPerDup)
	}
	_, blocks, _ = splitBlk2(s.loginBody)
	_, _, mod, _ = loginModule(blocks, 5)
	n := 0
	for _, e := range gachaEntriesOf(mod) {
		if id := protoStringField(gachaBytes(e.Data, 2), 2); id == target {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("owned instances of %s = %d, want 1", target, n)
	}
}

func TestFixDuplicateBattleSuits(t *testing.T) {
	s := gachaFixture(t)
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, 5)
	if err != nil {
		t.Fatal(err)
	}
	entries := gachaEntriesOf(mod)
	if len(entries) == 0 {
		t.Fatal("fixture has no suits")
	}
	dup := entries[0]
	dupID := protoStringField(gachaBytes(dup.Data, 2), 2)
	// 往模块 5 再追加两条同 ID 的重复实例。
	out := append([]byte(nil), mod...)
	out = appendField(out, dup)
	out = appendField(out, dup)
	blocks, err = setLoginModule(blocks, idx, 5, out)
	if err != nil {
		t.Fatal(err)
	}
	top, _, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	login := rebuildBlk2(top, blocks)
	before := invCount(t, login, suitEnergyID(dupID))
	s.loginBody = login

	n, err := s.FixDuplicateBattleSuits()
	if err != nil || n != 2 {
		t.Fatalf("FixDuplicateBattleSuits = %d, %v; want 2, nil", n, err)
	}
	if got := invCount(t, s.loginBody, suitEnergyID(dupID)); got != before+2*suitEnergyPerDup {
		t.Fatalf("inscription = %d, want %d", got, before+2*suitEnergyPerDup)
	}
	_, blocks, _ = splitBlk2(s.loginBody)
	_, _, mod, _ = loginModule(blocks, 5)
	cnt := 0
	for _, e := range gachaEntriesOf(mod) {
		if id := protoStringField(gachaBytes(e.Data, 2), 2); id == dupID {
			cnt++
		}
	}
	if cnt != 1 {
		t.Fatalf("instances of %s after fix = %d, want 1", dupID, cnt)
	}
	if n2, err := s.FixDuplicateBattleSuits(); err != nil || n2 != 0 {
		t.Fatalf("second fix = %d, %v; want 0, nil", n2, err)
	}
}
