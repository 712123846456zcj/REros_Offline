package offline

import (
	"sort"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// outfitsModuleNumber 是 login blk2 / StateUpdate 里 Outfits 的模块号
// （Pinkcore.Heros.Rest.PlayerUniversalResponse.Types.StateUpdate.OutfitsFieldNumber）。
const outfitsModuleNumber = 50

// Outfits 模块结构（Pinkcore.Heros.Rest.Outfits，2026-12-24 23:10 Frida 实测）：
//
//	Outfits { 1: ItemInstanceMapDeltaUpdate outfits_ }
//	ItemInstanceMapDeltaUpdate oneof { 1: Delta delta, 2: Replace replace }
//	Delta   { 1: map<string,ItemInstance> put, 2: repeated string delete }
//	Replace { 1: map<string,ItemInstance> data }
//	map entry = { 1: key, 2: ItemInstance{1:id, 2:itemId, 3:expireAt, 4:type, 5:customData, 6:quantity, 7:createAt} }
//
// 常量来源（probe_replace_const.py）：Delta.PutFieldNumber=1/DeleteFieldNumber=2，
// Replace.DataFieldNumber=1，ItemInstanceMapDeltaUpdate.DeltaFieldNumber=1/ReplaceFieldNumber=2，
// StateUpdate.OutfitsFieldNumber=50。Replace 是消息包装而不是 map 字段本身——
// 直接把 map 条目写在 field 2 下会被客户端当成未知字段，Replace.data_ 为空，
// ItemInstanceUpdateWrapper._instanceMap 永远是 0 条（外观锁不消失）。
//
// 客户端 BattleSuitOutfitPackDataModel 的拥有判定（IsOutfitItemOwned / QueryOwnedOutfitItemInstance）
// 读的是 ItemInstanceUpdateWrapper.InstanceMap（来自这个模块）：
//
//	IsOutfitItemOwned(id) = InstanceMap.GetValueOrNone(id).Map(x => x.ExpireAt == -1).ValueOr(false)
//
// （Frida 实测 2026-12-24 23:20：OptionCollectionExtensions.GetValueOrNone / Option`1.Map /
// Option`1.ValueOr；Map 的 lambda 在 0x7ffbe70917c0：cmp qword ptr [rdx+0x28], -1; sete al，
// 0x28 即 ItemInstance.expireAt_）。所以 map 的 key 必须等于外观物品 id 本身（IsOutfitItemOwned 的入参），
// 且 ItemInstance.ExpireAt 必须是 -1（永久，uint64 全 1）；写 0 会被判为未拥有。
// 背包模块 3 里的堆叠 Outfit 物品不参与判定。所以发外观时既要写背包也要写模块 50。

// outfitExpireForever 是 ItemInstance.ExpireAt 表示永久拥有的哨兵值（客户端判定 x.ExpireAt == -1）。
const outfitExpireForever = ^uint64(0)

// outfitInstanceID 返回某个外观物品在 Outfits 模块里的实例 id / map key：
// 客户端按外观物品 id 直接查字典，所以 key 就是 itemID 本身。
func outfitInstanceID(itemID string) string {
	return itemID
}

// outfitMapEntry 构造一条 map<string,ItemInstance> entry。
func outfitMapEntry(id, itemID string, now uint64) []byte {
	inst := pbwire.AppendBytes(nil, 1, []byte(id))
	inst = pbwire.AppendBytes(inst, 2, []byte(itemID))
	inst = pbwire.AppendUvarint(inst, 3, outfitExpireForever)
	inst = pbwire.AppendBytes(inst, 4, []byte("Outfit"))
	inst = pbwire.AppendUvarint(inst, 6, 1)
	inst = pbwire.AppendUvarint(inst, 7, now)
	e := pbwire.AppendBytes(nil, 1, []byte(id))
	return pbwire.AppendBytes(e, 2, inst)
}

// outfitInstanceEntry 是一条 map entry 的可读形式（用于判定/迁移）。
type outfitInstanceEntry struct {
	Key      string
	ItemID   string
	ExpireAt uint64
}

// outfitEntries 解析 repeated map entry 为结构体列表。
func outfitEntries(raw []byte) []outfitInstanceEntry {
	var out []outfitInstanceEntry
	for _, f := range mustFields(raw) {
		if f.Wire != 2 {
			continue
		}
		var e outfitInstanceEntry
		for _, g := range mustFields(f.Data) {
			switch {
			case g.Num == 1 && g.Wire == 2:
				e.Key = string(g.Data)
			case g.Num == 2 && g.Wire == 2:
				for _, h := range mustFields(g.Data) {
					switch {
					case h.Num == 2 && h.Wire == 2:
						e.ItemID = string(h.Data)
					case h.Num == 3 && h.Wire == 0:
						e.ExpireAt = h.Var
					}
				}
			}
		}
		if e.Key != "" && e.ItemID != "" {
			out = append(out, e)
		}
	}
	return out
}

// outfitEntriesOfModule 取出 Outfits 模块里全部 map entry（兼容新旧布局）。
func outfitEntriesOfModule(module []byte) []outfitInstanceEntry {
	var out []outfitInstanceEntry
	for _, f := range mustFields(module) {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		for _, g := range mustFields(f.Data) {
			if g.Wire != 2 {
				continue
			}
			switch g.Num {
			case 2: // Replace{1: data map}
				out = append(out, outfitEntries(g.Data)...)
			case 1: // Delta{1: put map, 2: delete}
				for _, d := range mustFields(g.Data) {
					if d.Num == 1 && d.Wire == 2 {
						out = append(out, outfitEntries(d.Data)...)
					}
				}
			}
		}
	}
	return out
}

// outfitsModuleNormalized 判断模块 50 是否已是客户端能判拥有的格式：
// key == itemID 且 ExpireAt == -1。
func outfitsModuleNormalized(module []byte) bool {
	for _, e := range outfitEntriesOfModule(module) {
		if e.Key != e.ItemID || e.ExpireAt != outfitExpireForever {
			return false
		}
	}
	return true
}

// parseOutfitMapEntries 解析 repeated map entry，写入 key -> itemId。
func parseOutfitMapEntries(raw []byte, out map[string]string) {
	for _, e := range outfitEntries(raw) {
		out[e.Key] = e.ItemID
	}
}

// OwnedOutfits 解出 Outfits 模块里的已拥有外观实例（instanceId -> itemId）。
// 兼容旧布局（replace 下直接放 map 条目）与新布局（Replace{1: data map}）。
func OwnedOutfits(module []byte) map[string]string {
	out := map[string]string{}
	for _, f := range mustFields(module) {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		for _, g := range mustFields(f.Data) {
			if g.Wire != 2 {
				continue
			}
			switch g.Num {
			case 2: // Replace{1: data map}
				parseOutfitMapEntries(g.Data, out)
			case 1: // Delta{1: put map, 2: delete}
				for _, d := range mustFields(g.Data) {
					if d.Num == 1 && d.Wire == 2 {
						parseOutfitMapEntries(d.Data, out)
					}
				}
			}
		}
	}
	return out
}

// buildOutfitsModule 用 replace 模式重建 Outfits 模块（完整状态）。
// 空表时 Replace 消息体为空，整个模块等于回放原件 \x0a\x02\x12\x00。
func buildOutfitsModule(instances map[string]string, now uint64) []byte {
	keys := make([]string, 0, len(instances))
	for k := range instances {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var replace []byte
	for _, k := range keys {
		// Replace.data_ 是 map 字段 1：每个条目独立编码为 field 1。
		replace = pbwire.AppendBytes(replace, 1, outfitMapEntry(k, instances[k], now))
	}
	return pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 2, replace))
}

