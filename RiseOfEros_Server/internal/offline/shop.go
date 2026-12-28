package offline

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// shopItem 是商店消息里的物品三元组 {1:id, 2:kind, 3:count}。
type shopItem struct {
	ID    string
	Kind  string
	Count uint64
}

// shopCommodity 是 GET /player/partial?proj=shops 某页内的一条商品：
// {1:Id, 2:Cost, 3:CostCopy, 6:Reward, 7:Content(重复), 8, 9, 10, 11:MetaJSON, 12, 13:CheckString}。
// Reward 是主商品：普通商品即发放物（#7 为其副本）；礼包类商品 #6.Kind=="ProductNode"
// （礼包壳，如 Vip_Reward17 / Vip_PPack17），真正发放的是 #7 内容列表（金币、药水、徽章等）。
type shopCommodity struct {
	ID      string
	Cost    shopItem
	Reward  shopItem
	Rewards []shopItem
	Check   string
}

// grantItems 返回该商品实际发放的物品列表。
func (c shopCommodity) grantItems() []shopItem {
	if c.Reward.Kind == "ProductNode" && len(c.Rewards) > 0 {
		return c.Rewards
	}
	if c.Reward.ID != "" {
		return []shopItem{c.Reward}
	}
	return c.Rewards
}

func parseShopItemMsg(b []byte) shopItem {
	it := shopItem{ID: protoStringField(b, 1), Kind: protoStringField(b, 2), Count: 1}
	for _, f := range mustFields(b) {
		if f.Num == 3 && f.Wire == 0 {
			it.Count = f.Var
		}
	}
	return it
}

// findShopPageBody 在 /player/partial?proj=shops 响应里递归找 pageId 对应的页消息。
// 页消息形态：外层 {#1: pageId, #2: body}；body 本身 {#1: pageId, #2: 时长, #3: ShopEvent, #4: 商品×N, #5}。
// 返回 body（含 repeated #4 的那层）。
func findShopPageBody(raw []byte, pageID string) []byte {
	if pageID == "" || len(raw) == 0 {
		return nil
	}
	return findShopPageBodyDepth(raw, pageID, 0)
}

func findShopPageBodyDepth(raw []byte, pageID string, depth int) []byte {
	if depth > 16 || len(raw) < 2 {
		return nil
	}
	fs, err := pbwire.Decode(raw)
	if err != nil {
		return nil
	}
	var id string
	has4 := false
	for _, f := range fs {
		if f.Num == 1 && f.Wire == 2 && id == "" {
			id = string(f.Data)
		}
		if f.Num == 4 && f.Wire == 2 {
			has4 = true
		}
	}
	if id == pageID && has4 {
		return raw
	}
	for _, f := range fs {
		if f.Wire != 2 || len(f.Data) < 2 {
			continue
		}
		if b := findShopPageBodyDepth(f.Data, pageID, depth+1); b != nil {
			return b
		}
	}
	return nil
}

// parseShopCommodities 解出页 body 里的 repeated #4 商品。
func parseShopCommodities(pageBody []byte) []shopCommodity {
	fs, err := pbwire.Decode(pageBody)
	if err != nil {
		return nil
	}
	var out []shopCommodity
	for _, f := range fs {
		if f.Num != 4 || f.Wire != 2 {
			continue
		}
		cf, err := pbwire.Decode(f.Data)
		if err != nil {
			continue
		}
		c := shopCommodity{}
		for _, g := range cf {
			switch {
			case g.Num == 1 && g.Wire == 2:
				c.ID = string(g.Data)
			case g.Num == 2 && g.Wire == 2 && c.Cost.ID == "":
				c.Cost = parseShopItemMsg(g.Data)
			case g.Num == 6 && g.Wire == 2 && c.Reward.ID == "":
				c.Reward = parseShopItemMsg(g.Data)
			case g.Num == 7 && g.Wire == 2:
				c.Rewards = append(c.Rewards, parseShopItemMsg(g.Data))
			case g.Num == 13 && g.Wire == 2:
				c.Check = string(g.Data)
			}
		}
		if c.ID != "" {
			out = append(out, c)
		}
	}
	return out
}

