package offline

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 可玩角色战装清单（由 docs/tables/battle_suits.csv 与 data/tables/items.csv 生成）：
// 只含 13 位可玩角色的 127 套战装，不含敌方战装（roboguard/mechanimal/wafuuwarior/
// mobileturrent/crowdemon）与 mystery/Diviner。
//
//go:embed tables/gacha_playable_suits.csv
var gachaPlayableSuitsCSV []byte

// fullCharacterPoolIDs 是需要补齐全角色战装的角色卡池。
// 神器池（GachaResidentArtifact/312/314/316）与配件池（GachaEventA040）不在其中。
var fullCharacterPoolIDs = map[string]bool{
	"GachaResident":     true, // 通常召唤·女神
	"GachaLCNewbie2":    true, // 新手专属召唤
	"Event052":          true, // 女神召唤·活动
	"EventRe041":        true, // 女神召唤·复刻
	"GachaEvent313":     true, // 女神召唤·精选
	"GachaEventLC029":   true, // 年末纪念必中SSR角色召唤
	"GachaEventFamilia": true, // 怀旧女神自选组合召唤
}

// fallbackSSRSuitWeight 用于池里没有任何可玩 SSR 战装时的名义权重（沿用常驻池 SSR 档位）。
const fallbackSSRSuitWeight = 0.00125

type rosterSuit struct {
	id     string
	rarity int
}

// loadGachaPlayableSuits 读取内嵌的可玩角色战装表。
func loadGachaPlayableSuits() ([]rosterSuit, error) {
	rd := csv.NewReader(bytes.NewReader(gachaPlayableSuitsCSV))
	rd.FieldsPerRecord = -1
	rows, err := rd.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse gacha roster csv: %w", err)
	}
	if len(rows) < 2 {
		return nil, errors.New("gacha roster csv is empty")
	}
	out := make([]rosterSuit, 0, len(rows)-1)
	for _, row := range rows[1:] {
		if len(row) < 2 {
			continue
		}
		id := strings.TrimSpace(row[0])
		rarity, rerr := strconv.Atoi(strings.TrimSpace(row[1]))
		if id == "" || rerr != nil {
			return nil, fmt.Errorf("invalid gacha roster row %v", row)
		}
		out = append(out, rosterSuit{id: id, rarity: rarity})
	}
	return out, nil
}

// encodeGachaRewardRow 编码池 #13 的一条奖励：{1: itemMsg, 2: float32 权重}。
func encodeGachaRewardRow(r gachaReward) []byte {
	var raw [4]byte
	binary.LittleEndian.PutUint32(raw[:], math.Float32bits(float32(r.weight)))
	out := pbwire.AppendBytes(nil, 1, itemMsg(r.id, r.kind, r.count))
	return pbwire.AppendFixed32(out, 2, raw[:])
}

// applyFullCharacterPools 把全部可玩角色战装补齐进 7 个角色池（#13 奖励表）。
// 返回新的 login 快照、是否有改动。对已补齐的快照重复调用零改动（幂等）。
func applyFullCharacterPools(login []byte) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
	}
	roster, err := loadGachaPlayableSuits()
	if err != nil {
		return login, false, err
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	idx, _, module, err := loginModule(blocks, 6)
	if err != nil {
		return login, false, err
	}
	if idx < 0 || len(module) == 0 {
		return login, false, nil
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return login, false, err
	}
	changed := false
	addedTotal := 0
	for i, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		poolID := protoStringField(e.Data, 1)
		if !fullCharacterPoolIDs[poolID] {
			continue
		}
		poolBytes := gachaBytes(e.Data, 2)
		if len(poolBytes) == 0 {
			continue
		}
		updated, added, perr := expandCharacterPool(poolID, poolBytes, roster)
		if perr != nil {
			return login, false, perr
		}
		if added == 0 {
			continue
		}
		entries[i].Data = gachaEntry(poolID, updated)
		addedTotal += added
		changed = true
	}
	if !changed {
		return login, false, nil
	}
	blocks, err = setLoginModule(blocks, idx, 6, encodeFields(entries))
	if err != nil {
		return login, false, err
	}
	_ = addedTotal
	return rebuildBlk2(top, blocks), true, nil
}

// expandCharacterPool 重写单个角色池的 #13 奖励表：
//   - 保持 Luck/Placeholder/Artifact 等非 BattleSuit 行原样；
//   - 缺失的可玩角色战装按该池现有可玩 SSR 战装最低权重（无则 fallbackSSRSuitWeight）加入；
//   - 所有 BattleSuit 行同比例缩放，使 BattleSuit 权重合计与补齐前一致。
func expandCharacterPool(poolID string, pool []byte, roster []rosterSuit) ([]byte, int, error) {
	fields, err := pbwire.Decode(pool)
	if err != nil {
		return nil, 0, fmt.Errorf("pool %s: %w", poolID, err)
	}
	rosterRarity := make(map[string]int, len(roster))
	for _, s := range roster {
		rosterRarity[s.id] = s.rarity
	}
	present := make(map[string]bool)
	var suitTotal float64
	minPlayableSSR := -1.0
	for _, f := range fields {
		if f.Num != 13 || f.Wire != 2 {
			continue
		}
		r, derr := parseGachaReward(f.Data)
		if derr != nil {
			return nil, 0, fmt.Errorf("pool %s: %w", poolID, derr)
		}
		if r.kind != "BattleSuit" {
			continue
		}
		present[r.id] = true
		suitTotal += r.weight
		if rar, ok := rosterRarity[r.id]; ok && rar == 2 && (minPlayableSSR < 0 || r.weight < minPlayableSSR) {
			minPlayableSSR = r.weight
		}
	}
	if minPlayableSSR <= 0 {
		minPlayableSSR = fallbackSSRSuitWeight
	}
	var missing []rosterSuit
	for _, s := range roster {
		if !present[s.id] {
			missing = append(missing, s)
		}
	}
	if len(missing) == 0 {
		return pool, 0, nil
	}

	nominalAdd := float64(len(missing)) * minPlayableSSR
	scale := 1.0
	if suitTotal+nominalAdd > 0 {
		scale = suitTotal / (suitTotal + nominalAdd)
	}

	out := make([]pbwire.Field, 0, len(fields)+len(missing))
	for _, f := range fields {
		if f.Num == 13 && f.Wire == 2 {
			r, derr := parseGachaReward(f.Data)
			if derr != nil {
				return nil, 0, fmt.Errorf("pool %s: %w", poolID, derr)
			}
			if r.kind == "BattleSuit" {
				r.weight *= scale
				f.Data = encodeGachaRewardRow(r)
			}
		}
		out = append(out, f)
	}
	for _, s := range missing {
		r := gachaReward{id: s.id, kind: "BattleSuit", count: 1, weight: minPlayableSSR * scale}
		out = append(out, pbwire.Field{Num: 13, Wire: 2, Data: encodeGachaRewardRow(r)})
	}
	return encodeFields(out), len(missing), nil
}
