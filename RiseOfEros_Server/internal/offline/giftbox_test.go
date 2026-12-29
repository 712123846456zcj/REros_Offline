package offline

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func seedGrantItem(t *testing.T, s *Server, id, kind string, count int64) {
	t.Helper()
	login, _, err := GiveItem(s.loginBody, id, kind, count)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
}

func TestGiftboxCatalog(t *testing.T) {
	s := gachaFixture(t)
	var rows, random, auto int
	for id, box := range s.giftboxes {
		rows += len(box.rewards)
		if box.random {
			random++
		}
		if box.shopAuto {
			auto++
		}
		for _, item := range box.rewards {
			switch item.Kind {
			case "Equipment":
				if s.equipment[item.ID] == nil {
					t.Errorf("%s has unknown equipment %s", id, item.ID)
				}
			case "Artifact", "BattleSuit":
				if s.rewardLevel(item.ID, item.Kind) < 0 {
					t.Errorf("%s has unknown %s %s", id, item.Kind, item.ID)
				}
			}
		}
	}
	if len(s.giftboxes) != 104 || rows != 1285 || random != 32 || auto != 9 {
		t.Fatalf("catalog totals %d/%d/%d/%d", len(s.giftboxes), rows, random, auto)
	}
	for _, tc := range []struct {
		id string
		n  int
	}{
		{"GiftBox_BattleSuit_SSR_LCNewbie", 10}, {"GiftBox_BattleSuit_SSR_LCNewbie2", 11},
		{"GiftBox_BattleSuit_GachaLC19_Lite", 27}, {"GiftBox_BattleSuit_SignIn_2026_Lite", 30},
	} {
		box := s.giftboxes[tc.id]
		if !box.random || len(box.rewards) != tc.n || len(box.expand(7)) != 7 {
			t.Fatalf("wrong random pool for %s", tc.id)
		}
	}
	boss := s.giftboxes["GiftBox_Item_Bossfight"]
	if boss.totalWeight != 10000 || boss.pick(29).Count != 800 || boss.pick(30).Count != 150 || boss.pick(9999).ID != "gold" {
		t.Fatal("boss probabilities incorrect")
	}
}

func TestGiftboxRedeemCapturedRandomSuit(t *testing.T) {
	s := gachaFixture(t)
	id := "GiftBox_BattleSuit_SSR_LCNewbie"
	seedGrantItem(t, s, id, "GiftBox", 1)
	before := ownedSuitStates(gachaBytes(loginModuleBlock(s.loginBody, 5), 5))
	inventoryBefore := append([]byte(nil), s.loginBody...)
	w := passPost(s, "/v1/giftbox/redeem/"+id, []byte{0x08, 0x01})
	if w.Code != 200 || invCount(t, s.loginBody, id) != 0 || protoVarintField(w.Body.Bytes(), 4) != 12346 {
		t.Fatalf("redeem HTTP %d; %v", w.Code, w.Body.Len())
	}
	var grants uint64
	for _, reward := range s.giftboxes[id].rewards {
		if before[reward.ID] != nil {
			energyID, n, err := s.duplicateSuitInscription(reward.ID, before[reward.ID], suitEnergyPerDup)
			if err != nil {
				t.Fatal(err)
			}
			grants += (invCount(t, s.loginBody, energyID) - invCount(t, inventoryBefore, energyID)) / n
		} else if suitEntries(t, s.loginBody, reward.ID) == 1 {
			grants++
		}
		if invCount(t, s.loginBody, reward.ID) != 0 {
			t.Fatal("suit incorrectly put into inventory")
		}
	}
	if grants != 1 || len(gainItemRecords(t, w.Body.Bytes())) != 1 {
		t.Fatalf("expected only one reward, got %d", grants)
	}
	stored, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(stored, s.loginBody) {
		t.Fatalf("save mismatch: %v", err)
	}
	if w = passPost(s, "/v1/giftbox/redeem/"+id, []byte{8, 1}); w.Code != 409 || !bytes.Equal(stored, s.loginBody) {
		t.Fatal("used box was redeemable again")
	}
}