// findShopCommodityRaw 返回页 body 里 commodityId 对应的 Commodity 原始消息（repeated #4）。
func findShopCommodityRaw(pageBody []byte, commodityID string) []byte {
	for _, f := range mustFields(pageBody) {
		if f.Num != 4 || f.Wire != 2 {
			continue
		}
		if protoStringField(f.Data, 1) == commodityID {
			return f.Data
		}
	}
	return nil
}

// parseShopBuyRequest 解 POST /shop/buy：{1: shopId, 2: pageId, 3: commodityId, 4: check, 5: count}。
func parseShopBuyRequest(body []byte) (shopID, pageID, commodityID, check string, count uint64) {
	for _, f := range mustFields(body) {
		switch {
		case f.Num == 1 && f.Wire == 2:
			shopID = string(f.Data)
		case f.Num == 2 && f.Wire == 2:
			pageID = string(f.Data)
		case f.Num == 3 && f.Wire == 2:
			commodityID = string(f.Data)
		case f.Num == 4 && f.Wire == 2:
			check = string(f.Data)
		case f.Num == 5 && f.Wire == 0:
			count = f.Var
		}
	}
	return
}

// commitShopBuyLocked 处理商店购买（凭证兑换箱等）：扣 Cost、发 Reward。
// BattleSuit 奖励造实例写进模块 5（套装模块），其余走背包；响应 delta 形态与抽卡奖励一致
// （PlayerUniversalResponse.Event.GainItemEvent 字段 4 + 背包 + 套装 + 修订号）。
func (s *Server) commitShopBuyLocked(reqBody []byte, now uint64) ([]byte, int, error) {
	_, pageID, commodityID, check, count := parseShopBuyRequest(reqBody)
	if pageID == "" || commodityID == "" {
		return nil, http.StatusBadRequest, errors.New("shop buy: missing pageId or commodityId")
	}
	if count == 0 {
		count = 1
	}
	pageBody := findShopPageBody(s.partialShopsBody, pageID)
	if pageBody == nil {
		return nil, http.StatusNotImplemented, fmt.Errorf("shop page %q not configured", pageID)
	}
	var com *shopCommodity
	for _, c := range parseShopCommodities(pageBody) {
		if c.ID == commodityID {
			cc := c
			com = &cc
			break
		}
	}
	if com == nil {
		return nil, http.StatusBadRequest, fmt.Errorf("commodity %q not in %s", commodityID, pageID)
	}
	if check != "" && com.Check != "" && check != com.Check {
		return nil, http.StatusBadRequest, errors.New("shop buy: check string mismatch")
	}
	// VIP 限定商品：服务端同样校验档案 VIP 等级（与 shops 投影里重算的 criteriaFulfill 一致）。
	if raw := findShopCommodityRaw(pageBody, commodityID); raw != nil {
		if lvl, limited := shopVipLimitedLevel(raw); limited {
			if vip := s.currentVipLevelLocked(); vip < lvl {
				return nil, http.StatusConflict, fmt.Errorf("vip level too low (%d < %d)", vip, lvl)
			}
		}
	}
	rewards := com.grantItems()
	if com.Cost.ID == "" || len(rewards) == 0 {
		return nil, http.StatusBadRequest, errors.New("shop buy: commodity has no cost or reward")
	}

	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	need := com.Cost.Count * count
	if need == 0 {
		need = count
	}
	if have[com.Cost.ID] < need {
		return nil, http.StatusConflict, fmt.Errorf("not enough %s (%d < %d)", com.Cost.ID, have[com.Cost.ID], need)
	}
	login, _, err := GiveItem(s.loginBody, com.Cost.ID, com.Cost.Kind, -int64(need))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}

	_, baseBlocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_, _, suitModule, err := loginModule(baseBlocks, 5)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	owned := map[string]bool{}
	suitStates := ownedSuitStates(suitModule)
	for _, e := range gachaEntriesOf(suitModule) {
		uid := protoStringField(e.Data, 1)
		if uid != "" {
			owned[uid] = true
		}
		if inner := gachaBytes(e.Data, 2); inner != nil {
			if id := protoStringField(inner, 2); id != "" {
				owned[id] = true
			}
		}
	}

	var records [][]byte
	var suitAdd []byte
	var outfitIDs []string
	for _, rw := range rewards {
		if rw.Kind == "Outfit" && rw.ID != "" {
			outfitIDs = append(outfitIDs, rw.ID)
		}
		if rw.Kind == "BattleSuit" {
			n := rw.Count * count
			if n == 0 {
				n = count
			}
			for i := uint64(0); i < n; i++ {
				id := rw.ID
				if st, dup := suitStates[id]; dup {
					// 重复角色：自动折算为铭印进背包。
					itemID, qty, err := s.duplicateSuitInscription(id, st, suitEnergyPerDup)
					if err != nil {
						return nil, http.StatusServiceUnavailable, err
					}
					if login, _, err = GiveItem(login, itemID, suitEnergyKind, int64(qty)); err != nil {
						return nil, http.StatusInternalServerError, err
					}
					have[itemID] += qty
					records = append(records, gachaRewardRecordCount(itemID, suitEnergyKind, qty, nil))
					continue
				}
				level := s.rewardLevel(id, "BattleSuit")
				if level < 0 {
					level = 0
				}
				r := gachaReward{id: id, kind: "BattleSuit", count: 1}
				ownedState, popup, err := makeGachaInstance(s.gachaPlay2Body, r, id, strconv.Itoa(level), now)
				if err != nil {
					return nil, http.StatusServiceUnavailable, err
				}
				suitAdd = pbwire.AppendBytes(suitAdd, 1, gachaEntry(id, ownedState))
				owned[id] = true
				suitStates[id] = ownedState
				records = append(records, gachaRewardRecord(id, "BattleSuit", popup))
			}
			continue
		}
		if rw.ID == "" || rw.Kind == "" {
			return nil, http.StatusBadRequest, fmt.Errorf("shop buy: commodity %q has malformed reward", commodityID)
		}
		rewardCount := rw.Count * count
		if rewardCount == 0 {
			rewardCount = count
		}
		if login, _, err = GiveItem(login, rw.ID, rw.Kind, int64(rewardCount)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		have[rw.ID] += rewardCount
		records = append(records, gachaRewardRecordCount(rw.ID, rw.Kind, rewardCount, nil))
	}

	// 外观（Outfit）：客户端的拥有判定读 Outfits 模块（模块 50）的实例表，不读背包，需同步补实例。
	outfitsAdded := 0
	if len(outfitIDs) > 0 {
		var oerr error
		login, outfitsAdded, oerr = ensureOutfitInstances(login, outfitIDs, now)
		if oerr != nil {
			return nil, http.StatusInternalServerError, oerr
		}
	}

	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	suitIdx := -1
	if len(suitAdd) > 0 {
		if suitIdx, _, _, _ = loginModule(blocks, 5); suitIdx < 0 {
			return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
		}
		if blocks, err = setLoginModule(blocks, suitIdx, 5, append(append([]byte(nil), mustModule(blocks, suitIdx, 5)...), suitAdd...)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	updated := rebuildBlk2(top, blocks)
	if len(suitAdd) > 0 {
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	erosChanged := false
	if synced, b2, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated = synced
		blocks = b2
		erosChanged = true
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	group := []byte(nil)
	for _, rec := range records {
		group = pbwire.AppendBytes(group, 1, rec)
	}
	delta := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	if len(suitAdd) > 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 5, mustModule(blocks, suitIdx, 5)))
	}
	if outfitsAdded > 0 {
		delta = appendModuleDelta(delta, blocks, outfitsModuleNumber)
	}
	if erosChanged {
		delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleShopBuy 处理商店购买：POST /shop/buy（凭证兑换箱 / 自选 SSR 箱走这里）。
func (s *Server) handleShopBuy(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitShopBuyLocked(reqBody, uint64(time.Now().Unix()))
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("shop buy rejected", "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	_, pageID, commodityID, _, count := parseShopBuyRequest(reqBody)
	s.log.Info("shop buy", "page", pageID, "commodity", commodityID, "count", count, "resp_bytes", len(delta))
	writeProto(w, delta)
}
