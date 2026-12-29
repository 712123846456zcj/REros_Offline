package offline

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 本文件实现战装（BattleSuit）养成接口：
//   POST /player/battle_suit/{suitID}/upgrade
// 客户端请求体 UpgradeRequest：{1: SrcExp, 2: SrcLv, 3: repeated Payment{item id, kind, count}}
// 服务端按 items 表的 BattleSuitExp 道具（battle_suit_exp_items.csv）折算经验，
// 按 battle_suit_exp_to_level.csv（累计总经验阈值）换算新等级 / 当前级内经验，
// 写回模块 5 的战装实例 customData（Level / Exp），并返还背包 + 战装模块 delta。

// LoadBattleSuitExp 读取 battle_suit_exp_to_level.csv（level,total_exp）与
// battle_suit_exp_items.csv（item_id,exp）。
func (s *Server) LoadBattleSuitExp(levelPath, itemPath string) error {
	rows, err := readCSVMap(levelPath)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("empty battle suit exp table")
	}
	totals := make([]uint64, 0, len(rows))
	for _, r := range rows {
		lv, lerr := strconv.Atoi(strings.TrimSpace(r["level"]))
		if lerr != nil || lv < 1 {
			continue
		}
		v, verr := strconv.ParseUint(strings.TrimSpace(r["total_exp"]), 10, 64)
		if verr != nil {
			continue
		}
		for len(totals) < lv {
			totals = append(totals, v)
		}
		totals[lv-1] = v
	}
	if len(totals) == 0 {
		return errors.New("battle suit exp table has no levels")
	}

	items, err := readCSVMap(itemPath)
	if err != nil {
		return err
	}
	expItems := make(map[string]uint64, len(items))
	for _, r := range items {
		id := strings.TrimSpace(r["item_id"])
		if id == "" {
			continue
		}
		v, perr := strconv.ParseUint(strings.TrimSpace(r["exp"]), 10, 64)
		if perr != nil {
			continue
		}
		expItems[id] = v
	}
	s.suitTotals = totals
	s.suitItemExp = expItems
	return nil
}

// BattleSuitExpRows 返回战装等级表行数（启动日志用）。
func (s *Server) BattleSuitExpRows() int { return len(s.suitTotals) }

// battleSuitLevelExp 由累计总经验换算出（等级，级内经验）。
func (s *Server) battleSuitLevelExp(total uint64) (level uint64, inLevel uint64) {
	if len(s.suitTotals) == 0 {
		return 1, total
	}
	level = 1
	for i := len(s.suitTotals) - 1; i >= 0; i-- {
		if total >= s.suitTotals[i] {
			level = uint64(i + 1)
			return level, total - s.suitTotals[i]
		}
	}
	return 1, total
}

// parseUpgradeRequest 解 UpgradeRequest：SrcLv(#2)、SrcExp(#1)、Payments(#3 repeated)。
func parseUpgradeRequest(body []byte) (srcLv, srcExp uint64, payments []gachaCost, err error) {
	fs, err := pbwire.Decode(body)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, f := range fs {
		switch f.Num {
		case 1:
			if f.Wire == 0 {
				srcExp = f.Var
			}
		case 2:
			if f.Wire == 0 {
				srcLv = f.Var
			}
		case 3:
			if f.Wire == 2 {
				id, kind, count := parseGachaItem(f.Data)
				if id != "" && count > 0 {
					payments = append(payments, gachaCost{id: id, kind: kind, count: count})
				}
			}
		}
	}
	return srcLv, srcExp, payments, nil
}

// lookupSuitEntry 在模块 5 里找 uid == suitID 的条目，返回下标与 ownedState。
func lookupSuitEntry(module []byte, suitID string) (int, []byte, bool) {
	entries := gachaEntriesOf(append([]byte(nil), module...))
	if len(entries) == 0 {
		fs, err := pbwire.Decode(module)
		if err != nil {
			return -1, nil, false
		}
		entries = nil
		for i, f := range fs {
			if f.Num == 1 && f.Wire == 2 {
				entries = append(entries, pbwire.Field{Num: 1, Wire: 2, Data: f.Data})
				_ = i
			}
		}
	}
	for i, e := range entries {
		if protoStringField(e.Data, 1) == suitID {
			inner := gachaBytes(e.Data, 2)
			if inner == nil {
				return -1, nil, false
			}
			return i, inner, true
		}
	}
	return -1, nil, false
}

