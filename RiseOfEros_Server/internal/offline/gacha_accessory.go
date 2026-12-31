package offline

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 配件池（GachaEventA040 伊娜丝·圣夜赠礼）位于 /login #2 模块 34（GachaAccessory）：
// 重复条目 {1: 池 id, 2: 事件}；事件字段 1 Id、2 Duration、3 Meta、4 CostItem、
// 5 BonusReward、6 BonusRewardClamed(bool)、7 repeated 奖励 {1: Item, 2: Claimed(bool)}。
const accessoryModuleNumber = 34

type accessoryReward struct {
	id      string
	kind    string
	count   uint64
	claimed bool
}

// loadAccessoryModule 取出模块 34 的条目列表；模块不存在时 modIdx=-1。
func loadAccessoryModule(login []byte) (top []pbwire.Field, blocks []pbwire.Field, modIdx int, entries []pbwire.Field, err error) {
	top, blocks, err = splitBlk2(login)
	if err != nil {
		return nil, nil, -1, nil, err
	}
	modIdx, _, module, err := loginModule(blocks, accessoryModuleNumber)
	if err != nil {
		return nil, nil, -1, nil, err
	}
	if modIdx < 0 {
		return top, blocks, -1, nil, nil
	}
	entries, err = pbwire.Decode(module)
	if err != nil {
		return nil, nil, -1, nil, err
	}
	return top, blocks, modIdx, entries, nil
}

func findAccessoryEntry(entries []pbwire.Field, poolID string) int {
	for i := range entries {
		if entries[i].Num == 1 && entries[i].Wire == 2 && protoStringField(entries[i].Data, 1) == poolID {
			return i
		}
	}
	return -1
}

func parseAccessoryReward(data []byte) (accessoryReward, bool) {
	var r accessoryReward
	sawItem := false
	fs, err := pbwire.Decode(data)
	if err != nil {
		return r, false
	}
	for _, f := range fs {
		switch {
		case f.Num == 1 && f.Wire == 2:
			id, kind, count := parseGachaItem(f.Data)
			if id == "" {
				return r, false
			}
			r.id, r.kind, r.count = id, kind, count
			if r.count == 0 {
				r.count = 1
			}
			sawItem = true
		case f.Num == 2 && f.Wire == 0:
			r.claimed = f.Var != 0
		}
	}
	return r, sawItem
}

func markAccessoryRewardClaimed(data []byte) ([]byte, error) {
	fs, err := pbwire.Decode(data)
	if err != nil {
		return nil, err
	}
	marked := false
	for i := range fs {
		if fs[i].Num == 2 && fs[i].Wire == 0 {
			fs[i].Var = 1
			marked = true
		}
	}
	if !marked {
		fs = append(fs, pbwire.Field{Num: 2, Wire: 0, Var: 1})
	}
	return encodeFields(fs), nil
}

func (s *Server) isAccessoryPoolLocked(poolID string) bool {
	if poolID == "" {
		return false
	}
	_, _, modIdx, entries, err := loadAccessoryModule(s.loginBody)
	if err != nil || modIdx < 0 {
		return false
	}
	return findAccessoryEntry(entries, poolID) >= 0
}