func TestGiftboxBatchAndInstanceModules(t *testing.T) {
	s := gachaFixture(t)
	for _, tc := range []struct {
		box, item, kind string
		module          int
		n, qty          uint64
	}{
		{"GiftBox_Artifact_SSR_artifact_suit_Kart_5", "artifact_suit_Kart_5", "Artifact", 7, 2, 2},
		{"GiftBox_T4Gear_Purple_AtkIAP", "", "Equipment", 8, 2, 12},
		{"GiftBox_Leveling_Exp_0", "gold", "Gold", 3, 2, 4000000},
		{"GiftBox_Accessory_2halfAnni", "Voucher_Accessory_2halfAnni", "Voucher", 3, 1, 1},
	} {
		t.Run(tc.box, func(t *testing.T) {
			seedGrantItem(t, s, tc.box, "GiftBox", int64(tc.n))
			before := len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, tc.module), tc.module)))
			prev := invCount(t, s.loginBody, tc.item)
			delta, status, err := s.commitGiftboxRedeemLocked(tc.box, tc.n, 100, 20000)
			if err != nil || status != 200 || invCount(t, s.loginBody, tc.box) != 0 {
				t.Fatalf("redeem %d %v", status, err)
			}
			mods := map[int]bool{}
			for _, f := range mustFields(delta) {
				if f.Num == 2 {
					for _, m := range mustFields(f.Data) {
						mods[m.Num] = true
					}
				}
			}
			if !mods[tc.module] || !mods[3] {
				t.Fatalf("missing modules: %v", mods)
			}
			if tc.module == 3 {
				if invCount(t, s.loginBody, tc.item)-prev != tc.qty {
					t.Fatal("wrong stack count")
				}
			} else {
				es := gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, tc.module), tc.module))
				if len(es)-before != int(tc.qty) {
					t.Fatal("wrong instance count")
				}
				uids := map[string]bool{}
				for _, e := range es[before:] {
					uid := protoStringField(e.Data, 1)
					inner := gachaBytes(e.Data, 2)
					id := protoStringField(inner, 2)
					if uid == "" || uids[uid] || id == "" || (tc.item != "" && id != tc.item) || protoStringField(inner, 4) != tc.kind || invCount(t, s.loginBody, id) != 0 {
						t.Fatal("bad instance")
					}
					uids[uid] = true
				}
			}
		})
	}
}

func TestGiftboxRedeemRejectsWithoutMutation(t *testing.T) {
	s := gachaFixture(t)
	id := "GiftBox_Leveling_Exp_0"
	seedGrantItem(t, s, id, "GiftBox", 1)
	orig := append([]byte(nil), s.loginBody...)
	for _, tc := range []struct {
		body []byte
		code int
	}{
		{[]byte{8, 0}, 400}, {[]byte{8, 101}, 400}, {[]byte{8}, 400}, {[]byte{8, 1, 8, 1}, 400}, {[]byte{8, 2}, 409},
	} {
		if w := passPost(s, "/v1/giftbox/redeem/"+id, tc.body); w.Code != tc.code || !bytes.Equal(s.loginBody, orig) || s.rev != 0 {
			t.Fatalf("HTTP %d expected %d", w.Code, tc.code)
		}
	}
	if _, status, err := s.commitGiftboxRedeemLocked("AccessoryPack_Misa_Student_Lite", 1, 100, 0); status != 404 || err == nil {
		t.Fatal("undefined Lite box was substituted")
	}
	s.stateDir = filepath.Join(t.TempDir(), "missing")
	if err := os.WriteFile(filepath.Join(filepath.Dir(s.stateDir), "missing"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if w := passPost(s, "/v1/giftbox/redeem/"+id, nil); w.Code != 500 || !bytes.Equal(s.loginBody, orig) || s.rev != 0 {
		t.Fatal("failed write changed live state")
	}
}

func TestShopVoucherEquipmentAndValidation(t *testing.T) {
	s := shopFixture(t)
	pageID := "Page_T4Gear_Orange_All"
	com := parseShopCommodities(findShopPageBody(s.partialShopsBody, pageID))[0]
	seedGrantItem(t, s, com.Cost.ID, com.Cost.Kind, int64(com.Cost.Count))
	orig := s.loginBody
	for _, bad := range [][]byte{
		shopBuyReq("Shop_Other", pageID, com.ID, com.Check, 1), shopBuyReq("Shop_Voucher", pageID, com.ID, "", 1),
		shopBuyReq("Shop_Voucher", pageID, "bad", com.Check, 1),
	} {
		if _, status, _ := s.commitShopBuyLocked(bad, 100); status != 400 || !bytes.Equal(orig, s.loginBody) {
			t.Fatalf("unexpected purchase %d", status)
		}
	}
	before := len(gachaEntriesOf(gachaBytes(loginModuleBlock(orig, 8), 8)))
	delta, status, err := s.commitShopBuyLocked(shopBuyReq("Shop_Voucher", pageID, com.ID, com.Check, 1), 100)
	if err != nil || status != http.StatusOK || len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 8), 8))) != before+1 || len(gainItemRecords(t, delta)) != 1 || invCount(t, s.loginBody, com.Cost.ID) != 0 || invCount(t, s.loginBody, com.Reward.ID) != 0 {
		t.Fatalf("equipment exchange %d %v", status, err)
	}
}