// setSuitCustomData 改写 ownedState（ItemInstance）的 customData 键值；缺失则追加。
func setSuitCustomData(state []byte, updates map[string]string) ([]byte, bool, error) {
	fs, err := pbwire.Decode(state)
	if err != nil {
		return nil, false, err
	}
	seen := make(map[string]bool, len(updates))
	changed := false
	for i, f := range fs {
		if f.Num != 5 || f.Wire != 2 {
			continue
		}
		key := protoStringField(f.Data, 1)
		want, ok := updates[key]
		if !ok {
			continue
		}
		seen[key] = true
		if protoStringField(f.Data, 2) != want {
			fs[i].Data = gachaEntry(key, []byte(want))
			changed = true
		}
	}
	for key, want := range updates {
		if seen[key] {
			continue
		}
		fs = append(fs, pbwire.Field{Num: 5, Wire: 2, Data: gachaEntry(key, []byte(want))})
		changed = true
	}
	if !changed {
		return state, false, nil
	}
	return encodeFields(fs), true, nil
}

// commitBattleSuitUpgradeLocked 处理战装升级：扣经验道具、加经验、升级、写回模块 5。
func (s *Server) commitBattleSuitUpgradeLocked(suitID string, reqBody []byte, now uint64) ([]byte, int, error) {
	if suitID == "" {
		return nil, http.StatusBadRequest, errors.New("empty battle suit id")
	}
	_, _, payments, err := parseUpgradeRequest(reqBody)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}

	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, suitModule, err := loginModule(blocks, 5)
	if err != nil || suitIdx < 0 || len(suitModule) == 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	_, state, ok := lookupSuitEntry(suitModule, suitID)
	if !ok {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}

	if len(s.suitTotals) == 0 || len(s.suitItemExp) == 0 {
		return nil, http.StatusServiceUnavailable, errors.New("battle suit experience tables missing")
	}
	rules, err := suitProgression()
	if err != nil {
		return nil, http.StatusServiceUnavailable, err
	}
	_, cap, err := rules.currentBreakCap(state)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	level, err := suitProgressValue(state, "Level", 1)
	if err != nil || level == 0 {
		return nil, http.StatusInternalServerError, errors.New("invalid battle suit level")
	}
	if level >= cap.level {
		return nil, http.StatusConflict, errors.New("battle suit has reached its current level cap")
	}
	if cap.level > uint64(len(s.suitTotals)) {
		return nil, http.StatusServiceUnavailable, errors.New("battle suit experience table does not cover the current cap")
	}
	exp, err := suitProgressValue(state, "Exp", 0)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	maxTotal := s.suitTotals[cap.level-1]
	baseTotal := s.suitTotals[level-1]
	remaining := maxTotal - baseTotal - min(exp, maxTotal-baseTotal)
	total := maxTotal - remaining

	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	need := map[string]uint64{}
	order := []gachaCost{}
	for _, p := range payments {
		itemExp := s.suitItemExp[p.id]
		if itemExp == 0 || p.kind != "BattleSuitExp" {
			return nil, http.StatusBadRequest, fmt.Errorf("invalid battle suit experience item %s", p.id)
		}
		if p.count > have[p.id]-need[p.id] {
			return nil, http.StatusConflict, fmt.Errorf("not enough %s", p.id)
		}
		if need[p.id] == 0 {
			order = append(order, p)
		}
		need[p.id] += p.count
		remaining = maxTotal - total
		if p.count <= remaining/itemExp {
			total += p.count * itemExp
		} else {
			total = maxTotal
		}
	}
	newLevel, newExp := s.battleSuitLevelExp(total)

	// 扣道具
	login := s.loginBody
	for _, p := range order {
		login, _, err = GiveItem(login, p.id, p.kind, -int64(need[p.id]))
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}

	// 写回战装实例
	newState, _, err := setSuitCustomData(state, map[string]string{
		"Level": strconv.FormatUint(newLevel, 10),
		"Exp":   strconv.FormatUint(newExp, 10),
	})
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entries := gachaEntriesOf(suitModule)
	var newModule []byte
	for _, e := range entries {
		if protoStringField(e.Data, 1) == suitID {
			newModule = pbwire.AppendBytes(newModule, 1, gachaEntry(suitID, newState))
			continue
		}
		newModule = appendField(newModule, e)
	}
	if top, blocks, err = splitBlk2(login); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if suitIdx, _, _, err = loginModule(blocks, 5); err != nil || suitIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	if blocks, err = setLoginModule(blocks, suitIdx, 5, newModule); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if suitIdx, _, _, err = loginModule(blocks, 5); err != nil || suitIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	if invIdx = findInventoryBlock(blocks); invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	_ = now

	delta := pbwire.AppendBytes(nil, 2, blocks[invIdx].Data)
	delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 5, mustModule(blocks, suitIdx, 5)))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// suitCustomDataValue 读取 ownedState 的 customData 指定键值（不存在返回 ""）。