// commitAccessoryDrawLocked 执行一次配件池召唤：校验/扣除 CostItem（数量 0 视为免费），
// 从未领取奖励中随机取 1 条发放，并把该条标记为已领取后写回模块 34。
func (s *Server) commitAccessoryDrawLocked(poolID string, rng func() float64) ([]byte, int, error) {
	_, _, modIdx, entries, err := loadAccessoryModule(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if modIdx < 0 {
		return nil, http.StatusNotImplemented, fmt.Errorf("gacha accessory module missing")
	}
	entryIdx := findAccessoryEntry(entries, poolID)
	if entryIdx < 0 {
		return nil, http.StatusNotImplemented, fmt.Errorf("gacha accessory pool %q not configured", poolID)
	}
	eventFields, err := pbwire.Decode(gachaBytes(entries[entryIdx].Data, 2))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}

	var costID, costKind string
	var costCount uint64
	var rewardAt []int
	var rewards []accessoryReward
	for i := range eventFields {
		switch {
		case eventFields[i].Num == 4 && eventFields[i].Wire == 2:
			costID, costKind, costCount = parseGachaItem(eventFields[i].Data)
		case eventFields[i].Num == 7 && eventFields[i].Wire == 2:
			r, ok := parseAccessoryReward(eventFields[i].Data)
			if !ok {
				continue
			}
			rewardAt = append(rewardAt, i)
			rewards = append(rewards, r)
		}
	}
	var unclaimed []int
	for i, r := range rewards {
		if !r.claimed {
			unclaimed = append(unclaimed, i)
		}
	}
	if len(unclaimed) == 0 {
		return nil, http.StatusConflict, errors.New("all accessory rewards claimed")
	}
	if costID != "" && costCount > 0 {
		inv, err := Inventory(s.loginBody)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		var have uint64
		for _, it := range inv {
			if it.ID == costID {
				have = it.Count
				break
			}
		}
		if have < costCount {
			return nil, http.StatusConflict, fmt.Errorf("not enough %s (%d < %d)", costID, have, costCount)
		}
	}
	pick := int(rng() * float64(len(unclaimed)))
	if pick < 0 {
		pick = 0
	}
	if pick >= len(unclaimed) {
		pick = len(unclaimed) - 1
	}
	rewardIdx := unclaimed[pick]
	r := rewards[rewardIdx]

	login := s.loginBody
	if costID != "" && costCount > 0 {
		if login, _, err = GiveItem(login, costID, costKind, -int64(costCount)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	if login, _, err = GiveItem(login, r.id, r.kind, int64(r.count)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	marked, err := markAccessoryRewardClaimed(eventFields[rewardAt[rewardIdx]].Data)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	eventFields[rewardAt[rewardIdx]].Data = marked
	entries[entryIdx].Data = gachaEntry(poolID, encodeFields(eventFields))

	_, _, invIdx, updated, err := finishAccessoryUpdate(login, modIdx, entries)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_, b2, _ := splitBlk2(updated)
	if invIdx < 0 {
		invIdx = findInventoryBlock(b2)
	}
	delta := accessoryRewardDelta(b2, invIdx, findModuleIndex(b2, accessoryModuleNumber), r.id, r.kind, r.count, false)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// finishAccessoryUpdate 把 entries 写回模块 34 并重建 login，返回新 login 与库存块索引。
func finishAccessoryUpdate(login []byte, modIdx int, entries []pbwire.Field) (top []pbwire.Field, blocks []pbwire.Field, invIdx int, updated []byte, err error) {
	top, blocks, err = splitBlk2(login)
	if err != nil {
		return nil, nil, -1, nil, err
	}
	blocks, err = setLoginModule(blocks, modIdx, accessoryModuleNumber, encodeFields(entries))
	if err != nil {
		return nil, nil, -1, nil, err
	}
	invIdx = findInventoryBlock(blocks)
	updated = rebuildBlk2(top, blocks)
	return top, blocks, invIdx, updated, nil
}

func findModuleIndex(blocks []pbwire.Field, num int) int {
	idx, _, _, err := loginModule(blocks, num)
	if err != nil {
		return -1
	}
	return idx
}

// accessoryRewardDelta 构造配件池响应：clear=false 时奖励放 PlayGachaEvent（#1.#1），
// clear=true 时放 GainItemEvent（#1.#4）；同时带背包块与模块 34 增量。
func accessoryRewardDelta(blocks []pbwire.Field, invIdx, modIdx int, id, kind string, count uint64, clear bool) []byte {
	group := pbwire.AppendBytes(nil, 1, gachaRewardRecordCount(id, kind, count, nil))
	inner := 1
	if clear {
		inner = 4
	}
	delta := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, inner, group))
	if invIdx >= 0 && invIdx < len(blocks) {
		delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	}
	if modIdx >= 0 && modIdx < len(blocks) {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, accessoryModuleNumber, mustModule(blocks, modIdx, accessoryModuleNumber)))
	}
	return delta
}

