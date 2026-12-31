package offline

import (
	"fmt"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// applyDefaultGachaSelections 给所有带自选 UP（池 #15 Select）的卡池补齐默认选择：
// 客户端 GachaMenuPresenter 在 SelectGachaInfo 存在且 IsAllSelected()==false 时会把
// 召唤按钮置灰，要求玩家先点 WISH 剪影手选。YG 要求默认就带好选择、按钮直接可点，
// 同时仍允许玩家之后通过 POST /gacha/select 改选。
//
// 规则：按 #15.#3 PlaceholderIds 的槽位顺序，对缺失 #15.#2 CurrentSelections 的槽位，
// 取 #15.#4 SelectOptions 中按序的候选（避免各槽重复；候选不足时回退首个）写入
// {1: 槽名, 2: itemMsg{id, kind, 1}}。已有选择保持不变，幂等。
func applyDefaultGachaSelections(login []byte) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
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
	for i, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		poolID := protoStringField(e.Data, 1)
		poolBytes := gachaBytes(e.Data, 2)
		if len(poolBytes) == 0 {
			continue
		}
		updated, filled, perr := fillDefaultSelections(poolBytes)
		if perr != nil {
			return login, false, fmt.Errorf("pool %s: %w", poolID, perr)
		}
		if filled == 0 {
			continue
		}
		entries[i].Data = gachaEntry(poolID, updated)
		changed = true
	}
	if !changed {
		return login, false, nil
	}
	blocks, err = setLoginModule(blocks, idx, 6, encodeFields(entries))
	if err != nil {
		return login, false, err
	}
	return rebuildBlk2(top, blocks), true, nil
}

// fillDefaultSelections 处理单个池的 #15 字段，返回新池字节与补齐的槽位数。
func fillDefaultSelections(pool []byte) ([]byte, int, error) {
	fields, err := pbwire.Decode(pool)
	if err != nil {
		return nil, 0, err
	}
	filled := 0
	for fi := range fields {
		f := &fields[fi]
		if f.Num != 15 || f.Wire != 2 {
			continue
		}
		selFields, serr := pbwire.Decode(f.Data)
		if serr != nil {
			return nil, 0, serr
		}
		var slots []string
		var options []gachaCost
		existing := map[string]bool{}
		usedOpts := map[string]bool{}
		var preserved []pbwire.Field
		for _, sf := range selFields {
			switch {
			case sf.Num == 3 && sf.Wire == 2:
				preserved = append(preserved, sf)
				if s := string(sf.Data); s != "" {
					slots = append(slots, s)
				}
			case sf.Num == 4 && sf.Wire == 2:
				preserved = append(preserved, sf)
				id, kind, count := parseGachaItem(sf.Data)
				if id != "" {
					options = append(options, gachaCost{id: id, kind: kind, count: count})
				}
			case sf.Num == 2 && sf.Wire == 2:
				preserved = append(preserved, sf)
				slot := protoStringField(sf.Data, 1)
				itemID, _, _ := parseGachaItem(gachaBytes(sf.Data, 2))
				if slot != "" && itemID != "" {
					existing[slot] = true
					usedOpts[itemID] = true
				}
			default:
				preserved = append(preserved, sf)
			}
		}
		if len(slots) == 0 || len(options) == 0 {
			continue
		}
		var added []pbwire.Field
		for si, slot := range slots {
			if existing[slot] {
				continue
			}
			// 从第 si 个候选开始找一个未被占用的；全被占用时回退到 options[si%len]。
			pick := options[si%len(options)]
			for off := 0; off < len(options); off++ {
				cand := options[(si+off)%len(options)]
				if !usedOpts[cand.id] {
					pick = cand
					break
				}
			}
			kind := pick.kind
			if kind == "" {
				kind = "BattleSuit"
			}
			entry := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(slot)), 2, itemMsg(pick.id, kind, 1))
			added = append(added, pbwire.Field{Num: 2, Wire: 2, Data: entry})
			existing[slot] = true
			usedOpts[pick.id] = true
			filled++
		}
		if len(added) == 0 {
			continue
		}
		out := make([]pbwire.Field, 0, len(preserved)+len(added))
		out = append(out, preserved...)
		out = append(out, added...)
		f.Data = encodeFields(out)
	}
	if filled == 0 {
		return pool, 0, nil
	}
	return encodeFields(fields), filled, nil
}