func suitCustomDataValue(state []byte, key string) string {
	fs, err := pbwire.Decode(state)
	if err != nil {
		return ""
	}
	for _, f := range fs {
		if f.Num == 5 && f.Wire == 2 && protoStringField(f.Data, 1) == key {
			return protoStringField(f.Data, 2)
		}
	}
	return ""
}

// ---- 装备穿戴（POST /player/battle_suit/{suitID}/equip） ----
//
// 客户端请求体 BattleSuitEquipRequest：{1: map<string,string> equipments}（repeated map entry {1: 槽键, 2: 装备 uid}）。
// 槽键：客户端运行时（Frida 实测 BattleSuitEntityUtility.ToCorrespondingId / BattleSuitDataKey）只认
// EarringsId/GlovesId/ArmorId/ShoesId/NecklaceId/RingId 这套老键名；抓包里新战装出现的 EquipmentSlot0..5
// 是线上快照的真实数据但客户端实际不读（读它得到 Option=None，槽位显示空）。所以规范键 = 老键名，
// 若战装 customData 里原本带 EquipmentSlotN 则同步写一份镜像保持一致。
// 槽序与 equipment.csv 的 type 列、EquipmentType 枚举声明顺序一致：0 Earrings、1 Gloves、2 Armor、3 Shoes、4 Necklace、5 Ring。
//
// 服务端双向维护：战装 customData 的槽键写装备 uid；装备实例（模块 8）customData 的 BattleSuitId 写该战装 id
// （空串 = 未穿戴）。被顶替的旧装备清空 BattleSuitId；同一 uid 换槽会清掉原槽；跨战装挪动会清掉原战装的槽。

var equipSlotLegacy = [6]string{"EarringsId", "GlovesId", "ArmorId", "ShoesId", "NecklaceId", "RingId"}
var equipSlotTypes = [6]string{"earrings", "gloves", "armor", "shoes", "necklace", "ring"}

// equipSlotIndex 把槽位键 / 装备类型名折算成 0..5；不是装备槽键时返回 -1。
func equipSlotIndex(key string) int {
	k := strings.ToLower(strings.TrimSpace(key))
	if strings.HasPrefix(k, "equipmentslot") {
		if n, err := strconv.Atoi(strings.TrimPrefix(k, "equipmentslot")); err == nil && n >= 0 && n < len(equipSlotTypes) {
			return n
		}
	}
	for i, nm := range equipSlotTypes {
		if k == nm || k == nm+"id" {
			return i
		}
	}
	return -1
}

