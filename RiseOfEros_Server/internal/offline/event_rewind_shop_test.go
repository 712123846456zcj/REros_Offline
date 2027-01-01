package offline

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// 回忆沙漏（eventrewindunlockkey）上架资源商店 Page_Gem：
// 投影幂等、商品可解析、用 gem 购买后扣款并发放 UnlockKey 堆叠道具。
func TestShopPageGemSellsEventRewindKey(t *testing.T) {
	s := shopFixture(t)
	s.partialShopsBody = appendEventRewindShopExtra(s.partialShopsBody)
	if again := appendEventRewindShopExtra(s.partialShopsBody); !bytes.Equal(again, s.partialShopsBody) {
		t.Fatal("appendEventRewindShopExtra is not idempotent")
	}
	page := findShopPageBody(s.partialShopsBody, rewindKeyPageID)
	if page == nil {
		t.Fatalf("%s missing", rewindKeyPageID)
	}
	var extra *shopCommodity
	for _, c := range parseShopCommodities(page) {
		if c.ID == rewindKeyCommodityID {
			cc := c
			extra = &cc
		}
	}
	if extra == nil {
		t.Fatalf("%s missing in %s", rewindKeyCommodityID, rewindKeyPageID)
	}
	if extra.Check != "UnlockKeyeventrewindunlockkey1-Gemgem100--1--1-0-0" {
		t.Fatalf("check = %q", extra.Check)
	}
	if extra.Cost.ID != "gem" || extra.Cost.Kind != "Gem" || extra.Cost.Count != rewindKeyPrice {
		t.Fatalf("cost = %+v", extra.Cost)
	}
	rewards := extra.grantItems()
	if len(rewards) != 1 || rewards[0].ID != rewindKeyItemID || rewards[0].Kind != rewindKeyItemKind || rewards[0].Count != 1 {
		t.Fatalf("rewards = %+v", rewards)
	}

	login, _, err := GiveItem(s.loginBody, "gem", "Gem", 250)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	beforeGem := itemCountOf(t, s.loginBody, "gem")
	beforeKey := itemCountOf(t, s.loginBody, rewindKeyItemID)
	req := shopBuyReq("Shop_IAP", rewindKeyPageID, extra.ID, extra.Check, 1)
	delta, status, err := s.commitShopBuyLocked(req, 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("buy rewind key status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeGem-rewindKeyPrice {
		t.Fatalf("gem = %d, want %d", got, beforeGem-rewindKeyPrice)
	}
	if got := itemCountOf(t, s.loginBody, rewindKeyItemID); got != beforeKey+1 {
		t.Fatalf("%s count = %d, want %d", rewindKeyItemID, got, beforeKey+1)
	}
	if len(gainItemRecords(t, delta)) == 0 {
		t.Fatal("no GainItemEvent record for rewind key")
	}
	// 新道具在登录包里必须带正确的 kind，客户端才能按 UnlockKey 归类。
	if !strings.Contains(string(s.loginBody), rewindKeyItemKind) {
		t.Fatalf("login missing kind %s after grant", rewindKeyItemKind)
	}
}
