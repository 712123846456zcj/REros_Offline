package offline

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const packExample = "../../configs/offline_packs.example.csv"

func TestOfflinePackProjectionAndAllPurchases(t *testing.T) {
	s := shopFixture(t)
	base := s.partialShopsBody
	if err := s.configureOfflinePacks(packExample); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(base, []byte("Ecoinecoin")) || bytes.Contains(base, []byte(localPackPrefix)) || len(s.localPackEntry) == 0 {
		t.Fatal("source mutation or missing projection")
	}
	seedGrantItem(t, s, "gem", "Gem", 2000000)
	seedGrantItem(t, s, "diamond", "Diamond", 200000)
	login := dailyCall(t, s, "POST", "/login", nil, 200)
	partial := dailyCall(t, s, "GET", "/player/partial?proj=shops", nil, 200)
	if !bytes.Contains(login, s.localPackEntry) || !bytes.Contains(partial, s.localPackEntry) || bytes.Contains(s.loginBody, []byte(localPackPrefix)) {
		t.Fatal("projection mismatch or persisted catalog")
	}
	prices, err := loadPackPrices(packExample)
	if err != nil || len(prices) != 67 {
		t.Fatalf("price rows %d: %v", len(prices), err)
	}
	ecoin := itemCountOf(t, s.loginBody, "ecoin")
	for key, cost := range prices {
		sku := localPackPrefix + key.sku
		page := findShopPageBody(partial, key.page)
		row := findShopCommodityRaw(page, sku)
		if len(row) == 0 || findShopCommodityRaw(page, key.sku) != nil || parseShopItemMsg(gachaBytes(row, 2)) != cost || parseShopItemMsg(gachaBytes(row, 3)) != cost || bytes.Contains(row, []byte("Ecoinecoin")) {
			t.Fatal("bad cost", sku)
		}
		for _, f := range mustFields(row) {
			if f.Num == 4 || f.Num == 14 || f.Num == 15 {
				t.Fatal("unexpected platform field", sku)
			}
		}
		var orig shopCommodity
		for _, c := range parseShopCommodities(findShopPageBody(base, key.page)) {
			if c.ID == key.sku {
				orig = c
				break
			}
		}
		if orig.Cost.ID != "ecoin" || len(orig.Rewards) == 0 {
			t.Fatal("source", sku)
		}
		before := s.loginBody
		req := shopBuyReq(localPackShop, key.page, sku, protoStringField(row, 13), 1)
		if _, status, err := s.commitShopBuyLocked(req, 1798500000); status != 200 || err != nil {
			t.Fatalf("%s: %d %v", key.sku, status, err)
		}
		if itemCountOf(t, s.loginBody, cost.ID)+cost.Count != itemCountOf(t, before, cost.ID) || itemCountOf(t, s.loginBody, "ecoin") != ecoin {
			t.Fatal("debit", sku)
		}
		for _, it := range orig.Rewards {
			if it.Kind == "GiftBox" && s.giftboxes[it.ID].shopAuto {
				t.Fatal("auto-opening pack needs content verification", it.ID)
			}
			if itemCountOf(t, s.loginBody, it.ID) != itemCountOf(t, before, it.ID)+it.Count {
				t.Fatal("grant", sku, it.ID)
			}
		}
	}
	persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(persisted, s.loginBody) || bytes.Contains(persisted, []byte(localPackPrefix)) {
		t.Fatal("incorrect persisted state")
	}
}

