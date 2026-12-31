package offline

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 批量出售（POST /player/exchanges）。
//
// 客户端 RestContext.SellItems(ValueTuple<IItemInfo,IItemInfo>[]) 组装：
//
//	ItemExchangeRequests { #1 repeated ItemExchangeRequest }
//	ItemExchangeRequest  { #1 Id, #2 ItemRequest Source, #3 ItemRequest Exchange }
//	ItemRequest          { #1 ItemId, #2 Type, #3 Quantity, #4 InstanceId }
//
// 神器/装备为唯一实例，分别存于登录模块 7/8 的 repeated #1 {#1 uid, #2 ItemInstance}。
// 客户端按自己的出售规则给出 Exchange（金币）数量；离线端校验 Source/Exchange 形态、
// 实例归属与整批去重后，原子删除实例并按 Exchange 数量累加金币，返回 PlayerUniversalResponse 增量。

type itemExchangeRequest struct {
	id       string
	source   exchangeItem
	exchange exchangeItem
}

func parseItemExchangeRequests(body []byte) ([]itemExchangeRequest, error) {
	fs, err := pbwire.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("player exchanges: invalid body: %w", err)
	}
	var out []itemExchangeRequest
	for _, f := range fs {
		if f.Num != 1 || f.Wire != 2 || len(f.Data) == 0 {
			return nil, errors.New("player exchanges: unexpected top-level field")
		}
		inner, err := pbwire.Decode(f.Data)
		if err != nil {
			return nil, fmt.Errorf("player exchanges: invalid item exchange: %w", err)
		}
		var req itemExchangeRequest
		var seen [4]bool
		for _, x := range inner {
			if x.Num < 1 || x.Num > 3 || x.Wire != 2 || seen[x.Num] {
				return nil, errors.New("player exchanges: malformed item exchange")
			}
			seen[x.Num] = true
			switch x.Num {
			case 1:
				req.id = string(x.Data)
			case 2:
				if req.source, err = parseExchangeItem(x.Data); err != nil {
					return nil, fmt.Errorf("player exchanges: invalid source: %w", err)
				}
			case 3:
				if req.exchange, err = parseExchangeItem(x.Data); err != nil {
					return nil, fmt.Errorf("player exchanges: invalid exchange: %w", err)
				}
			}
		}
		if req.id == "" || req.source.id == "" || req.exchange.id == "" || req.source.qty == 0 || req.exchange.qty == 0 {
			return nil, errors.New("player exchanges: incomplete item exchange")
		}
		out = append(out, req)
	}
	if len(out) == 0 {
		return nil, errors.New("player exchanges: empty request list")
	}
	return out, nil
}

func (s *Server) stagePlayerExchanges(tx *itemGrant, _ string, body []byte) (int, error) {
	reqs, err := parseItemExchangeRequests(body)
	if err != nil {
		return http.StatusBadRequest, err
	}
	s.log.Info("player exchanges request", "len", len(body), "hex", hex.EncodeToString(body))

	moduleCache := map[int][]byte{}
	loadModule := func(mod int) ([]byte, error) {
		if data, ok := moduleCache[mod]; ok {
			return data, nil
		}
		var module []byte
		if staged, ok := tx.modules[mod]; ok && len(staged) > 0 {
			module = append([]byte(nil), staged...)
		} else {
			module = append([]byte(nil), gachaBytes(loginModuleBlock(tx.login, mod), mod)...)
		}
		if len(module) == 0 {
			return nil, fmt.Errorf("player exchanges: login module %d missing", mod)
		}
		moduleCache[mod] = module
		return module, nil
	}

	seenUID := map[string]bool{}
	removedByMod := map[int]map[string]bool{}
	var totalGold uint64
	for _, req := range reqs {
		if req.source.qty != 1 {
			return http.StatusBadRequest, fmt.Errorf("player exchanges: source quantity must be 1, got %d", req.source.qty)
		}
		var kind string
		var mod int
		switch {
		case strings.EqualFold(req.source.typ, "Artifact"):
			kind, mod = "Artifact", 7
		case strings.EqualFold(req.source.typ, "Equipment"):
			kind, mod = "Equipment", 8
		default:
			return http.StatusBadRequest, fmt.Errorf("player exchanges: unsupported source type %q", req.source.typ)
		}
		uid := req.source.uid
		if uid == "" {
			uid = req.source.id
		}
		if uid == "" {
			return http.StatusBadRequest, errors.New("player exchanges: source instance id missing")
		}
		if seenUID[uid] {
			return http.StatusBadRequest, fmt.Errorf("player exchanges: duplicate source instance %q", uid)
		}
		module, err := loadModule(mod)
		if err != nil {
			return http.StatusInternalServerError, err
		}
		_, state, ok := lookupSuitEntry(module, uid)
		if !ok {
			return http.StatusNotFound, fmt.Errorf("player exchanges: source instance %q not found", uid)
		}
		if gotKind := protoStringField(state, 4); gotKind != kind {
			return http.StatusConflict, fmt.Errorf("player exchanges: instance %q is %q, want %q", uid, gotKind, kind)
		}
		if itemID := protoStringField(state, 2); req.source.id != "" && req.source.id != uid && req.source.id != itemID {
			return http.StatusConflict, fmt.Errorf("player exchanges: instance %q item id mismatch (%q != %q)", uid, req.source.id, itemID)
		}

		if !strings.EqualFold(req.exchange.id, "gold") {
			return http.StatusBadRequest, fmt.Errorf("player exchanges: unsupported exchange item %q", req.exchange.id)
		}
		if t := req.exchange.typ; t != "" && !strings.EqualFold(t, "Gold") && !strings.EqualFold(t, "Currency") {
			return http.StatusBadRequest, fmt.Errorf("player exchanges: unsupported exchange type %q", t)
		}
		if req.exchange.qty > math.MaxInt64 || totalGold > math.MaxInt64-req.exchange.qty {
			return http.StatusBadRequest, errors.New("player exchanges: gold quantity overflow")
		}

		totalGold += req.exchange.qty
		seenUID[uid] = true
		if removedByMod[mod] == nil {
			removedByMod[mod] = map[string]bool{}
		}
		removedByMod[mod][uid] = true
	}

	for mod, set := range removedByMod {
		module, err := loadModule(mod)
		if err != nil {
			return http.StatusInternalServerError, err
		}
		fields, err := pbwire.Decode(module)
		if err != nil {
			return http.StatusInternalServerError, fmt.Errorf("player exchanges: decode module %d: %w", mod, err)
		}
		out := make([]pbwire.Field, 0, len(fields))
		removed := 0
		for _, f := range fields {
			if f.Num == 1 && f.Wire == 2 && set[protoStringField(f.Data, 1)] {
				removed++
				continue
			}
			out = append(out, f)
		}
		if removed != len(set) {
			return http.StatusConflict, fmt.Errorf("player exchanges: removed %d of %d instances from module %d", removed, len(set), mod)
		}
		tx.modules[mod] = encodeFields(out)
	}
	if totalGold == 0 {
		return http.StatusBadRequest, errors.New("player exchanges: zero gold total")
	}
	if err := tx.changeStack("gold", "Gold", int64(totalGold)); err != nil {
		return http.StatusConflict, fmt.Errorf("player exchanges: grant gold: %w", err)
	}
	s.log.Info("player exchanges staged", "count", len(reqs), "total_gold", totalGold)
	return http.StatusOK, nil
}
