package offline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 玩家货币兑换（POST /player/exchange）。
//
// 请求体抓包（22:41:47，60B）= Pinkcore.Heros.Rest.ItemExchangeRequest：
//
//	#1 string exchange_id   （= "Exchange"，ItemExchange 表的 Id）
//	#2 ItemRequest source   （支付项：{1:"diamond",2:"Diamond",3:2,4:"diamond"}）
//	#3 ItemRequest exchange （换得项：{1:"gem",2:"Gem",3:120,4:"gem"}）
//
// 返回值沿用 PlayerUniversalResponse 增量形态（与 /shop/buy 一致）：
// `#1→#4 GainItemEvent`（换得物品）+ `#2` 背包模块 + （可选）`#2{6}` 卡池可负担刷新 + `#4 rev` + `#5 1`。

// exchangeItem 是 ItemRequest{1 itemId, 2 type, 3 quantity, 4 instanceId} 的解析结果。
type exchangeItem struct {
	id, typ string
	qty     uint64
	uid     string
}

func parseExchangeItem(raw []byte) (exchangeItem, error) {
	fs, err := pbwire.Decode(raw)
	if err != nil {
		return exchangeItem{}, err
	}
	var it exchangeItem
	for _, f := range fs {
		switch f.Num {
		case 1:
			it.id = string(f.Data)
		case 2:
			it.typ = string(f.Data)
		case 3:
			it.qty = f.Var
		case 4:
			it.uid = string(f.Data)
		}
	}
	return it, nil
}

// parsePlayerExchangeRequest 解析 ItemExchangeRequest{id, source(支付), exchange(换得)}。
func parsePlayerExchangeRequest(body []byte) (string, exchangeItem, exchangeItem, error) {
	fs, err := pbwire.Decode(body)
	if err != nil {
		return "", exchangeItem{}, exchangeItem{}, err
	}
	var exchangeID string
	var pay, get exchangeItem
	for _, f := range fs {
		switch {
		case f.Num == 1 && f.Wire == 2:
			exchangeID = string(f.Data)
		case f.Num == 2 && f.Wire == 2:
			if pay, err = parseExchangeItem(f.Data); err != nil {
				return "", exchangeItem{}, exchangeItem{}, err
			}
		case f.Num == 3 && f.Wire == 2:
			if get, err = parseExchangeItem(f.Data); err != nil {
				return "", exchangeItem{}, exchangeItem{}, err
			}
		}
	}
	if exchangeID == "" || pay.id == "" || get.id == "" || pay.qty == 0 || get.qty == 0 {
		return "", exchangeItem{}, exchangeItem{}, errors.New("player exchange: malformed request")
	}
	if pay.qty > 1<<32 || get.qty > 1<<32 {
		return "", exchangeItem{}, exchangeItem{}, errors.New("player exchange: quantity out of range")
	}
	return exchangeID, pay, get, nil
}

// matchExchangeRuleLocked 在指定 ExchangeID 的规则里找「支付 pay 换得 get」且数量按比例吻合的一行。
//
// ItemExchange 表按「SrcID×SrcQty 以 DstID×DstQty 计价」记（见 exchangeCost：换 SrcID 需付 DstID），
// 同一对物品在表里可能以任一方向出现（如 Exchange 行是 Src=diamond×1 / Dst=gem×60），
// 所以两个方向都匹配：
//
//	方向 1：规则 Src=get、Dst=pay → pay.qty×SrcQty == get.qty×DstQty
//	方向 2：规则 Src=pay、Dst=get → pay.qty×DstQty == get.qty×SrcQty
func (s *Server) matchExchangeRuleLocked(exchangeID string, pay, get exchangeItem) (ExchangeRow, bool) {
	for _, r := range s.exchangeRules(exchangeID) {
		if r.SrcQty == 0 || r.DstQty == 0 {
			continue
		}
		if r.DstID == pay.id && (r.SrcID == get.id || (r.SrcID == "*" && (r.SrcType == "" || r.SrcType == get.typ))) {
			if pay.qty*r.SrcQty == get.qty*r.DstQty {
				return r, true
			}
		}
		if r.SrcID == pay.id && r.DstID == get.id {
			if pay.qty*r.DstQty == get.qty*r.SrcQty {
				return r, true
			}
		}
	}
	return ExchangeRow{}, false
}

// commitPlayerExchangeLocked 执行兑换并返回增量响应（调用方已持锁）。
func (s *Server) commitPlayerExchangeLocked(body []byte, _ uint64) ([]byte, int, error) {
	exchangeID, pay, get, err := parsePlayerExchangeRequest(body)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	rule, ok := s.matchExchangeRuleLocked(exchangeID, pay, get)
	if !ok {
		return nil, http.StatusBadRequest, fmt.Errorf("player exchange: no rule for %s: %s x%d -> %s x%d",
			exchangeID, pay.id, pay.qty, get.id, get.qty)
	}
	payType, getType := pay.typ, get.typ
	if payType == "" {
		payType = rule.DstType
	}
	if getType == "" {
		getType = rule.SrcType
	}

	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	if have[pay.id] < pay.qty {
		return nil, http.StatusConflict, fmt.Errorf("player exchange: insufficient %s (%d < %d)", pay.id, have[pay.id], pay.qty)
	}

	login := s.loginBody
	if login, _, err = GiveItem(login, pay.id, payType, -int64(pay.qty)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if login, _, err = GiveItem(login, get.id, getType, int64(get.qty)); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var gachaBefore []byte
	if gi, _, _, gerr := loginModule(blocks, 6); gerr == nil && gi >= 0 {
		gachaBefore = append([]byte(nil), mustModule(blocks, gi, 6)...)
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
	}
	if _, b2, serr := splitBlk2(updated); serr == nil {
		blocks = b2
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("player exchange: inventory module missing")
	}
	gachaChanged := false
	if len(gachaBefore) > 0 {
		if gi, _, _, gerr := loginModule(blocks, 6); gerr == nil && gi >= 0 {
			gachaChanged = !bytes.Equal(gachaBefore, mustModule(blocks, gi, 6))
		}
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	group := pbwire.AppendBytes(nil, 1, gachaRewardRecordCount(get.id, getType, get.qty, nil))
	delta := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	if gachaChanged {
		delta = appendModuleDelta(delta, blocks, 6)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handlePlayerExchange 处理 POST /player/exchange（神之玉→梦之晶 等 ItemExchange 兑换）。
func (s *Server) handlePlayerExchange(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitPlayerExchangeLocked(reqBody, uint64(time.Now().Unix()))
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("player exchange rejected", "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	exchangeID, pay, get, _ := parsePlayerExchangeRequest(reqBody)
	s.log.Info("player exchange settled", "exchange", exchangeID, "pay", pay.id, "pay_qty", pay.qty,
		"get", get.id, "get_qty", get.qty, "resp_bytes", len(delta))
	writeProto(w, delta)
}
