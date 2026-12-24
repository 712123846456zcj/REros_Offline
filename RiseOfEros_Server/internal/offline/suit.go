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

	// 库存校验 + 前置检查
	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	var gain uint64
	need := map[string]uint64{}
	order := []gachaCost{}
	for _, p := range payments {
		if need[p.id] == 0 {
			order = append(order, p)
		}
		need[p.id] += p.count
		gain += p.count * s.suitItemExp[p.id]
	}
	for _, p := range order {
		if have[p.id] < need[p.id] {
			return nil, http.StatusConflict, fmt.Errorf("not enough %s (have %d, need %d)", p.id, have[p.id], need[p.id])
		}
	}

	// 当前等级 / 级内经验
	level, _ := strconv.ParseUint(suitCustomDataValue(state, "Level"), 10, 64)
	if level == 0 {
		level = 1
	}
	exp, _ := strconv.ParseUint(suitCustomDataValue(state, "Exp"), 10, 64)
	var baseTotal uint64
	if int(level) <= len(s.suitTotals) {
		baseTotal = s.suitTotals[level-1]
	}
	total := baseTotal + exp + gain
	newLevel, newExp := s.battleSuitLevelExp(total)
	if newLevel < level {
		newLevel = level
	}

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

// handleBattleSuit 处理 POST /player/battle_suit/{suitID}/{action}。
func (s *Server) handleBattleSuit(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/player/battle_suit/")
	parts := strings.Split(rest, "/")
	if r.Method != http.MethodPost || len(parts) != 2 {
		w.WriteHeader(http.StatusOK)
		return
	}
	suitID, action := parts[0], parts[1]
	if action != "upgrade" {
		// 其它养成操作暂未实现：保持旧行为（200 空响应），等客户端实测再补。
		s.log.Info("battle suit action unimplemented", "suit", suitID, "action", action, "req_bytes", r.ContentLength)
		w.WriteHeader(http.StatusOK)
		return
	}
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	s.mu.Lock()
	delta, status, err := s.commitBattleSuitUpgradeLocked(suitID, reqBody, uint64(time.Now().Unix()))
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("battle suit upgrade rejected", "suit", suitID, "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("battle suit upgrade settled", "suit", suitID, "req_bytes", len(reqBody), "resp_bytes", len(delta))
	writeProto(w, delta)
}