// isEquipSlotKey 判断 customData 的键是否为装备槽键（EquipmentSlotN 或老式 XxxId，不含 OutfitId/SkillId）。
func isEquipSlotKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if !strings.HasPrefix(k, "equipmentslot") {
		found := false
		for _, nm := range equipSlotTypes {
			if k == nm+"id" {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return equipSlotIndex(k) >= 0
}

// suitSlotKeyFor 返回写入该战装 customData 时使用的规范槽键（客户端认的 EarringsId 这套）。
func suitSlotKeyFor(_ map[string]string, key string) string {
	idx := equipSlotIndex(key)
	if idx < 0 {
		return ""
	}
	return equipSlotLegacy[idx]
}

// syncSuitSlotMirror 把 key 对应的 EquipmentSlotN 镜像键（如果该战装本来就有这个键）同步成 uid。
func syncSuitSlotMirror(kv map[string]string, key, uid string) bool {
	idx := equipSlotIndex(key)
	if idx < 0 {
		return false
	}
	mirror := "EquipmentSlot" + strconv.Itoa(idx)
	if _, ok := kv[mirror]; !ok {
		return false
	}
	if kv[mirror] == uid {
		return false
	}
	kv[mirror] = uid
	return true
}

// normalizeSuitSlots synchronizes captured template keys with the keys read by the client.
func normalizeSuitSlots(kv map[string]string) bool {
	changed := false
	for i, legacy := range equipSlotLegacy {
		mirror := "EquipmentSlot" + strconv.Itoa(i)
		mv, hasMirror := kv[mirror]
		lv, hasLegacy := kv[legacy]
		if !hasMirror && !hasLegacy {
			continue
		}
		canonical := lv
		if canonical == "" {
			canonical = mv
		}
		if !hasLegacy || lv != canonical {
			kv[legacy] = canonical
			changed = true
		}
		if hasMirror && mv != canonical {
			kv[mirror] = canonical
			changed = true
		}
	}
	return changed
}

// FixBattleSuitSlots 把已落盘战装（模块 5）的槽位数据迁移到客户端实际读取的键名（幂等）：
//  1. EquipmentSlotN 有值而 EarringsId 这套为空/缺失 → 拷到老键名；
//  2. 两者都在但值不同 → 以非空老键名为准（老键名为空则取镜像值）；
//  3. 已有老键名的战装若带 EquipmentSlotN 镜像则同步一致。
//
// 返回修改过的战装件数。需在 Load 之后调用（s.loginBody 已就绪）。
func (s *Server) FixBattleSuitSlots() (int, error) {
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
	fixed := 0
	var out []byte
	for _, e := range gachaEntriesOf(mod) {
		id := protoStringField(e.Data, 1)
		st := gachaBytes(e.Data, 2)
		if id == "" || st == nil {
			out = appendField(out, e)
			continue
		}
		kv := itemCustomDataMap(st)
		if !normalizeSuitSlots(kv) {
			out = appendField(out, e)
			continue
		}
		updated, _, serr := setSuitCustomData(st, kv)
		if serr != nil {
			return fixed, serr
		}
		out = pbwire.AppendBytes(out, 1, gachaEntry(id, updated))
		fixed++
	}
	if fixed == 0 {
		return 0, nil
	}
	if blocks, err = setLoginModule(blocks, idx, 5, out); err != nil {
		return 0, err
	}
	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return 0, err
	}
	return fixed, nil
}

// itemCustomDataMap 取出 ItemInstance state 的 #5 customData 键值表。
func itemCustomDataMap(state []byte) map[string]string {
	kv := map[string]string{}
	fs, err := pbwire.Decode(state)
	if err != nil {
		return kv
	}
	for _, f := range fs {
		if f.Num == 5 && f.Wire == 2 {
			kv[protoStringField(f.Data, 1)] = protoStringField(f.Data, 2)
		}
	}
	return kv
}

// parseBattleSuitEquipRequest 解 BattleSuitEquipRequest 的 map：repeated #1 map entry {#1: 槽键, #2: uid}。
func parseBattleSuitEquipRequest(body []byte) ([][2]string, error) {
	fs, err := pbwire.Decode(body)
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, f := range fs {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		key := protoStringField(f.Data, 1)
		if key == "" {
			continue
		}
		out = append(out, [2]string{key, protoStringField(f.Data, 2)})
	}
	return out, nil
}

// commitBattleSuitEquipLocked 处理战装穿戴：逐槽写入、双向维护 BattleSuitId、回模块 5 + 模块 8 delta。
func (s *Server) commitBattleSuitEquipLocked(suitID string, reqBody []byte, now uint64) ([]byte, int, error) {
	if suitID == "" {
		return nil, http.StatusBadRequest, errors.New("empty battle suit id")
	}
	pairs, err := parseBattleSuitEquipRequest(reqBody)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, suitModule, err := loginModule(blocks, 5)
	if err != nil || suitIdx < 0 || len(suitModule) == 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	if _, _, ok := lookupSuitEntry(suitModule, suitID); !ok {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	equipIdx, _, equipModule, err := loginModule(blocks, 8)
	if err != nil || equipIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("equipment module missing")
	}

	type itemState struct {
		id    string
		state []byte
		kv    map[string]string
		dirty bool
	}
	var suits []*itemState
	suitByID := map[string]*itemState{}
	for _, e := range gachaEntriesOf(suitModule) {
		id := protoStringField(e.Data, 1)
		st := gachaBytes(e.Data, 2)
		if id == "" || st == nil {
			continue
		}
		it := &itemState{id: id, state: st, kv: itemCustomDataMap(st)}
		suits = append(suits, it)
		suitByID[id] = it
	}
	target := suitByID[suitID]
	if target == nil {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	equips := map[string]*itemState{}
	for _, e := range gachaEntriesOf(equipModule) {
		uid := protoStringField(e.Data, 1)
		st := gachaBytes(e.Data, 2)
		if uid == "" || st == nil {
			continue
		}
		equips[uid] = &itemState{id: uid, state: st, kv: itemCustomDataMap(st)}
	}

	// 1) 逐槽写入（空串 = 卸下）
	for _, p := range pairs {
		slotKey := suitSlotKeyFor(target.kv, p[0])
		if slotKey == "" {
			return nil, http.StatusBadRequest, fmt.Errorf("unknown equipment slot %q", p[0])
		}
		uid := strings.TrimSpace(p[1])
		if uid != "" && equips[uid] == nil {
			return nil, http.StatusNotFound, fmt.Errorf("equipment %q not owned", uid)
		}
		if uid != "" {
			// 同一件装备只能占一个槽：把它从其它槽（本战装别的槽或别的战装）上摘掉。
			for _, sm := range suits {
				for k, v := range sm.kv {
					if v != uid || !isEquipSlotKey(k) {
						continue
					}
					if sm == target && k == slotKey {
						continue
					}
					sm.kv[k] = ""
					syncSuitSlotMirror(sm.kv, k, "")
					sm.dirty = true
				}
			}
		}
		if target.kv[slotKey] != uid {
			target.kv[slotKey] = uid
			target.dirty = true
		}
		if syncSuitSlotMirror(target.kv, slotKey, uid) {
			target.dirty = true
		}
	}

	// 2) 按最终槽位重算每件装备的 BattleSuitId（处理顶替 / 换槽 / 跨战装挪动）
	owner := map[string]string{}
	for _, sm := range suits {
		for k, v := range sm.kv {
			if v == "" || !isEquipSlotKey(k) {
				continue
			}
			owner[v] = sm.id
		}
	}
	for uid, ent := range equips {
		want := owner[uid]
		if ent.kv["BattleSuitId"] != want {
			ent.kv["BattleSuitId"] = want
			ent.dirty = true
		}
	}

	// 3) 写回两个模块
	rebuild := func(module []byte, items map[string]*itemState) ([]byte, error) {
		var out []byte
		for _, e := range gachaEntriesOf(module) {
			uid := protoStringField(e.Data, 1)
			ent := items[uid]
			if ent == nil || !ent.dirty {
				out = appendField(out, e)
				continue
			}
			updated, _, serr := setSuitCustomData(ent.state, ent.kv)
			if serr != nil {
				return nil, serr
			}
			out = pbwire.AppendBytes(out, 1, gachaEntry(uid, updated))
		}
		return out, nil
	}
	newSuitModule, err := rebuild(suitModule, suitByID)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	newEquipModule, err := rebuild(equipModule, equips)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if blocks, err = setLoginModule(blocks, suitIdx, 5, newSuitModule); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if blocks, err = setLoginModule(blocks, equipIdx, 8, newEquipModule); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_ = now

	delta := pbwire.AppendBytes(nil, 2, blocks[invIdx].Data)
	delta = appendModuleDelta(delta, blocks, 5)
	delta = appendModuleDelta(delta, blocks, 8)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// commitBattleSuitOutfitLocked 处理外观切换：
// POST /player/battle_suit/{suitID}/outfit，请求体 SetOutfitRequest{1: outfitId}
// （外观物品 itemId，如 "Kart_8_outfit1"；空串 = 预设外观）。
// 把外观 id 写进该战装 customData.OutfitId，回模块 5 delta。
func (s *Server) commitBattleSuitOutfitLocked(suitID string, reqBody []byte, now uint64) ([]byte, int, error) {
	if suitID == "" {
		return nil, http.StatusBadRequest, errors.New("empty battle suit id")
	}
	outfitID := protoStringField(reqBody, 1)
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, suitModule, err := loginModule(blocks, 5)
	if err != nil || suitIdx < 0 || len(suitModule) == 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	if _, _, ok := lookupSuitEntry(suitModule, suitID); !ok {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	if outfitID != "" {
		oidx, _, opayload, oerr := loginModule(blocks, outfitsModuleNumber)
		if oerr != nil || oidx < 0 {
			return nil, http.StatusInternalServerError, errors.New("outfits module missing")
		}
		owned := OwnedOutfits(opayload)
		found := false
		for k, v := range owned {
			if k == outfitID || v == outfitID {
				found = true
				break
			}
		}
		if !found {
			return nil, http.StatusNotFound, fmt.Errorf("outfit %q not owned", outfitID)
		}
	}

	var outModule []byte
	changed := false
	for _, e := range gachaEntriesOf(suitModule) {
		id := protoStringField(e.Data, 1)
		st := gachaBytes(e.Data, 2)
		if id != suitID || st == nil {
			outModule = appendField(outModule, e)
			continue
		}
		kv := itemCustomDataMap(st)
		if kv["OutfitId"] == outfitID {
			outModule = appendField(outModule, e)
			continue
		}
		kv["OutfitId"] = outfitID
		updated, _, serr := setSuitCustomData(st, kv)
		if serr != nil {
			return nil, http.StatusInternalServerError, serr
		}
		outModule = pbwire.AppendBytes(outModule, 1, gachaEntry(id, updated))
		changed = true
	}
	if changed {
		if blocks, err = setLoginModule(blocks, suitIdx, 5, outModule); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		updated := rebuildBlk2(top, blocks)
		if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
			updated = refreshed
			if _, b2, serr := splitBlk2(updated); serr == nil {
				blocks = b2
			}
		}
		if err := s.writeLoginStateLocked(updated); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	_ = now
	delta := pbwire.AppendBytes(nil, 2, blocks[invIdx].Data)
	delta = appendModuleDelta(delta, blocks, 5)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleBattleSuit 处理 POST /player/battle_suit/{suitID}/{action}。
func (s *Server) handleBattleSuit(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/player/battle_suit/")
	parts := strings.Split(rest, "/")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusOK)
		return
	}
	if len(parts) == 4 && parts[1] == "skill" && parts[3] == "upgrade" {
		index, err := strconv.Atoi(parts[2])
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reqBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			http.Error(w, "invalid skill upgrade body", http.StatusBadRequest)
			return
		}
		var nonce uint64
		if header := r.Header.Get("Nonce"); header != "" {
			nonce, err = strconv.ParseUint(header, 10, 31)
			if err != nil {
				http.Error(w, "invalid skill upgrade nonce", http.StatusBadRequest)
				return
			}
		}
		s.mu.Lock()
		delta, status, err := s.commitBattleSuitSkillUpgradeLocked(parts[0], index, reqBody, nonce)
		s.mu.Unlock()
		if err != nil {
			s.log.Warn("battle suit skill upgrade rejected", "suit", parts[0], "skill", index, "status", status, "err", err)
		}
		if status != http.StatusOK {
			http.Error(w, err.Error(), status)
			return
		}
		s.log.Info("battle suit skill upgrade settled", "suit", parts[0], "skill", index, "req_bytes", len(reqBody), "resp_bytes", len(delta))
		writeProto(w, delta)
		return
	}
	if len(parts) != 2 {
		w.WriteHeader(http.StatusOK)
		return
	}
	suitID, action := parts[0], parts[1]
	switch action {
	case "upgrade", "equip", "outfit", "awake", "divinebond", "break_through", "evolve":
	default:
		// 其它养成操作暂未实现：保持旧行为（200 空响应），等客户端实测再补。
		s.log.Info("battle suit action unimplemented", "suit", suitID, "action", action, "req_bytes", r.ContentLength)
		w.WriteHeader(http.StatusOK)
		return
	}
	reqBody, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if readErr != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(readErr, &sizeErr) {
			http.Error(w, "battle suit request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "cannot read battle suit request", http.StatusBadRequest)
		}
		return
	}
	s.mu.Lock()
	var delta []byte
	var status int
	var err error
	switch action {
	case "break_through", "evolve":
		delta, status, err = s.commitBattleSuitProgressionLocked(suitID, action, reqBody)
	case "divinebond":
		delta, status, err = s.commitBattleSuitDivineBondLocked(suitID, reqBody)
	case "awake":
		delta, status, err = s.commitBattleSuitAwakeLocked(suitID, reqBody)
	case "equip":
		delta, status, err = s.commitBattleSuitEquipLocked(suitID, reqBody, uint64(time.Now().Unix()))
	case "outfit":
		delta, status, err = s.commitBattleSuitOutfitLocked(suitID, reqBody, uint64(time.Now().Unix()))
	default:
		delta, status, err = s.commitBattleSuitUpgradeLocked(suitID, reqBody, uint64(time.Now().Unix()))
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("battle suit "+action+" rejected", "suit", suitID, "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("battle suit "+action+" settled", "suit", suitID, "req_bytes", len(reqBody), "resp_bytes", len(delta))
	writeProto(w, delta)
}
