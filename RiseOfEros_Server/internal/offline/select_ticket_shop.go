package offline

import (
	"fmt"
	"math"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	selectTicketShopID    = "Shop_IAP"
	selectTicketPageID    = "Page_GachaTicket"
	selectTicketSKUPrefix = "Resource_Select_1_"
	selectTicketCostID    = "gem"
	selectTicketCostKind  = "Gem"
	selectTicketCostQty   = 180
	selectTicketItemKind  = "GachaTicket"
)

// selectTicketIDs 是 items.csv 中 kind=GachaTicket 且名称含「精选」的全部契约（羁绊契约(精选)）。
// 各精选/自选卡池使用各自的活动票，玩家原先无法在资源商店购买。
var selectTicketIDs = []string{
	"gacha_ticket_GachaEvent231",
	"gacha_ticket_GachaEvent235",
	"gacha_ticket_GachaEvent239",
	"gacha_ticket_GachaEvent243",
	"gacha_ticket_GachaEvent247",
	"gacha_ticket_GachaEvent251",
	"gacha_ticket_GachaEvent255",
	"gacha_ticket_GachaEvent263",
	"gacha_ticket_GachaEvent269",
	"gacha_ticket_GachaEvent275",
	"gacha_ticket_GachaEvent283",
	"gacha_ticket_GachaEvent289",
	"gacha_ticket_GachaEvent295",
	"gacha_ticket_GachaEvent301",
	"gacha_ticket_GachaEvent307",
	"gacha_ticket_GachaEvent313",
}

// appendSelectTicketsToModule 在模块 17（商店）Shop_IAP → Page_GachaTicket 页补上
// 全部「羁绊契约(精选)」商品，幂等；已存在的奖励不重复追加，页其它字段保持原样。
func appendSelectTicketsToModule(module []byte) ([]byte, bool) {
	return rewriteProjectionChildren(module, 1, func(entry []byte) ([]byte, bool) {
		if protoStringField(entry, 1) != selectTicketShopID {
			return entry, false
		}
		return rewriteProjectionChildren(entry, 2, func(shop []byte) ([]byte, bool) {
			if protoStringField(shop, 1) != selectTicketShopID {
				return shop, false
			}
			return rewriteProjectionChildren(shop, 2, func(page []byte) ([]byte, bool) {
				if protoStringField(page, 1) != selectTicketPageID {
					return page, false
				}
				body := gachaBytes(page, 2)
				if len(body) == 0 {
					return page, false
				}
				updatedBody, changed := appendSelectTicketsToPage(body)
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
}

// appendSelectTicketCommodities 处理 /player/partial?proj=shops 形态：top #2 → #17（模块）。
func appendSelectTicketCommodities(raw []byte) []byte {
	out, _ := rewriteProjectionChildren(raw, 2, func(block []byte) ([]byte, bool) {
		return rewriteProjectionChildren(block, 17, appendSelectTicketsToModule)
	})
	return out
}

// appendSelectTicketCommoditiesToLogin 处理 /login 快照形态：top #2 → #2（block）→ #17（模块）。
func appendSelectTicketCommoditiesToLogin(login []byte) []byte {
	out, _ := rewriteProjectionChildren(login, 2, func(blk2 []byte) ([]byte, bool) {
		return rewriteProjectionChildren(blk2, 2, func(block []byte) ([]byte, bool) {
			return rewriteProjectionChildren(block, 17, appendSelectTicketsToModule)
		})
	})
	return out
}

func appendSelectTicketsToPage(body []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return body, false
	}
	duration := gachaBytes(body, 2)
	if len(duration) == 0 {
		return body, false
	}
	seen := map[string]bool{}
	var maxOrder uint64
	for _, f := range fields {
		if f.Num != 4 || f.Wire != 2 {
			continue
		}
		if r := gachaBytes(f.Data, 6); len(r) > 0 {
			if id, _, _ := parseGachaItem(r); id != "" {
				seen[id] = true
			}
		}
		for _, sf := range mustFields(f.Data) {
			if sf.Num == 7 && sf.Wire == 2 {
				if id, _, _ := parseGachaItem(sf.Data); id != "" {
					seen[id] = true
				}
			} else if sf.Num == 12 && sf.Wire == 0 && sf.Var > maxOrder {
				maxOrder = sf.Var
			}
		}
	}
	order := maxOrder
	changed := false
	for _, ticketID := range selectTicketIDs {
		if seen[ticketID] {
			continue
		}
		order++
		commodity := encodeSelectTicketCommodity(ticketID, duration, order)
		fields = append(fields, pbwire.Field{Num: 4, Wire: 2, Data: commodity})
		seen[ticketID] = true
		changed = true
	}
	if !changed {
		return body, false
	}
	return encodeFields(fields), true
}

func encodeSelectTicketCommodity(ticketID string, duration []byte, order uint64) []byte {
	sku := selectTicketSKUPrefix + strings.TrimPrefix(ticketID, "gacha_ticket_")
	cost := itemMsg(selectTicketCostID, selectTicketCostKind, selectTicketCostQty)
	reward := itemMsg(ticketID, selectTicketItemKind, 1)
	out := pbwire.AppendBytes(nil, 1, []byte(sku))
	out = pbwire.AppendBytes(out, 2, cost)
	out = pbwire.AppendBytes(out, 3, cost)
	out = pbwire.AppendBytes(out, 5, duration)
	out = pbwire.AppendBytes(out, 6, reward)
	out = pbwire.AppendBytes(out, 7, reward)
	out = pbwire.AppendUvarint(out, 8, math.MaxUint64)
	out = pbwire.AppendUvarint(out, 9, math.MaxUint64)
	out = pbwire.AppendUvarint(out, 10, 1)
	out = pbwire.AppendBytes(out, 11, selectTicketCommodityMeta())
	out = pbwire.AppendUvarint(out, 12, order)
	check := fmt.Sprintf("%s%s%d-%s%s%d--1--1-0-0", selectTicketItemKind, ticketID, 1, selectTicketCostKind, selectTicketCostID, selectTicketCostQty)
	out = pbwire.AppendBytes(out, 13, []byte(check))
	return out
}

func selectTicketCommodityMeta() []byte {
	return voucherProjectionMeta("Commodity", struct {
		AccessoryPreviewId, AchieveConditionText                    string
		CommodityBackGroundImageFolder, CommodityBackGroundImageKey string
		CommodityDetail, CommodityDiscount, CommodityFirstTopUp     string
		CommodityIconImageFolder, CommodityIconImageKey             string
		CommodityImageUrl, CommodityName                            string
		CommodityTag                                                int
		CommodityUnlockTip, FamiliaShopLevel                        string
		HighlightContent, VipLimitedLevel                           string
	}{
		CommodityBackGroundImageFolder: "CommodityImage",
		CommodityBackGroundImageKey:    "UI_Shop_Goods_BG_02_RGBA",
		CommodityDetail:                "召唤用道具，可用于「精选」召唤池。",
		CommodityIconImageFolder:       "MetagameItemSprite",
		CommodityIconImageKey:          "UI_Item_Gacha_Ticket_Event_01",
		CommodityName:                  "羁绊契约(精选)",
	})
}
