package offline

import (
	"strconv"
	"strings"
)

// 战装（BattleSuit / 角色）觉醒与重复转换规则：
//   - 觉醒阶级：customData.Rank，0..6（6 星）；升阶表 BattleSuitAwaken（SourceRank 0..5）每级消耗 100 枚
//     对应铭印 + 5000 金币。
//   - 重复获得已拥有的战装：不新增实例，自动转换为铭印（BattleSuitEnergy）：
//       Rank < 6  → 战装专属铭印 energy_suit_<suffix> ×10（BattleSuitInfo.EnergyQty 恒为 10）；
//       Rank >= 6 → 人物神力铭印 energy_character_<character> ×(InitRarity+1)
//                   （BattleSuitInfo.CharacterEnergyQty：稀有度 0/1/2 → 1/2/3）。
//
// 表来源：客户端 anvil SETTINGS_DATASET 的 BattleSuitInfo / BattleSuitAwaken / BattleSuitSkillLevelInfo /
// ItemProperties，本地化 GachaFlow.BattleSuitEnergyHint、TutorialDescription.tutorial_BattleSuitAwaken_1、
// BattleSuitAwakenPopup.EnergyExchangePopupDescription（见 docs/evidence 与 05-协议规格.md）。

const (
	suitEnergyKind        = "BattleSuitEnergy"
	suitEnergyPerDup      = 10
	suitMaxAwakenRank     = 6
)

// suitCharacterEnergyOverride 记录 BattleSuitInfo 中 CharacterEnergyId 与战装后缀首段不一致的 6 个特例。
var suitCharacterEnergyOverride = map[string]string{
	"crowdemon_003":     "roboguard",
	"mobileturrent_001": "mechanimal",
	"Diviner_1":         "mystery",
	"easterrabbit_001":  "mystery",
	"easterrabbit_002":  "mystery",
	"ninjaturtles_001":  "mystery",
}

func suitIDSuffix(suitID string) string {
	return strings.TrimPrefix(suitID, "suit_")
}

// suitEnergyID 返回战装专属铭印物品 ID（energy_suit_<suffix>）。
func suitEnergyID(suitID string) string {
	return "energy_suit_" + suitIDSuffix(suitID)
}

// suitCharacterEnergyID 返回人物神力铭印物品 ID（energy_character_<character>）。
func suitCharacterEnergyID(suitID string) string {
	suffix := suitIDSuffix(suitID)
	if v, ok := suitCharacterEnergyOverride[suffix]; ok {
		return "energy_character_" + v
	}
	char := suffix
	if i := strings.Index(suffix, "_"); i >= 0 {
		char = suffix[:i]
	}
	return "energy_character_" + char
}

// duplicateSuitInscription 计算重复获得已拥有战装时折算的铭印 ID 与数量。
// ownedState 为模块 5 里已有战装实例的 ownedState（含 customData JSON 的 Rank/Rarity）。
func duplicateSuitInscription(suitID string, ownedState []byte) (string, uint64) {
	rank, _ := strconv.Atoi(suitCustomDataValue(ownedState, "Rank"))
	if rank >= suitMaxAwakenRank {
		rarity, _ := strconv.Atoi(suitCustomDataValue(ownedState, "Rarity"))
		if rarity < 0 {
			rarity = 0
		}
		return suitCharacterEnergyID(suitID), uint64(rarity + 1)
	}
	return suitEnergyID(suitID), suitEnergyPerDup
}

// ownedSuitStates 从模块 5 收集 suitID → ownedState（同 ID 多实例时保留第一个）。
func ownedSuitStates(suitModule []byte) map[string][]byte {
	out := map[string][]byte{}
	for _, e := range gachaEntriesOf(suitModule) {
		inner := gachaBytes(e.Data, 2)
		if inner == nil {
			continue
		}
		id := protoStringField(inner, 2)
		if id == "" {
			continue
		}
		if _, ok := out[id]; !ok {
			out[id] = inner
		}
	}
	return out
}

// FixDuplicateBattleSuits 启动迁移：清理历史抽卡产生的重复战装实例。
// 同一 suitID 只保留模块 5 中第一条实例，其余实例按 duplicateSuitInscription 折算成铭印放进背包；
// 幂等，返回被移除并折算的重复实例数。
func (s *Server) FixDuplicateBattleSuits() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return 0, err
	}
	idx, _, mod, err := loginModule(blocks, 5)
	if err != nil || idx < 0 || len(mod) == 0 {
		return 0, err
	}
	seen := map[string][]byte{}
	var out []byte
	gains := map[string]uint64{}
	order := []string{}
	removed := 0
	for _, e := range gachaEntriesOf(mod) {
		uid := protoStringField(e.Data, 1)
		st := gachaBytes(e.Data, 2)
		if st == nil || uid == "" {
			out = appendField(out, e)
			continue
		}
		id := protoStringField(st, 2)
		if id == "" {
			out = appendField(out, e)
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = st
			out = appendField(out, e)
			continue
		}
		itemID, qty := duplicateSuitInscription(id, seen[id])
		if _, ok := gains[itemID]; !ok {
			order = append(order, itemID)
		}
		gains[itemID] += qty
		removed++
	}
	if removed == 0 {
		return 0, nil
	}
	if blocks, err = setLoginModule(blocks, idx, 5, out); err != nil {
		return 0, err
	}
	login := rebuildBlk2(top, blocks)
	for _, itemID := range order {
		login, _, err = GiveItem(login, itemID, suitEnergyKind, int64(gains[itemID]))
		if err != nil {
			return 0, err
		}
	}
	if err := s.writeLoginStateLocked(login); err != nil {
		return 0, err
	}
	s.log.Info("duplicate battle suits converted to inscriptions", "removed", removed)
	for _, itemID := range order {
		s.log.Info("duplicate battle suit inscription granted", "item", itemID, "count", gains[itemID])
	}
	return removed, nil
}
