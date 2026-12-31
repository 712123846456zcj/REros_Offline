package offline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func TestConvertEcoinShopSnapshotOutfitCoin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "player_partial_shops.proto"))
	if err != nil {
		t.Skipf("player_partial_shops.proto 缺失，跳过: %v", err)
	}
	converted := convertEcoinShopSnapshot(raw)
	page := findShopPageBody(converted, "Page_OutfitCoin")
	if page == nil {
		t.Fatal("Page_OutfitCoin missing")
	}
	coms := parseShopCommodities(page)
	if len(coms) != 3 {
		t.Fatalf("outfit coin commodities=%d, want 3", len(coms))
	}
	want := map[string]uint64{"iap_outfitcoin_1": 170, "iap_outfitcoin_5": 690, "iap_outfitcoin_10": 1280}
	for i, c := range coms {
		if c.Cost.ID != "gem" || c.Cost.Kind != "Gem" || c.Cost.Count != want[c.ID] {
			t.Fatalf("commodity %s cost=%+v, want gem/Gem/%d", c.ID, c.Cost, want[c.ID])
		}
		if !strings.HasSuffix(c.Check, "-0") || strings.Contains(c.Check, "Ecoin") {
			t.Fatalf("commodity %s check=%q, want non-IAP gem check", c.ID, c.Check)
		}
		rawCom := findShopCommodityRaw(page, c.ID)
		fields, err := pbwire.Decode(rawCom)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fields {
			if f.Num == 14 || f.Num == 15 {
				t.Fatalf("commodity %d still has IAP field #%d", i, f.Num)
			}
		}
	}
	// 平台直充页保持原始 ECoin 商品不变。
	iapPage := findShopPageBody(converted, "Page_IAP")
	if iapPage == nil {
		t.Fatal("Page_IAP missing")
	}
	for _, c := range parseShopCommodities(iapPage) {
		if c.Cost.ID != "ecoin" || c.Cost.Kind != "Ecoin" {
			t.Fatalf("Page_IAP commodity %s cost=%+v, want original ECoin", c.ID, c.Cost)
		}
	}
}
