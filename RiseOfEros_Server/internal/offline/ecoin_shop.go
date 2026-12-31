package offline

import (
	"bytes"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 0.1.1：摒弃 ECoin 货币，所有 ECoin 售价商品统一改为梦之晶（gem）计价，
// 价格数字不变。平台直充页（Shop_IAP/Page_IAP）属于 IAP 商品，跳过不改。
//
// 商品消息形态（见 shop.go）：
//
//	#1 Id, #2 Cost, #3 CostCopy, #6 Reward, #7 Content...
//	#13 CheckString (`<RewardKind><RewardId><Count>-<CostKind><CostId><CostQty>-...`)
//	#15 价格数字
//
// 改价必须同时改 #2、#3（若有）与 #13 的 Cost 部分，否则客户端购买前的
// check 校验或本地价格显示会不一致。
const (
	ecoinID          = "ecoin"
	ecoinKind        = "Ecoin"
	ecoinReplaceID   = "gem"
	ecoinReplaceKind = "Gem"
)

// convertEcoinCommodity rewrites one commodity whose cost is ECoin into the
// same numeric price in gem (梦之晶). Other commodities are returned untouched.
func convertEcoinCommodity(raw []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(raw)
	if err != nil {
		return raw, false
	}
	costIdx := -1
	var cost shopItem
	for i, f := range fields {
		if f.Num == 2 && f.Wire == 2 {
			cost = parseShopItemMsg(f.Data)
			costIdx = i
			break
		}
	}
	if costIdx < 0 || (cost.Kind != ecoinKind && cost.ID != ecoinID) {
		return raw, false
	}
	qty := cost.Count
	if qty == 0 {
		qty = 1
	}
	newCost := itemMsg(ecoinReplaceID, ecoinReplaceKind, qty)
	changed := false
	out := make([]pbwire.Field, 0, len(fields))
	for _, f := range fields {
		switch {
		case f.Num == 14 || f.Num == 15:
			// 原 ECoin 商品的 #14 IAP 标记与 #15 平台价格只对 ECoin/平台支付有意义；
			// 保留它们会让客户端继续走 In-App 支付确认并读取 0 余额。
			changed = true
		case f.Num == 2 && f.Wire == 2:
			f.Data = newCost
			changed = true
			out = append(out, f)
		case f.Num == 3 && f.Wire == 2:
			f.Data = newCost
			changed = true
			out = append(out, f)
		case f.Num == 13 && f.Wire == 2:
			check := string(f.Data)
			updated := strings.ReplaceAll(check, "Ecoinecoin", "Gemgem")
			updated = strings.ReplaceAll(updated, "Ecoin"+ecoinID, ecoinReplaceKind+ecoinReplaceID)
			if strings.HasSuffix(updated, "-1") {
				updated = strings.TrimSuffix(updated, "-1") + "-0"
			}
			if updated != check {
				f.Data = []byte(updated)
				changed = true
			}
			out = append(out, f)
		default:
			out = append(out, f)
		}
	}
	if !changed {
		return raw, false
	}
	return encodeFields(out), true
}

// convertEcoinModule rewrites module 17 (shops) commodities. Platform top-up
// page Shop_IAP/Page_IAP is intentionally left untouched.
func convertEcoinModule(module []byte) []byte {
	out, _ := rewriteProjectionChildren(module, 1, func(entry []byte) ([]byte, bool) {
		shopID := protoStringField(entry, 1)
		if shopID == "" {
			return entry, false
		}
		return rewriteProjectionChildren(entry, 2, func(shop []byte) ([]byte, bool) {
			if protoStringField(shop, 1) != shopID {
				return shop, false
			}
			return rewriteProjectionChildren(shop, 2, func(page []byte) ([]byte, bool) {
				pageID := protoStringField(page, 1)
				if pageID == "" {
					return page, false
				}
				if shopID == "Shop_IAP" && pageID == "Page_IAP" {
					return page, false
				}
				body := gachaBytes(page, 2)
				if len(body) == 0 {
					return page, false
				}
				updatedBody, changed := rewriteProjectionChildren(body, 4, convertEcoinCommodity)
				if !changed {
					return page, false
				}
				pfs, err := pbwire.Decode(page)
				if err != nil {
					return page, false
				}
				for i := range pfs {
					if pfs[i].Num == 2 && pfs[i].Wire == 2 {
						pfs[i].Data = updatedBody
						break
					}
				}
				return encodeFields(pfs), true
			})
		})
	})
	return out
}

// convertEcoinShopSnapshot converts /player/partial?proj=shops snapshot
// (top #2 → block → module 17).
func convertEcoinShopSnapshot(raw []byte) []byte {
	out, _ := rewriteProjectionChildren(raw, 2, func(block []byte) ([]byte, bool) {
		return rewriteProjectionChildren(block, 17, func(mod []byte) ([]byte, bool) {
			converted := convertEcoinModule(mod)
			return converted, !bytes.Equal(converted, mod)
		})
	})
	return out
}

// convertEcoinLoginSnapshot converts /login snapshot module 17
// (top #2 → block container #2 → block → module 17).
func convertEcoinLoginSnapshot(login []byte) []byte {
	out, _ := rewriteProjectionChildren(login, 2, func(blk2 []byte) ([]byte, bool) {
		return rewriteProjectionChildren(blk2, 2, func(block []byte) ([]byte, bool) {
			return rewriteProjectionChildren(block, 17, func(mod []byte) ([]byte, bool) {
				converted := convertEcoinModule(mod)
				return converted, !bytes.Equal(converted, mod)
			})
		})
	})
	return out
}
