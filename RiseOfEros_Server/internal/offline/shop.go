package offline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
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

func isVoucherKind(kind string) bool {
	return kind == "Voucher" || kind == "VoucherBattleSuit"
}

func shopContainsPage(raw []byte, shopID, pageID string) bool {
	return shopContainsPageDepth(raw, shopID, pageID, 0)
}

func shopContainsPageDepth(raw []byte, shopID, pageID string, depth int) bool {
	if depth > 10 || len(raw) < 2 {
		return false
	}
	fields, err := pbwire.Decode(raw)
	if err != nil {
		return false
	}
	isShop := protoStringField(raw, 1) == shopID
	for _, f := range fields {
		if f.Wire != 2 {
			continue
		}
		if isShop && f.Num == 2 && protoStringField(f.Data, 1) == pageID {
			body := gachaBytes(f.Data, 2)
			if protoStringField(body, 1) == pageID && len(parseShopCommodities(body)) > 0 {
				return true
			}
		}
		// Commodity payloads need not be traversed to find a shop.
		if bytes.Contains(f.Data, []byte(shopID)) && shopContainsPageDepth(f.Data, shopID, pageID, depth+1) {
			return true
		}
	}
	return false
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
// 与礼包兑换共用发放事务，实例与堆叠物品各写对应模块。
func (s *Server) commitShopBuyLocked(reqBody []byte, now uint64) ([]byte, int, error) {
	return s.commitShopBuyWithNonceLocked(reqBody, now, 0)
}

func (s *Server) commitShopBuyWithNonceLocked(reqBody []byte, now, nonce uint64) ([]byte, int, error) {
	if max(s.rev, nonce) >= math.MaxInt32 {
		return nil, http.StatusConflict, errors.New("shop revision exhausted")
	}
	if _, err := pbwire.Decode(reqBody); err != nil {
		return nil, http.StatusBadRequest, errors.New("invalid shop buy request")
	}
	shopID, pageID, commodityID, check, count := parseShopBuyRequest(reqBody)
	if pageID == "" || commodityID == "" {
		return nil, http.StatusBadRequest, errors.New("shop buy: missing pageId or commodityId")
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
	if !s.validPackBuy(shopID, pageID, check, count, *com) {
		return nil, http.StatusBadRequest, errors.New("invalid local pack purchase")
	}
	if count == 0 {
		count = 1
	}
	if com.Cost.Kind == "Ecoin" || com.Cost.ID == "ecoin" {
		return nil, http.StatusNotImplemented, errors.New("shop buy: ECoin product requires an order")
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
	growthFund, growthFundPaid, growthErr := growthFundPurchaseState(s.loginBody, commodityID)
	if growthErr != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("shop buy: %w", growthErr)
	}
	if growthFund {
		if growthFundPaid {
			return nil, http.StatusConflict, errGrowthFundAlreadyPaid
		}
		if count > 1 {
			return nil, http.StatusBadRequest, errors.New("shop buy: growth fund count must be 1")
		}
	}
	monthlyCardKey, isMonthlyCard := monthlyCardKeyForCommodity(s.loginBody, commodityID)
	if com.Cost.ID == "" || (len(rewards) == 0 && !growthFund) {
		return nil, http.StatusBadRequest, errors.New("shop buy: commodity has no cost or reward")
	}

	if isVoucherKind(com.Cost.Kind) {
		if shopID != "Shop_Voucher" || !shopContainsPage(s.partialShopsBody, shopID, pageID) || (com.Check != "" && check != com.Check) {
			return nil, http.StatusBadRequest, errors.New("shop buy: invalid voucher shop, page or check")
		}
	}
	unitCost := max(com.Cost.Count, 1)
	if count > math.MaxInt64/unitCost {
		return nil, http.StatusBadRequest, errors.New("shop buy: cost quantity out of range")
	}
	need := unitCost * count
	for _, rw := range rewards {
		if count > math.MaxInt64/max(rw.Count, 1) {
			return nil, http.StatusBadRequest, errors.New("shop buy: reward quantity out of range")
		}
		qty := count * max(rw.Count, 1)
		if (isInstanceKind(rw.Kind) || (rw.Kind == "GiftBox" && s.giftboxes[rw.ID].shopAuto)) && qty > maxBoxCount {
			return nil, http.StatusBadRequest, errors.New("shop buy: too many rewards")
		}
	}
	txn, err := newItemGrant(s, s.loginBody, now)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if !txn.canSpend(com.Cost.ID, com.Cost.Kind, need) {
		return nil, http.StatusConflict, fmt.Errorf("not enough %s", com.Cost.ID)
	}
	if err := txn.changeStack(com.Cost.ID, com.Cost.Kind, -int64(need)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for _, rw := range rewards {
		if rw.Kind == "PassExp" {
			if shopID != "Shop_Pass" || pageID != passPage026 || commodityID != passExpProduct026 || rw.ID != passExp026 || rw.Count != 500 || com.Cost.ID != "gem" {
				return nil, http.StatusNotImplemented, errors.New("shop buy: unsupported pass experience product")
			}
			txn.login, err = addPassExperience(txn.login, rw.Count*count)
			if errors.Is(err, errPassLimit) || errors.Is(err, errPassUnavailable) {
				return nil, http.StatusConflict, err
			}
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
			continue
		}
		rw.Count = max(rw.Count, 1) * count
		items := []shopItem{rw}
		if box := s.giftboxes[rw.ID]; rw.Kind == "GiftBox" && box.shopAuto {
			items = box.expand(rw.Count)
		}
		for _, it := range items {
			if err := txn.grant(it); err != nil {
				return nil, http.StatusInternalServerError, err
			}
		}
	}
	if growthFund {
		activated, err := activateGrowthFundInLogin(txn.login, commodityID)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errGrowthFundAlreadyPaid) {
				status = http.StatusConflict
			} else if errors.Is(err, errGrowthFundNotFound) || errors.Is(err, errGrowthFundMalformed) || errors.Is(err, errGrowthFundNoRewards) {
				status = http.StatusBadRequest
			}
			return nil, status, err
		}
		if err := applyGrantLoginModule(txn, growthFundModule, activated); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	if isMonthlyCard {
		activated, key, err := activateMonthlyCardInLogin(txn.login, monthlyCardKey, now, count)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errMonthlyCardNotFound) || errors.Is(err, errMonthlyCardInactive) || errors.Is(err, errMonthlyCardDuplicate) {
				status = http.StatusBadRequest
			} else if errors.Is(err, errMonthlyCardMaxDuration) {
				status = http.StatusConflict
			}
			return nil, status, err
		}
		activated, _, err = addMonthlyCardDayMail(activated, key, now)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if err := applyGrantLoginModule(txn, 17, activated); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if err := applyGrantLoginModule(txn, 10, activated); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	return txn.commit(nonce)
}

// applyGrantLoginModule adopts updated login and stages one module for commit.
func applyGrantLoginModule(tx *itemGrant, mod int, updated []byte) error {
	_, blocks, err := splitBlk2(updated)
	if err != nil {
		return err
	}
	_, _, module, err := loginModule(blocks, mod)
	if err != nil || len(module) == 0 {
		return fmt.Errorf("grant module %d unavailable", mod)
	}
	tx.login = updated
	tx.modules[mod] = append([]byte(nil), module...)
	return nil
}

// handleShopBuy 处理商店购买：POST /shop/buy（凭证兑换箱 / 自选 SSR 箱走这里）。
func (s *Server) handleShopBuy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	reqBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		http.Error(w, "invalid shop buy request", http.StatusBadRequest)
		return
	}
	nonce, err := purchaseNonce(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitShopBuyWithNonceLocked(reqBody, uint64(time.Now().Unix()), nonce)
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