// commitAccessoryClearRewardLocked 领取配件池「完美奖励」（事件 #5 BonusReward）。
func (s *Server) commitAccessoryClearRewardLocked(poolID string) ([]byte, int, error) {
	_, _, modIdx, entries, err := loadAccessoryModule(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if modIdx < 0 {
		return nil, http.StatusNotImplemented, errors.New("gacha accessory module missing")
	}
	entryIdx := findAccessoryEntry(entries, poolID)
	if entryIdx < 0 {
		return nil, http.StatusNotImplemented, fmt.Errorf("gacha accessory pool %q not configured", poolID)
	}
	eventFields, err := pbwire.Decode(gachaBytes(entries[entryIdx].Data, 2))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var bonusID, bonusKind string
	var bonusCount uint64
	var bonusClaimed bool
	allClaimed := true
	rewardSeen := 0
	for i := range eventFields {
		switch {
		case eventFields[i].Num == 5 && eventFields[i].Wire == 2:
			bonusID, bonusKind, bonusCount = parseGachaItem(eventFields[i].Data)
		case eventFields[i].Num == 6 && eventFields[i].Wire == 0:
			bonusClaimed = eventFields[i].Var != 0
		case eventFields[i].Num == 7 && eventFields[i].Wire == 2:
			if r, ok := parseAccessoryReward(eventFields[i].Data); ok {
				rewardSeen++
				if !r.claimed {
					allClaimed = false
				}
			}
		}
	}
	if bonusID == "" {
		return nil, http.StatusNotFound, errors.New("accessory pool has no bonus reward")
	}
	if bonusCount == 0 {
		bonusCount = 1
	}
	if !allClaimed || rewardSeen == 0 {
		return nil, http.StatusConflict, errors.New("accessory rewards not all claimed")
	}
	if bonusClaimed {
		// 幂等：已领取时只回模块 34 刷新，不重复发奖。
		_, blocks, _, _, err := loadAccessoryModule(s.loginBody)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, accessoryModuleNumber, mustModule(blocks, modIdx, accessoryModuleNumber)))
		delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
		delta = pbwire.AppendUvarint(delta, 5, 1)
		return delta, http.StatusOK, nil
	}

	login, _, err := GiveItem(s.loginBody, bonusID, bonusKind, int64(bonusCount))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	marked := false
	for i := range eventFields {
		if eventFields[i].Num == 6 && eventFields[i].Wire == 0 {
			eventFields[i].Var = 1
			marked = true
		}
	}
	if !marked {
		eventFields = append(eventFields, pbwire.Field{Num: 6, Wire: 0, Var: 1})
	}
	entries[entryIdx].Data = gachaEntry(poolID, encodeFields(eventFields))

	_, _, invIdx, updated, err := finishAccessoryUpdate(login, modIdx, entries)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_, b2, _ := splitBlk2(updated)
	if invIdx < 0 {
		invIdx = findInventoryBlock(b2)
	}
	delta := accessoryRewardDelta(b2, invIdx, findModuleIndex(b2, accessoryModuleNumber), bonusID, bonusKind, bonusCount, true)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleGachaAccessoryClearReward 处理 POST /gacha_accessory/clear_reward/{pool}
// （兼容 /gacha_accessory/reward/{pool}，池 id 也可放在 body #1）。
func (s *Server) handleGachaAccessoryClearReward(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	poolID := protoStringField(reqBody, 1)
	if poolID == "" {
		for _, prefix := range []string{"/gacha_accessory/clear_reward/", "/gacha_accessory/reward/"} {
			if strings.HasPrefix(r.URL.Path, prefix) {
				poolID = strings.TrimPrefix(r.URL.Path, prefix)
				break
			}
		}
	}
	s.mu.Lock()
	if poolID == "" {
		poolID = s.accessoryPoolIDFromPathLocked(r.URL.Path)
	}
	delta, status, err := s.commitAccessoryClearRewardLocked(poolID)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("gacha accessory clear reward rejected", "pool", poolID, "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("gacha accessory clear reward", "pool", poolID, "resp_bytes", len(delta))
	writeProto(w, delta)
}

// accessoryPoolIDFromPathLocked 从路径里匹配模块 34 的池 id（调用方已持锁）。
func (s *Server) accessoryPoolIDFromPathLocked(path string) string {
	_, _, modIdx, entries, err := loadAccessoryModule(s.loginBody)
	if err != nil || modIdx < 0 {
		return ""
	}
	for i := range entries {
		if entries[i].Num != 1 || entries[i].Wire != 2 {
			continue
		}
		if id := protoStringField(entries[i].Data, 1); id != "" && strings.Contains(path, id) {
			return id
		}
	}
	return ""
}

// handleGachaAccessoryFallback 兜底处理客户端可能使用的其它 /gacha_accessory/* 路径：
// probability 返回空消息（客户端解析为默认空结果），其它 POST 视为领取完美奖励。
func (s *Server) handleGachaAccessoryFallback(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "probability") {
		writeProto(w, nil)
		return
	}
	s.handleGachaAccessoryClearReward(w, r)
}
