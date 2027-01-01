package offline

import (
	"encoding/json"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 离线补充外观商品。客户端 SETTINGS_DATASET 的 BattleSuitOutfit 里只有 13 件真实外观，
// 其中 12 件带 CommodityID（=ShopOutfit_<OutfitId>，已全部在 Page_ShopOutfit 里）；
// 第 13 件 amano_1_outfit1（朱弦圣谕，Rare）有完整模型/图标/本地化，但没有 CommodityID
// （原版走活动 EventEntranceMenu 获取），所以原版外观商店只有 12 条商品。
// 这里按其余商品的同一结构把它补成第 13 条，价格对齐同稀有度 Rare=3 外观币。
const (
	outfitExtraCommodityID = "ShopOutfit_amano_1_outfit1"
	outfitExtraItemID      = "amano_1_outfit1"
	outfitExtraName        = "朱弦圣谕"
	outfitExtraOrder       = 13
	outfitExtraCost        = 3
)

const outfitExtraMetaJSON = "{" +
	`"AccessoryPreviewId":"",` +
	`"AchieveConditionText":"",` +
	`"CommodityBackGroundImageFolder":"CommodityImage",` +
	`"CommodityBackGroundImageKey":"UI_Shop_Goods_BG_01_RGBA",` +
	`"CommodityDetail":"",` +
	`"CommodityDiscount":"",` +
	`"CommodityFirstTopUp":"",` +
	`"CommodityIconImageFolder":"MetagameItemSprite",` +
	`"CommodityIconImageKey":"` + outfitExtraItemID + `",` +
	`"CommodityImageUrl":"",` +
	`"CommodityName":"` + outfitExtraName + `",` +
	`"CommodityTag":0,` +
	`"CommodityUnlockTip":"",` +
	`"FamiliaShopLevel":"",` +
	`"HighlightContent":"",` +
	`"VipLimitedLevel":""` +
	"}"

func outfitExtraCommodity() []byte {
	// 与抓包 Page_ShopOutfit 商品的时长字段一致（1762830000 → 2238029940）。
	duration := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, 1762830000), 2, 2238029940)
	cost := itemMsg("outfitcoin", "Outfitcoin", outfitExtraCost)
	reward := itemMsg(outfitExtraItemID, "Outfit", 1)
	c := pbwire.AppendBytes(nil, 1, []byte(outfitExtraCommodityID))
	c = pbwire.AppendBytes(c, 2, cost)
	c = pbwire.AppendBytes(c, 3, cost)
	c = pbwire.AppendBytes(c, 5, duration)
	c = pbwire.AppendBytes(c, 6, reward)
	c = pbwire.AppendBytes(c, 7, reward)
	c = pbwire.AppendUvarint(c, 8, 1)
	c = pbwire.AppendUvarint(c, 9, 1)
	c = pbwire.AppendUvarint(c, 10, 1)
	c = pbwire.AppendBytes(c, 11, voucherProjectionMeta("Commodity", json.RawMessage(outfitExtraMetaJSON)))
	c = pbwire.AppendUvarint(c, 12, outfitExtraOrder)
	check := "Outfit" + outfitExtraItemID + "1-Outfitcoinoutfitcoin" + "3" + "-1-1-0-0"
	return pbwire.AppendBytes(c, 13, []byte(check))
}

// appendOutfitShopExtra 在每一份 Page_ShopOutfit 页体（含重复 #4 商品的那层）末尾
// 追加上面的离线商品；已存在时不重复追加，其它字节保持原样。
func appendOutfitShopExtra(raw []byte) []byte {
	out, _ := rewriteOutfitShopPages(raw)
	return out
}

func rewriteOutfitShopPages(body []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return body, false
	}
	changed := false
	for i, f := range fields {
		if f.Wire != 2 || len(f.Data) < 2 {
			continue
		}
		if protoStringField(f.Data, 1) == "Page_ShopOutfit" && len(parseShopCommodities(f.Data)) > 0 {
			if findShopCommodityRaw(f.Data, outfitExtraCommodityID) != nil {
				continue
			}
			page := append(append([]byte(nil), f.Data...), pbwire.AppendBytes(nil, 4, outfitExtraCommodity())...)
			fields[i].Data = page
			changed = true
			continue
		}
		if sub, ok := rewriteOutfitShopPages(f.Data); ok {
			fields[i].Data = sub
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	return encodeProjectionFields(body, fields), true
}