// outfitsModuleHasReplaceWrapper 判断模块 50 是否已是新布局（Replace 消息里包 map）。
func outfitsModuleHasReplaceWrapper(module []byte) bool {
	for _, f := range mustFields(module) {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		for _, g := range mustFields(f.Data) {
			if g.Num != 2 || g.Wire != 2 {
				continue
			}
			fs := mustFields(g.Data)
			if len(fs) == 0 {
				return true // 空 Replace 消息
			}
			return fs[0].Num == 1
		}
	}
	return false
}

// ensureOutfitInstances 在 login 的 Outfits 模块里补齐缺失的外观实例，返回新 login 与新增条数。
// 已有同 ItemId 的实例时不重复添加（幂等）。
func ensureOutfitInstances(login []byte, itemIDs []string, now uint64) ([]byte, int, error) {
	if len(itemIDs) == 0 {
		return login, 0, nil
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, 0, err
	}
	idx, _, payload, err := loginModule(blocks, outfitsModuleNumber)
	if err != nil {
		return login, 0, err
	}
	owned := OwnedOutfits(payload)
	// 统一重排为客户端判拥有的格式：key 用 itemID 本身。
	norm := make(map[string]string, len(owned)+len(itemIDs))
	for _, itemID := range owned {
		if itemID != "" {
			norm[outfitInstanceID(itemID)] = itemID
		}
	}
	haveItem := make(map[string]bool, len(owned))
	for _, itemID := range owned {
		haveItem[itemID] = true
	}
	added := 0
	for _, itemID := range itemIDs {
		if itemID == "" || haveItem[itemID] {
			continue
		}
		norm[outfitInstanceID(itemID)] = itemID
		haveItem[itemID] = true
		added++
	}
	if added == 0 {
		return login, 0, nil
	}
	blocks, err = setLoginModule(blocks, idx, outfitsModuleNumber, buildOutfitsModule(norm, now))
	if err != nil {
		return login, 0, err
	}
	return rebuildBlk2(top, blocks), added, nil
}

