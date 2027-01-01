package offline

import (
	"encoding/json"
	"fmt"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 往事回忆（EventRewind）解锁道具「回忆沙漏」的离线售卖商品。
// 原版 ItemProperties 里 eventrewindunlockkey 是 UnlockKey 类道具（来源标注 Store,Event），
// 但离线静态表/商店快照里没有任何在售商品会发放它；这里在资源商店（Shop_IAP）的
// Page_Gem（梦之晶）页追加一条用梦之晶（gem）购买的离线商品，购买后走通用
// /shop/buy 发放 UnlockKey 堆叠道具。
const (
	rewindKeyItemID      = "eventrewindunlockkey"
	rewindKeyItemKind    = "UnlockKey"
	rewindKeyName        = "回忆沙漏"
	rewindKeyCommodityID = "Resource_EventRewindKey_1"
	rewindKeyPageID      = "Page_Gem"
	rewindKeyPrice       = 100
	rewindKeyOrder       = 4
)

const rewindKeyMetaJSON = "{" +
	`"AccessoryPreviewId":"",` +
	`"AchieveConditionText":"",` +
	`"CommodityBackGroundImageFolder":"CommodityImage",` +
	`"CommodityBackGroundImageKey":"UI_Shop_Goods_BG_02_RGBA",` +
	`"CommodityDetail":"解锁「往事回忆」中一期回忆所需的关键道具。",` +
	`"CommodityDiscount":"",` +
	`"CommodityFirstTopUp":"",` +
	`"CommodityIconImageFolder":"MetagameItemSprite",` +
	`"CommodityIconImageKey":"UI_Item_Key_EventRewind",` +
	`"CommodityImageUrl":"",` +
	`"CommodityName":"` + rewindKeyName + `",` +
	`"CommodityTag":0,` +
	`"CommodityUnlockTip":"",` +
	`"FamiliaShopLevel":"",` +
	`"HighlightContent":"",` +
	`"VipLimitedLevel":""` +
	"}"

func rewindKeyCommodity() []byte {
	// 与 Page_Gem 原商品相同的上架时长（10800 → 2019697140）。
	duration := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, 10800), 2, 2019697140)
	cost := itemMsg("gem", "Gem", rewindKeyPrice)
	reward := itemMsg(rewindKeyItemID, rewindKeyItemKind, 1)
	c := pbwire.AppendBytes(nil, 1, []byte(rewindKeyCommodityID))
	c = pbwire.AppendBytes(c, 2, cost)
	c = pbwire.AppendBytes(c, 3, cost)
	c = pbwire.AppendBytes(c, 5, duration)
	c = pbwire.AppendBytes(c, 6, reward)
	c = pbwire.AppendBytes(c, 7, reward)
	c = pbwire.AppendUvarint(c, 8, 0xffffffffffffffff)
	c = pbwire.AppendUvarint(c, 9, 0xffffffffffffffff)
	c = pbwire.AppendUvarint(c, 10, 1)
	c = pbwire.AppendBytes(c, 11, voucherProjectionMeta("Commodity", json.RawMessage(rewindKeyMetaJSON)))
	c = pbwire.AppendUvarint(c, 12, rewindKeyOrder)
	check := fmt.Sprintf("%s%s%d-%s%s%d--1--1-0-0", "UnlockKey", rewindKeyItemID, 1, "Gem", "gem", rewindKeyPrice)
	return pbwire.AppendBytes(c, 13, []byte(check))
}

// appendEventRewindShopExtra 在每一份 Page_Gem 页体（含重复 #4 商品的那层）末尾追加
// 离线商品；已存在时不重复追加，其它字节保持原样。
func appendEventRewindShopExtra(raw []byte) []byte {
	out, _ := rewriteEventRewindShopPages(raw)
	return out
}

func rewriteEventRewindShopPages(body []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return body, false
	}
	changed := false
	for i, f := range fields {
		if f.Wire != 2 || len(f.Data) < 2 {
			continue
		}
		if protoStringField(f.Data, 1) == rewindKeyPageID && len(parseShopCommodities(f.Data)) > 0 {
			if findShopCommodityRaw(f.Data, rewindKeyCommodityID) != nil {
				continue
			}
			page := append(append([]byte(nil), f.Data...), pbwire.AppendBytes(nil, 4, rewindKeyCommodity())...)
			fields[i].Data = page
			changed = true
			continue
		}
		if sub, ok := rewriteEventRewindShopPages(f.Data); ok {
			fields[i].Data = sub
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	return encodeProjectionFields(body, fields), true
}
