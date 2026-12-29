package offline

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

//go:embed tables/voucher_pages.csv
var localVoucherPagesTable string

type localVoucherOption struct {
	reward             shopItem
	name, folder, icon string
}

type localVoucherPage struct {
	id      string
	cost    shopItem
	options []localVoucherOption
}

func loadLocalVoucherPages() ([]localVoucherPage, error) {
	rows, err := parseCSVMap(strings.NewReader(localVoucherPagesTable))
	if err != nil {
		return nil, err
	}
	var pages []localVoucherPage
	indices := map[string]int{}
	voucherIDs := map[string]string{}
	choices := map[[2]string]bool{}
	for _, row := range rows {
		pageID := row["page_id"]
		cost := shopItem{ID: row["voucher_id"], Kind: row["voucher_type"], Count: 1}
		option := localVoucherOption{
			reward: shopItem{ID: row["reward_id"], Kind: row["reward_type"], Count: 1},
			name:   row["reward_name"], folder: row["icon_folder"], icon: row["icon_key"],
		}
		if !strings.HasPrefix(pageID, "Page_") || !strings.HasPrefix(cost.ID, "Voucher_") || !isVoucherKind(cost.Kind) ||
			option.reward.ID == "" || option.name == "" || option.folder == "" || option.icon == "" {
			return nil, fmt.Errorf("invalid local voucher row for %q", pageID)
		}
		switch option.reward.Kind {
		case "BattleSuit", "Artifact", "GiftBox":
		default:
			return nil, fmt.Errorf("unsupported local voucher reward %q", option.reward.Kind)
		}
		key := [2]string{pageID, option.reward.ID}
		if choices[key] || (voucherIDs[cost.ID] != "" && voucherIDs[cost.ID] != pageID) {
			return nil, fmt.Errorf("duplicate local voucher choice %v", key)
		}
		choices[key], voucherIDs[cost.ID] = true, pageID
		i, ok := indices[pageID]
		if !ok {
			i = len(pages)
			indices[pageID] = i
			pages = append(pages, localVoucherPage{id: pageID, cost: cost})
		} else if pages[i].cost != cost {
			return nil, fmt.Errorf("inconsistent local voucher cost for %q", pageID)
		}
		pages[i].options = append(pages[i].options, option)
	}
	return pages, nil
}

func voucherProjectionMeta(kind string, info any) []byte {
	// Callers pass only structs with string and bool fields.
	body, _ := json.Marshal(info)
	return pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(kind)), 2, body)
}

func (p localVoucherPage) encode(order uint64) []byte {
	// Match the duration window and ShopEvent shape of the captured LC029 voucher page.
	pageEnd := uint64(2019697200)
	duration := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, 10800), 2, pageEnd)
	meta := voucherProjectionMeta("ShopEvent", struct {
		CostItem, EventName       string
		ShopEventTagType          int
		ShouldHideCommodityNewTag bool
	}{ShouldHideCommodityNewTag: true})
	body := pbwire.AppendBytes(nil, 1, []byte(p.id))
	body = pbwire.AppendBytes(body, 2, duration)
	body = pbwire.AppendBytes(body, 3, meta)
	for i, o := range p.options {
		cost := itemMsg(p.cost.ID, p.cost.Kind, 1)
		reward := itemMsg(o.reward.ID, o.reward.Kind, 1)
		commodity := pbwire.AppendBytes(nil, 1, []byte("OfflineVoucher_"+p.cost.ID+"_"+o.reward.ID))
		commodity = pbwire.AppendBytes(commodity, 2, cost)
		commodity = pbwire.AppendBytes(commodity, 3, cost)
		commodity = pbwire.AppendBytes(commodity, 5, duration)
		commodity = pbwire.AppendBytes(commodity, 6, reward)
		commodity = pbwire.AppendBytes(commodity, 7, reward)
		// As on unlimited captured voucher options, only the owned voucher balance limits exchange.
		commodity = pbwire.AppendUvarint(commodity, 8, math.MaxUint64)
		commodity = pbwire.AppendUvarint(commodity, 9, math.MaxUint64)
		commodity = pbwire.AppendUvarint(commodity, 10, 1)
		commodity = pbwire.AppendBytes(commodity, 11, voucherProjectionMeta("Commodity", struct {
			CommodityName, CommodityBackGroundImageFolder, CommodityBackGroundImageKey string
			CommodityIconImageFolder, CommodityIconImageKey                            string
		}{o.name, "CommodityImage", "UI_Shop_Goods_BG_01_RGBA", o.folder, o.icon}))
		commodity = pbwire.AppendUvarint(commodity, 12, uint64(i+1))
		check := o.reward.Kind + o.reward.ID + "1-" + p.cost.Kind + p.cost.ID + "1--1--1-0-0"
		commodity = pbwire.AppendBytes(commodity, 13, []byte(check))
		body = pbwire.AppendBytes(body, 4, commodity)
	}
	body = pbwire.AppendUvarint(body, 5, order)
	return pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(p.id)), 2, body)
}

// appendLocalVoucherPages walks only the observed projection path: #2 / #17 / Shop_Voucher / #2.
// Captured pages always win; keep the source replay and all existing shop entries intact.
func appendLocalVoucherPages(raw []byte, pages []localVoucherPage) []byte {
	out, _ := rewriteProjectionChildren(raw, 2, func(block []byte) ([]byte, bool) {
		return rewriteProjectionChildren(block, 17, func(shops []byte) ([]byte, bool) {
			return rewriteProjectionChildren(shops, 1, func(entry []byte) ([]byte, bool) {
				if protoStringField(entry, 1) != "Shop_Voucher" {
					return entry, false
				}
				return rewriteProjectionChildren(entry, 2, func(shop []byte) ([]byte, bool) {
					if protoStringField(shop, 1) != "Shop_Voucher" {
						return shop, false
					}
					existing := map[string]bool{}
					var order uint64
					for _, f := range mustFields(shop) {
						if f.Num == 2 && f.Wire == 2 {
							existing[protoStringField(f.Data, 1)] = true
							for _, field := range mustFields(gachaBytes(f.Data, 2)) {
								if field.Num == 5 && field.Wire == 0 {
									order = max(order, field.Var)
								}
							}
						}
					}
					var added []byte
					for _, page := range pages {
						if !existing[page.id] {
							order++
							added = pbwire.AppendBytes(added, 2, page.encode(order))
						}
					}
					if len(added) == 0 {
						return shop, false
					}
					return append(append([]byte(nil), shop...), added...), true
				})
			})
		})
	})
	return out
}
