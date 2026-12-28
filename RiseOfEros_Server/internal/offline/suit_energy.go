package offline

import (
	"fmt"
	"strconv"
	"strings"
)

// 重复战装不增加实例或 Rank，只入账铭印。当前离线规则按 Rank 选取
// BattleSuitInfo 的 EnergyId/EnergyQty（未满阶）或 CharacterEnergyId/CharacterEnergyQty（满阶）。
// 静态量和适用范围见 docs/evidence/2026-12-25-战装觉醒与铭印静态表核对.md。
const (
	suitEnergyKind        = "BattleSuitEnergy"
	suitEnergyPerDup      = 10
	gachaSuitEnergyPerDup = 100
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

// duplicateSuitInscription 按已有战装的 Rank 选择铭印，不使用实例当前的 Rarity。
func (s *Server) duplicateSuitInscription(suitID string, ownedState []byte, dedicatedQty uint64) (string, uint64, error) {
	rank, _ := strconv.Atoi(suitCustomDataValue(ownedState, "Rank"))
	if rank < suitMaxAwakenRank {
		return suitEnergyID(suitID), dedicatedQty, nil
	}
	// items.csv 的战装 rarity 来自 BattleSuitInfo.InitRarity。
	// 表中所有战装的 CharacterEnergyQty 都等于 InitRarity+1；当前 Rarity 不是该列。
	initialRarity := s.rewardLevel(suitID, "BattleSuit")
	if initialRarity < 0 || initialRarity > 2 {
		return "", 0, fmt.Errorf("duplicate battle suit %q: missing or invalid initial rarity", suitID)
	}
	return suitCharacterEnergyID(suitID), uint64(initialRarity + 1), nil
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
		itemID, qty, err := s.duplicateSuitInscription(id, seen[id], suitEnergyPerDup)
		if err != nil {
			return 0, err
		}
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
