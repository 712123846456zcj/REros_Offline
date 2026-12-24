package offline

import (
	"encoding/json"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func rewriteEquipmentCustomData(t *testing.T, s *Server, uid string, mutate func(kv map[string]string)) {
	t.Helper()
	state := equipStateOf(t, s.loginBody, uid)
	kv := itemCustomDataMap(state)
	mutate(kv)
	updated, _, err := setSuitCustomData(state, kv)
	if err != nil {
		t.Fatal(err)
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, 8)
	if err != nil || idx < 0 {
		t.Fatalf("module 8 missing: %v", err)
	}
	var out []byte
	for _, e := range gachaEntriesOf(mod) {
		if protoStringField(e.Data, 1) == uid {
			out = pbwire.AppendBytes(out, 1, gachaEntry(uid, updated))
			continue
		}
		out = appendField(out, e)
	}
	if blocks, err = setLoginModule(blocks, idx, 8, out); err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
}

// Equipment.customData "Set" 必须是 EquipmentSet.Id（DefenseRatio…）；写 SetPool 池名（setDef）时
// 客户端 EquipmentSuitAttributeManager._GetMatchedCriteria 会抛 KeyNotFoundException。
func TestEquipmentSetFromPool(t *testing.T) {
	s := gachaFixture(t)
	if len(s.equipmentSetPool) == 0 {
		t.Skip("equipment_set_pool.csv 未加载")
	}
	got := s.equipmentSetForPool("setDef", "uid-1")
	if got != "DefenseRatio" {
		t.Fatalf("equipmentSetForPool(setDef) = %q, want DefenseRatio", got)
	}
	if again := s.equipmentSetForPool("setDef", "uid-1"); again != got {
		t.Fatalf("equipmentSetForPool not deterministic: %q vs %q", got, again)
	}
	state, err := s.newEquipmentState("eqpt_T1_Def_earrings_Green", "uid-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	set := itemCustomDataMap(state)["Set"]
	if !s.equipmentSetIDs[set] {
		t.Fatalf("newEquipmentState Set = %q, want a known EquipmentSet.Id", set)
	}
	if _, isPool := s.equipmentSetPool[set]; isPool {
		t.Fatalf("newEquipmentState Set = %q is still a pool name", set)
	}
}

func TestFixLegacyEquipmentSet(t *testing.T) {
	s := gachaFixture(t)
	if len(s.equipmentSetPool) == 0 {
		t.Skip("equipment_set_pool.csv 未加载")
	}
	uid := suitEquipAppend(t, s, "eqpt_T1_Def_earrings_Green")
	rewriteEquipmentCustomData(t, s, uid, func(kv map[string]string) { kv["Set"] = "setDef" })
	statsBefore := itemCustomDataMap(equipStateOf(t, s.loginBody, uid))["Stats"]

	n, err := s.FixLegacyEquipmentStats()
	if err != nil || n != 1 {
		t.Fatalf("FixLegacyEquipmentStats = %d, %v; want 1, nil", n, err)
	}
	kv := itemCustomDataMap(equipStateOf(t, s.loginBody, uid))
	if kv["Set"] != "DefenseRatio" {
		t.Fatalf("migrated Set = %q, want DefenseRatio", kv["Set"])
	}
	if kv["Stats"] != statsBefore {
		t.Fatalf("migration touched Stats: %q -> %q", statsBefore, kv["Stats"])
	}
	if n2, err := s.FixLegacyEquipmentStats(); err != nil || n2 != 0 {
		t.Fatalf("second migration = %d, %v; want 0, nil (idempotent)", n2, err)
	}
}

// 客户端 EquipmentAttribute.Create 按 FlattenBasicAttributeInfo.Stat 匹配，取值必须是
// EquipmentAttributeMapping.Stat 短码（HP/ATK/…），不是 EquipmentStat.Id（MainHp/…）。
var validAttrCodes = map[string]bool{
	"HP": true, "ATK": true, "DEF": true, "HPR": true, "ATKR": true, "DEFR": true,
	"SPD": true, "SPDR": true, "ACTR": true, "ACC": true, "ACCR": true, "EVD": true,
	"EVDRTO": true, "EVDR": true, "CRIT": true, "CRITRTO": true, "CRITR": true, "CRITD": true,
	"STHR": true, "STSR": true, "DRED": true, "DABS": true,
}

func TestEquipmentStatsJSONUsesStatCode(t *testing.T) {
	s := gachaFixture(t)
	row := s.equipment["eqpt_T1_Def_earrings_Green"]
	if row == nil {
		t.Skip("equipment.csv 缺少 eqpt_T1_Def_earrings_Green")
	}
	raw := s.equipmentStatsJSON(row)
	var list []map[string]any
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatalf("stats json invalid: %v (%s)", err, raw)
	}
	if len(list) != 2 {
		t.Fatalf("stats entries = %d, want 2 (%s)", len(list), raw)
	}
	for _, el := range list {
		sn, _ := el["StatName"].(string)
		if _, isID := s.equipmentStats[sn]; isID {
			t.Fatalf("StatName %q is EquipmentStat.Id, want attribute code", sn)
		}
		if !validAttrCodes[sn] {
			t.Fatalf("StatName %q is not a known attribute code", sn)
		}
		if st, _ := el["Stat"].(string); st != sn {
			t.Fatalf("Stat %q != StatName %q", st, sn)
		}
	}
	if list[0]["StatName"] != "HP" || list[1]["StatName"] != "ATK" {
		t.Fatalf("StatName = %v/%v, want HP/ATK", list[0]["StatName"], list[1]["StatName"])
	}
}

func TestFixLegacyEquipmentStats(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "eqpt_T1_Def_earrings_Green")

	// 模拟旧存档：把 Stats 里的 StatName 写成 EquipmentStat.Id（MainHp/MainAtk）。
	state := equipStateOf(t, s.loginBody, uid)
	kv := itemCustomDataMap(state)
	kv["Stats"] = `[{"Type":"Main","StatName":"MainHp","Stat":"MainHp","BaseValue":647.86,"Level":0},{"Type":"Main","StatName":"MainAtk","Stat":"MainAtk","BaseValue":431.91,"Level":0}]`
	legacy, _, err := setSuitCustomData(state, kv)
	if err != nil {
		t.Fatal(err)
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, 8)
	if err != nil || idx < 0 {
		t.Fatalf("module 8 missing: %v", err)
	}
	var out []byte
	for _, e := range gachaEntriesOf(mod) {
		if protoStringField(e.Data, 1) == uid {
			out = pbwire.AppendBytes(out, 1, gachaEntry(uid, legacy))
			continue
		}
		out = appendField(out, e)
	}
	if blocks, err = setLoginModule(blocks, idx, 8, out); err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)

	n, err := s.FixLegacyEquipmentStats()
	if err != nil || n != 1 {
		t.Fatalf("FixLegacyEquipmentStats = %d, %v; want 1, nil", n, err)
	}
	fixed := itemCustomDataMap(equipStateOf(t, s.loginBody, uid))["Stats"]
	var list []map[string]any
	if err := json.Unmarshal([]byte(fixed), &list); err != nil {
		t.Fatalf("fixed stats json invalid: %v (%s)", err, fixed)
	}
	if len(list) != 2 || list[0]["StatName"] != "HP" || list[1]["StatName"] != "ATK" {
		t.Fatalf("fixed stats = %s, want HP/ATK", fixed)
	}
	if list[0]["Stat"] != "HP" {
		t.Fatalf("fixed Stat not synced: %s", fixed)
	}
	if n2, err := s.FixLegacyEquipmentStats(); err != nil || n2 != 0 {
		t.Fatalf("second migration = %d, %v; want 0, nil (idempotent)", n2, err)
	}
}
