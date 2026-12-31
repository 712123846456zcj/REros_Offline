package offline

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const localPackShop = "Shop_PPack"
const localPackPrefix = "OfflinePack_"

type packSource struct{ page, sku string }

// The optional file is a local catalog, not an exchange rate. Its rows can only
// reference the captured contents of ordinary packs, never platform entitlements.
func loadPackPrices(path string) (map[packSource]shopItem, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := parseCSVMap(f)
	if err != nil {
		return nil, err
	}
	prices := make(map[packSource]shopItem, len(rows))
	for _, row := range rows {
		key := packSource{row["page_id"], row["source_sku"]}
		cost := shopItem{ID: row["currency"]}
		switch cost.ID {
		case "gem":
			cost.Kind = "Gem"
		case "diamond":
			cost.Kind = "Diamond"
		default:
			return nil, fmt.Errorf("invalid pack currency for %q", key.sku)
		}
		cost.Count, err = strconv.ParseUint(row["price"], 10, 31)
		if err != nil || cost.Count == 0 || key.page == "" || key.sku == "" || prices[key].ID != "" {
			return nil, fmt.Errorf("invalid or duplicate pack price for %q", key)
		}
		prices[key] = cost
	}
	return prices, nil
}

func encodeLocalPack(raw, duration []byte, cost shopItem) ([]byte, error) {
	sku := protoStringField(raw, 1)
	original := parseShopItemMsg(gachaBytes(raw, 2))
	display := parseShopItemMsg(gachaBytes(raw, 6))
	if original.ID != "ecoin" || original.Kind != "Ecoin" || display.ID == "" || display.Kind == "" || len(gachaBytes(raw, 7)) == 0 || len(duration) == 0 {
		return nil, fmt.Errorf("not a priced pack with contents: %q", sku)
	}
	// Use the shape of a repeatable, non-platform commodity. A local ID cannot
	// be confused with the original SKU in an old client request.
	return localCommodity(sku, cost, display, duration, raw, gachaBytes(raw, 11), stageVar(raw, 12)), nil
}

func localCommodity(sku string, cost, display shopItem, duration, raw, meta []byte, order uint64) []byte {
	id := localPackPrefix + sku
	price := itemMsg(cost.ID, cost.Kind, cost.Count)
	out := pbwire.AppendBytes(nil, 1, []byte(id))
	out = pbwire.AppendBytes(out, 2, price)
	out = pbwire.AppendBytes(out, 3, price)
	out = pbwire.AppendBytes(out, 5, duration)
	for _, f := range mustFields(raw) {
		if (f.Num == 6 || f.Num == 7) && f.Wire == 2 {
			out = appendField(out, f)
		}
	}
	out = pbwire.AppendUvarint(out, 8, math.MaxUint64)
	out = pbwire.AppendUvarint(out, 9, math.MaxUint64)
	out = pbwire.AppendUvarint(out, 10, 1)
	out = pbwire.AppendBytes(out, 11, meta)
	out = pbwire.AppendUvarint(out, 12, order)
	check := fmt.Sprintf("%s%s%d-%s%s%d--1--1-0-0", display.Kind, display.ID, display.Count, cost.Kind, cost.ID, cost.Count)
	return pbwire.AppendBytes(out, 13, []byte(check))
}

// Rewrite only the observed #2/#17 shop entries. Both the partial and the
// login projection publish the same entry. Never persist the overlay in login.proto.
func projectPackShop(snapshot []byte, replace func([]byte) ([]byte, bool)) []byte {
	out, _ := rewriteProjectionChildren(snapshot, 2, func(block []byte) ([]byte, bool) {
		return rewriteProjectionChildren(block, 17, func(shops []byte) ([]byte, bool) {
			return rewriteProjectionChildren(shops, 1, func(entry []byte) ([]byte, bool) {
				return replace(entry)
			})
		})
	})
	return out
}

func (s *Server) configureOfflinePacks(path string) error {
	prices, err := loadPackPrices(path)
	if err != nil || len(prices) == 0 {
		return err
	}
	var local []byte
	var boxes int
	var invalid error
	projected := projectPackShop(s.partialShopsBody, func(entry []byte) ([]byte, bool) {
		if protoStringField(entry, 1) != localPackShop {
			return entry, false
		}
		updated, changed := rewriteProjectionChildren(entry, 2, func(shop []byte) ([]byte, bool) {
			if protoStringField(shop, 1) != localPackShop {
				return shop, false
			}
			return rewriteProjectionChildren(shop, 2, func(page []byte) ([]byte, bool) {
				pageID := protoStringField(page, 1)
				updatedPage, pageChanged := rewriteProjectionChildren(page, 2, func(body []byte) ([]byte, bool) {
					if protoStringField(body, 1) != pageID {
						return body, false
					}
					duration := gachaBytes(body, 2)
					updatedBody, offersChanged := rewriteProjectionChildren(body, 4, func(raw []byte) ([]byte, bool) {
						key := packSource{pageID, protoStringField(raw, 1)}
						cost, ok := prices[key]
						if !ok || invalid != nil {
							return raw, false
						}
						commodity, e := encodeLocalPack(raw, duration, cost)
						if e != nil {
							invalid = e
							return raw, false
						}
						delete(prices, key)
						return commodity, true
					})
					if pageID == "Page_PPack_ResidentGlobal" && invalid == nil {
						withBoxes, n, e := s.appendResidentBoxes(updatedBody)
						if e != nil {
							invalid = e
							return body, false
						}
						boxes = n
						return withBoxes, true
					}
					return updatedBody, offersChanged
				})
				return updatedPage, pageChanged
			})
		})
		if changed {
			local = updated
		}
		return updated, changed
	})
	if invalid != nil {
		return invalid
	}
	for key := range prices {
		return fmt.Errorf("pack not in %s: %q", localPackShop, key)
	}
	if boxes != 70 {
		return fmt.Errorf("incomplete resident pack page: %d boxes", boxes)
	}
	if len(local) > 0 {
		if updated, changed := rewriteShopEntryTimes(local); changed {
			local = updated
		}
	}
	s.partialShopsBody = projected
	s.localPackEntry = local
	s.shopsVipBody = nil
	return nil
}

func (s *Server) projectLocalPacks(snapshot []byte) []byte {
	if len(s.localPackEntry) == 0 {
		return snapshot
	}
	return projectPackShop(snapshot, func(entry []byte) ([]byte, bool) {
		switch protoStringField(entry, 1) {
		case localPackShop:
			return s.localPackEntry, true
		default:
			return entry, false
		}
	})
}

func (s *Server) projectLoginPacks(login []byte) []byte {
	if len(s.localPackEntry) == 0 {
		return login
	}
	out, _ := rewriteProjectionChildren(login, 2, func(snapshot []byte) ([]byte, bool) {
		return s.projectLocalPacks(snapshot), true
	})
	// 资源商店精选契约投影同样作用于 /login 快照的模块 17（不落盘）。
	out = appendSelectTicketCommoditiesToLogin(out)
	out = convertEcoinLoginSnapshot(out)
	return out
}

func (s *Server) validPackBuy(shop, page, check string, count uint64, com shopCommodity) bool {
	if !strings.HasPrefix(com.ID, localPackPrefix) {
		return true
	}
	return len(s.localPackEntry) > 0 && shop == localPackShop && shopContainsPage(s.partialShopsBody, shop, page) &&
		check != "" && check == com.Check && count > 0 && (com.Cost.ID == "diamond" || com.Cost.ID == "gem")
}
