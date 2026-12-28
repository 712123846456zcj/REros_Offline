package offline

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func TestDuplicateSuitInscription(t *testing.T) {
	s := &Server{items: []ItemRow{
		{ID: "suit_Ines_3", Kind: "suit", Rarity: "1"},
		{ID: "suit_Ines_1", Kind: "suit", Rarity: "2"},
		{ID: "suit_crowdemon_003", Kind: "suit", Rarity: "1"},
		{ID: "suit_mobileturrent_001", Kind: "suit", Rarity: "0"},
		{ID: "suit_Diviner_1", Kind: "suit", Rarity: "1"},
		{ID: "suit_bad", Kind: "suit", Rarity: "3"},
	}}
	for _, c := range []struct {
		suit, rank, currentRarity, wantID string
		wantQty                           uint64
	}{
		{"suit_Ines_3", "5", "2", "energy_suit_Ines_3", 10},
		{"suit_Ines_3", "6", "2", "energy_character_Ines", 2},
		{"suit_Ines_1", "6", "3", "energy_character_Ines", 3},
		{"suit_crowdemon_003", "6", "2", "energy_character_roboguard", 2},
		{"suit_mobileturrent_001", "6", "2", "energy_character_mechanimal", 1},
		{"suit_Diviner_1", "6", "2", "energy_character_mystery", 2},
		{"suit_unknown", "6", "2", "", 0},
		{"suit_bad", "6", "2", "", 0},
	} {
		state := pbwire.AppendBytes(nil, 5, gachaEntry("Rank", []byte(c.rank)))
		state = pbwire.AppendBytes(state, 5, gachaEntry("Rarity", []byte(c.currentRarity)))
		id, qty, err := s.duplicateSuitInscription(c.suit, state, suitEnergyPerDup)
		if id != c.wantID || qty != c.wantQty || (err != nil) != (c.wantQty == 0) {
			t.Errorf("%s Rank=%s Rarity=%s: got %q x%d, %v; want %q x%d", c.suit, c.rank, c.currentRarity, id, qty, err, c.wantID, c.wantQty)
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
	var unowned []string
	for _, r := range pool.effectiveRewards() {
		if r.kind == "BattleSuit" && s.rewardLevel(r.id, r.kind) == 2 && suitEntries(t, s.loginBody, r.id) == 0 {
			unowned = append(unowned, r.id)
		}
	}
	if len(unowned) == 0 {
		t.Fatal("no unowned SSR BattleSuit in resident pool")
	}
	sort.Strings(unowned)
	target := unowned[0]
	s.gachaModes = map[string]gachaMode{residentPool: {Mode: "pick_ssr", Target: target, Mult: 10}}
	draw := func() []byte {
		t.Helper()
		delta, status, err := s.commitGachaDrawLocked(residentPool, "ResidentBattlesuitUnit10", func() float64 { return 0.42 })
		if err != nil || status != http.StatusOK {
			t.Fatalf("draw: status=%d err=%v", status, err)
		}
		return delta
	}
	checkDuplicateRecords := func(delta []byte, wantID string, wantQty uint64, wantRecords int) {
		t.Helper()
		var sources, converted int
		for _, rec := range deltaRecords(t, delta) {
			source := gachaBytes(gachaBytes(rec, 1), 1)
			if protoStringField(source, 2) != "BattleSuit" {
				continue
			}
			sources++
			if id := protoStringField(source, 1); id != target {
				t.Fatalf("source id = %q, want %q", id, target)
			}
			// 新实例和重复结果的 source 相同；仅重复结果将铭印作为实际奖励。
			real := gachaBytes(gachaBytes(rec, 2), 1)
			if sources == 1 && wantRecords == 9 && protoStringField(real, 2) != suitEnergyKind {
				continue
			}
			if protoStringField(real, 1) != wantID || protoStringField(real, 2) != suitEnergyKind || protoVarintField(real, 3) != wantQty {
				t.Fatalf("reward %d = %q/%q x%d, want %q/%q x%d", sources, protoStringField(real, 1), protoStringField(real, 2), protoVarintField(real, 3), wantID, suitEnergyKind, wantQty)
			}
			converted++
		}
		if sources != 10 || converted != wantRecords {
			t.Fatalf("sources=%d converted=%d, want 10/%d", sources, converted, wantRecords)
		}
	}
	loadState := func(login []byte) ([]pbwire.Field, []pbwire.Field, []byte, int, []byte) {
		t.Helper()
		top, blocks, err := splitBlk2(login)
		if err != nil {
			t.Fatal(err)
		}
		idx, _, mod, err := loginModule(blocks, 5)
		if err != nil || idx < 0 {
			t.Fatalf("battle suit module: idx=%d err=%v", idx, err)
		}
		_, st, ok := lookupSuitEntry(mod, target)
		if !ok || suitEntries(t, login, target) != 1 {
			t.Fatalf("expected exactly one instance for %s", target)
		}
		return top, blocks, mod, idx, st
	}

	suitEnergy, charEnergy := suitEnergyID(target), suitCharacterEnergyID(target)
	suitBefore, charBefore := invCount(t, s.loginBody, suitEnergy), invCount(t, s.loginBody, charEnergy)
	checkDuplicateRecords(draw(), suitEnergy, 100, 9)
	top, blocks, mod, idx, state := loadState(s.loginBody)
	if rank := suitCustomDataValue(state, "Rank"); rank != "0" {
		t.Fatalf("first ten draws changed Rank to %q, want 0", rank)
	}
	if got := invCount(t, s.loginBody, suitEnergy); got != suitBefore+900 {
		t.Fatalf("first ten draws: suit inscriptions=%d, want %d", got, suitBefore+900)
	}
	if got := invCount(t, s.loginBody, charEnergy); got != charBefore {
		t.Fatalf("first ten draws: character inscriptions=%d, want %d", got, charBefore)
	}

	// 只造测试快照：满阶且当前 Rarity=3，静态 SSR InitRarity=2。
	state, _, err = setSuitCustomData(state, map[string]string{"Rank": "6", "Rarity": "3"})
	if err != nil {
		t.Fatal(err)
	}
	var patched []byte
	for _, entry := range gachaEntriesOf(mod) {
		if protoStringField(entry.Data, 1) == target {
			entry.Data = gachaEntry(target, state)
		}
		patched = appendField(patched, entry)
	}
	blocks, err = setLoginModule(blocks, idx, 5, patched)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeLoginStateLocked(rebuildBlk2(top, blocks)); err != nil {
		t.Fatal(err)
	}
	giveAllGachaCurrency(t, s)
	checkDuplicateRecords(draw(), charEnergy, 3, 10)
	checkSaved := func(login []byte) {
		t.Helper()
		_, _, _, _, got := loadState(login)
		if !bytes.Equal(got, state) {
			t.Fatal("max-rank duplicate draw changed the owned instance")
		}
		if got := invCount(t, login, charEnergy); got != charBefore+30 {
			t.Fatalf("max-rank ten draws: character inscriptions=%d, want %d", got, charBefore+30)
		}
		if got := invCount(t, login, suitEnergy); got != suitBefore+900 {
			t.Fatalf("max-rank ten draws: suit inscriptions=%d, want %d", got, suitBefore+900)
		}
	}
	checkSaved(s.loginBody)
	persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	checkSaved(persisted)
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
