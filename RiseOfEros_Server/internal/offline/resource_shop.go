package offline

import (
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const resourceShop = "Shop_IAP"

//go:embed tables/resource_boxes.csv
var resourceBoxesCSV string

// appendResidentBoxes adds only client-defined local boxes to the observed
// permanent pack page. Resource-shop ECoin products are intentionally untouched.
func (s *Server) appendResidentBoxes(body []byte) ([]byte, int, error) {
	const pageID = "Page_PPack_ResidentGlobal"
	if protoStringField(body, 1) != pageID || len(gachaBytes(body, 2)) == 0 {
		return nil, 0, errors.New("invalid resident pack page")
	}
	rows, err := parseCSVMap(strings.NewReader(resourceBoxesCSV))
	if err != nil || len(rows) != 70 {
		return nil, 0, errors.New("invalid resident box catalog")
	}
	seen := map[string]bool{}
	voucherCosts := resourceVoucherCosts(s.partialShopsBody)
	order := uint64(0)
	out := append([]byte(nil), body...)
	for _, raw := range mustFields(body) {
		if raw.Num != 4 || raw.Wire != 2 {
			continue
		}
		if c := stageVar(raw.Data, 12); c > order {
			order = c
		}
	}
	for _, r := range rows {
		reward := shopItem{r["id"], r["kind"], 1}
		price, parseErr := strconv.ParseUint(r["price"], 10, 31)
		if parseErr != nil || price == 0 || seen[reward.ID] || reward.ID == "" || (reward.Kind != "GiftBox" && reward.Kind != "VoucherBattleSuit") || r["name"] == "" || r["icon"] == "" {
			return nil, 0, fmt.Errorf("invalid resident box %q", reward.ID)
		}
		if reward.Kind == "GiftBox" {
			box := s.giftboxes[reward.ID]
			if !box.clientDefined || !box.random || box.shopAuto {
				return nil, 0, fmt.Errorf("resident box lacks client random giftbox definition: %s", reward.ID)
			}
		} else if !voucherCosts[reward.ID] {
			return nil, 0, fmt.Errorf("resident voucher lacks exchange page: %s", reward.ID)
		}
		seen[reward.ID] = true
		meta := voucherProjectionMeta("Commodity", struct {
			CommodityName, CommodityDetail, CommodityBackGroundImageFolder, CommodityBackGroundImageKey, CommodityIconImageFolder, CommodityIconImageKey string
		}{r["name"], r["detail"], "CommodityImage", "UI_Shop_Goods_BG_03_RGBA", "MetagameItemSprite", r["icon"]})
		item := itemMsg(reward.ID, reward.Kind, 1)
		raw := pbwire.AppendBytes(pbwire.AppendBytes(nil, 6, item), 7, item)
		order++
		out = pbwire.AppendBytes(out, 4, localCommodity(reward.ID, shopItem{"diamond", "Diamond", price}, reward, gachaBytes(body, 2), raw, meta, order))
	}
	return out, len(rows), nil
}

// Page names are not derivable from voucher IDs. Use the actual cost item.
func resourceVoucherCosts(snapshot []byte) map[string]bool {
	costs := map[string]bool{}
	for _, block := range mustFields(snapshot) {
		if block.Num != 2 || block.Wire != 2 {
			continue
		}
		for _, entry := range gachaEntriesOf(gachaBytes(block.Data, 17)) {
			if protoStringField(entry.Data, 1) != "Shop_Voucher" {
				continue
			}
			for _, page := range mustFields(gachaBytes(entry.Data, 2)) {
				if page.Num != 2 || page.Wire != 2 {
					continue
				}
				for _, c := range parseShopCommodities(gachaBytes(page.Data, 2)) {
					if c.Cost.Kind == "VoucherBattleSuit" && c.Cost.Count > 0 {
						costs[c.Cost.ID] = true
					}
				}
			}
		}
	}
	return costs
}