func TestOfflinePackLargePurchase(t *testing.T) {
	s := shopFixture(t)
	if err := s.configureOfflinePacks(packExample); err != nil {
		t.Fatal(err)
	}
	prices, err := loadPackPrices(packExample)
	if err != nil || len(prices) == 0 {
		t.Fatalf("price rows: %v", err)
	}
	seedGrantItem(t, s, "gem", "Gem", 500_000_000)
	seedGrantItem(t, s, "diamond", "Diamond", 500_000_000)
	for key := range prices {
		sku := localPackPrefix + key.sku
		page := findShopPageBody(s.partialShopsBody, key.page)
		row := findShopCommodityRaw(page, sku)
		if len(row) == 0 {
			continue
		}
		var com shopCommodity
		found := false
		for _, c := range parseShopCommodities(page) {
			if c.ID == sku {
				com, found = c, true
				break
			}
		}
		if !found || len(com.Rewards) == 0 {
			continue
		}
		stackable := true
		for _, rw := range com.Rewards {
			if isInstanceKind(rw.Kind) || (rw.Kind == "GiftBox" && s.giftboxes[rw.ID].shopAuto) {
				stackable = false
				break
			}
		}
		if !stackable {
			continue
		}
		const count = uint64(8000)
		unitCost := max(com.Cost.Count, 1)
		beforeCost := itemCountOf(t, s.loginBody, com.Cost.ID)
		if unitCost*count > beforeCost {
			continue
		}
		beforeRewards := map[string]uint64{}
		for _, rw := range com.Rewards {
			beforeRewards[rw.ID] = itemCountOf(t, s.loginBody, rw.ID)
		}
		req := shopBuyReq(localPackShop, key.page, sku, protoStringField(row, 13), count)
		if _, status, err := s.commitShopBuyLocked(req, 1798500000); status != 200 || err != nil {
			t.Fatalf("%s x%d: status=%d err=%v", sku, count, status, err)
		}
		if got, want := itemCountOf(t, s.loginBody, com.Cost.ID), beforeCost-unitCost*count; got != want {
			t.Fatalf("%s cost count=%d, want %d", sku, got, want)
		}
		for _, rw := range com.Rewards {
			if got, want := itemCountOf(t, s.loginBody, rw.ID), beforeRewards[rw.ID]+rw.Count*count; got != want {
				t.Fatalf("%s reward %s count=%d, want %d", sku, rw.ID, got, want)
			}
		}
		return
	}
	t.Fatal("no stackable local pack found for large-purchase test")
}

func TestOfflinePackFailClosed(t *testing.T) {
	s := shopFixture(t)
	const page = "Page_PPack_ResidentGlobal"
	const source = "PPack_1006_1_Exp_01"
	const sku = localPackPrefix + source
	tmp := filepath.Join(t.TempDir(), "packs.csv")
	original := s.partialShopsBody
	for _, row := range []string{page + "," + source + ",ecoin,27", page + "," + source + ",gem,0", page + "," + source + ",diamond,2\n" + page + "," + source + ",gem,1", "Page_PassEvent026,PassEvent026_Basic,diamond,30", "Page_Accessory,no_such_item,gem,1"} {
		if err := os.WriteFile(tmp, []byte("page_id,source_sku,currency,price\n"+row+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.configureOfflinePacks(tmp); err == nil || !bytes.Equal(original, s.partialShopsBody) {
			t.Fatal("bad configuration applied", row)
		}
	}
	if err := s.configureOfflinePacks(packExample); err != nil {
		t.Fatal(err)
	}
	check := protoStringField(findShopCommodityRaw(findShopPageBody(s.partialShopsBody, page), sku), 13)
	if !strings.Contains(check, "-Gemgem1500--1--1-0-0") {
		t.Fatal(check)
	}
	before := s.loginBody
	for _, req := range [][]byte{shopBuyReq(localPackShop, page, sku, "", 1), shopBuyReq(localPackShop, page, source, check, 1), shopBuyReq("Shop_Vip", page, sku, check, 1), shopBuyReq(localPackShop, page, sku, check, 0), shopBuyReq(localPackShop, page, sku, "stale", 1)} {
		if _, status, err := s.commitShopBuyLocked(req, 1); err == nil || status < 400 || !bytes.Equal(before, s.loginBody) {
			t.Fatalf("accepted bad pack: %d %v", status, err)
		}
	}
	if _, status, _ := s.commitShopBuyLocked(shopBuyReq("Shop_Pass", "Page_PassEvent026", "PassEvent026_Basic", "", 1), 1); status != 501 {
		t.Fatal("pass order changed")
	}
}