// SyncOutfitsFromInventory 启动迁移：背包里已有（count>0）的 Outfit 类物品补齐到 Outfits 模块实例，
// 让外观拥有态与背包库存一致。幂等，返回新增条数。
func (s *Server) SyncOutfitsFromInventory(now uint64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv, err := Inventory(s.loginBody)
	if err != nil {
		return 0, err
	}
	var ids []string
	for _, it := range inv {
		if it.Type == "Outfit" && it.Count > 0 {
			ids = append(ids, it.ID)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	updated, added, err := ensureOutfitInstances(s.loginBody, ids, now)
	if err != nil || added == 0 {
		return 0, err
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return 0, err
	}
	return added, nil
}

// FixOutfitsModule 启动迁移：把旧布局（map 条目直接挂在 replace 字段下）或旧内容
// （key=outfit_<id>、ExpireAt=0）的 Outfits 模块重写为客户端能判拥有的格式：
// Replace{1: data map}，key=itemID 本身，ExpireAt=-1。幂等，返回重写的模块条数（0/1）。
func (s *Server) FixOutfitsModule(now uint64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return 0, err
	}
	idx, _, payload, err := loginModule(blocks, outfitsModuleNumber)
	if err != nil {
		return 0, err
	}
	owned := OwnedOutfits(payload)
	if len(owned) == 0 {
		return 0, nil
	}
	if outfitsModuleHasReplaceWrapper(payload) && outfitsModuleNormalized(payload) {
		return 0, nil
	}
	norm := make(map[string]string, len(owned))
	for _, itemID := range owned {
		if itemID != "" {
			norm[outfitInstanceID(itemID)] = itemID
		}
	}
	blocks, err = setLoginModule(blocks, idx, outfitsModuleNumber, buildOutfitsModule(norm, now))
	if err != nil {
		return 0, err
	}
	if err := s.writeLoginStateLocked(rebuildBlk2(top, blocks)); err != nil {
		return 0, err
	}
	return len(norm), nil
}

// outfitInstancesInInventory 列出背包里可拥有的 Outfit 物品 id（count>0）。
func outfitInstancesInInventory(login []byte) []string {
	inv, err := Inventory(login)
	if err != nil {
		return nil
	}
	var ids []string
	for _, it := range inv {
		if it.Type == "Outfit" && it.Count > 0 {
			ids = append(ids, it.ID)
		}
	}
	return ids
}