func TestShopInstantEquipmentBox(t *testing.T) {
	s := gachaFixture(t)
	encodeItem := func(id, kind string, n uint64) []byte { return itemMsg(id, kind, n) }
	box := "GiftBox_T4Gear_Purple_AtkIAP"
	commodity := pbwire.AppendBytes(nil, 1, []byte("fixture_product"))
	commodity = pbwire.AppendBytes(commodity, 2, encodeItem("gem", "Gem", 1))
	commodity = pbwire.AppendBytes(commodity, 6, encodeItem(box, "GiftBox", 1))
	page := pbwire.AppendBytes(nil, 1, []byte("fixture_page"))
	s.partialShopsBody = pbwire.AppendBytes(page, 4, commodity)
	seedGrantItem(t, s, "gem", "Gem", 1)
	before := len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 8), 8)))
	delta, status, err := s.commitShopBuyLocked(shopBuyReq("fixture_shop", "fixture_page", "fixture_product", "", 1), 100)
	if err != nil || status != 200 || len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 8), 8))) != before+6 || len(gainItemRecords(t, delta)) != 6 || invCount(t, s.loginBody, box) != 0 {
		t.Fatalf("instant equipment redemption HTTP %d: %v", status, err)
	}
}

func TestEveryGiftboxRedeems(t *testing.T) {
	s := gachaFixture(t)
	base := s.loginBody
	for id, box := range s.giftboxes {
		t.Run(id, func(t *testing.T) {
			s.loginBody = base
			seedGrantItem(t, s, id, "GiftBox", 1)
			before := invCount(t, s.loginBody, id)
			delta, code, err := s.commitGiftboxRedeemLocked(id, 1, 1766500000, 0)
			if err != nil || code != http.StatusOK || invCount(t, s.loginBody, id) != before-1 {
				t.Fatalf("redeem status=%d err=%v", code, err)
			}
			n := len(box.rewards)
			if box.random {
				n = 1
			}
			if got := len(gainItemRecords(t, delta)); got != n {
				t.Fatalf("received %d reward records, want %d", got, n)
			}
		})
	}
}

func TestEveryObservedVoucherPageCanExchange(t *testing.T) {
	s := shopFixture(t)
	base := s.loginBody
	shop := gachaBytes(gachaBytes(s.partialShopsBody, 2), 17)
	var pages []pbwire.Field
	for _, entry := range mustFields(shop) {
		if entry.Num == 1 && entry.Wire == 2 && protoStringField(entry.Data, 1) == "Shop_Voucher" {
			pages = mustFields(gachaBytes(entry.Data, 2))
			break
		}
	}
	matched := make(map[string]bool)
	for _, page := range pages {
		if page.Num != 2 || page.Wire != 2 {
			continue
		}
		id := protoStringField(page.Data, 1)
		for _, commodity := range parseShopCommodities(gachaBytes(page.Data, 2)) {
			cost := commodity.Cost
			if !isVoucherKind(cost.Kind) || commodity.Reward.ID == "" || matched[cost.ID] {
				continue
			}
			matched[cost.ID] = true
			t.Run(id+"/"+cost.ID, func(t *testing.T) {
				s.loginBody = base
				qty := max(cost.Count, 1)
				seedGrantItem(t, s, cost.ID, cost.Kind, int64(qty))
				before := invCount(t, s.loginBody, cost.ID)
				body := shopBuyReq("Shop_Voucher", id, commodity.ID, commodity.Check, 1)
				delta, code, err := s.commitShopBuyLocked(body, 1766500000)
				if err != nil || code != http.StatusOK || invCount(t, s.loginBody, cost.ID) != before-qty || len(gainItemRecords(t, delta)) == 0 {
					t.Fatalf("exchange %s: status=%d err=%v", commodity.ID, code, err)
				}
			})
		}
	}
	if len(matched) < 179 {
		t.Fatalf("only %d observed vouchers exercised, want at least 179", len(matched))
	}
}
