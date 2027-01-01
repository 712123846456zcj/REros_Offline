package offline

import (
	"bytes"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// shopBuyLC029Req 是客户端点兑换箱「使用」（选择 suit_Kart_8）时的真实 171B 请求。
const shopBuyLC029Req = "0a0c53686f705f566f7563686572121a506167655f426174746c65537569745f47616368614c433032391a2b566f75636865725f426174746c65537569745f47616368614c433032395f315f737569745f4b6172745f382250426174746c6553756974737569745f4b6172745f38312d566f7563686572426174746c6553756974566f75636865725f426174746c65537569745f47616368614c43303239312d2d312d2d312d302d302801"

func shopFixture(t *testing.T) *Server {
	t.Helper()
	s := gachaFixture(t)
	b, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "player_partial_shops.proto"))
	if err != nil {
		t.Skipf("player_partial_shops.proto 缺失，跳过: %v", err)
	}
	s.partialShopsBody = appendOutfitShopExtra(b)
	return s
}

func suitEntries(t *testing.T, login []byte, suitID string) int {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	_, _, module, err := loginModule(blocks, 5)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range gachaEntriesOf(module) {
		if protoStringField(e.Data, 1) == suitID {
			n++
		}
	}
	return n
}

func TestShopBuyVoucherGrantsSuit(t *testing.T) {
	s := shopFixture(t)
	login, _, err := GiveItem(s.loginBody, "Voucher_BattleSuit_GachaLC029", "VoucherBattleSuit", 2)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	req, err := hex.DecodeString(shopBuyLC029Req)
	if err != nil {
		t.Fatal(err)
	}
	// 解析侧自检：页/商品/校验串都要能解出来。
	if page := findShopPageBody(s.partialShopsBody, "Page_BattleSuit_GachaLC029"); page == nil {
		t.Fatal("shop page Page_BattleSuit_GachaLC029 not found")
	}
	if got := len(parseShopCommodities(findShopPageBody(s.partialShopsBody, "Page_BattleSuit_GachaLC029"))); got < 50 {
		t.Fatalf("commodities = %d, want >= 50", got)
	}

	delta, status, err := s.commitShopBuyLocked(req, 1766500000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("shop buy status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "Voucher_BattleSuit_GachaLC029"); got != 1 {
		t.Fatalf("voucher after buy = %d, want 1", got)
	}
	if got := suitEntries(t, s.loginBody, "suit_Kart_8"); got != 1 {
		t.Fatalf("suit_Kart_8 entries = %d, want 1", got)
	}
	if !bytes.Contains(delta, []byte("suit_Kart_8")) {
		t.Fatal("delta missing reward record for suit_Kart_8")
	}
	// delta 顶层：#1 → #4（GainItemEvent）奖励组；#2 模块里含模块 5。
	if ev := gachaBytes(gachaBytes(delta, 1), 4); len(ev) == 0 || len(gainItemRecords(t, delta)) == 0 {
		t.Fatal("delta has no GainItemEvent reward records")
	}
	_, blocks, _ := splitBlk2(s.loginBody)
	if idx, _, _, _ := loginModule(blocks, 5); idx < 0 {
		t.Fatal("battle suit module missing after buy")
	}

	// 再买一次同一角色：凭证扣光，不产生重复套装条目。
	delta2, status, err := s.commitShopBuyLocked(req, 1766500100)
	if err != nil || status != http.StatusOK {
		t.Fatalf("second buy status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "Voucher_BattleSuit_GachaLC029"); got != 0 {
		t.Fatalf("voucher after second buy = %d, want 0", got)
	}
	if got := suitEntries(t, s.loginBody, "suit_Kart_8"); got != 1 {
		t.Fatalf("suit_Kart_8 entries after duplicate buy = %d, want 1", got)
	}
	if len(delta2) == 0 {
		t.Fatal("second buy returned empty delta")
	}
	if got := invCount(t, s.loginBody, "energy_suit_Kart_8"); got != 10 {
		t.Fatalf("suit inscription after second buy = %d, want 10", got)
	}
	// 凭证用完：第三次买 409。
	if _, status, err := s.commitShopBuyLocked(req, 1766500200); err == nil || status != http.StatusConflict {
		t.Fatalf("third buy status=%d err=%v, want 409", status, err)
	}
}

func TestShopBuyRejectsBadRequests(t *testing.T) {
	s := shopFixture(t)
	login, _, err := GiveItem(s.loginBody, "Voucher_BattleSuit_GachaLC029", "VoucherBattleSuit", 1)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	req, _ := hex.DecodeString(shopBuyLC029Req)

	// 篡改校验串（#4）→ 400。
	bad := append([]byte(nil), req...)
	bad[len(bad)-3] ^= 0x01
	if _, status, err := s.commitShopBuyLocked(bad, 1); err == nil || status != http.StatusBadRequest {
		t.Fatalf("tampered check status=%d err=%v, want 400", status, err)
	}
	// 未知页 → 501。
	unknown := pbwire.AppendBytes(nil, 1, []byte("Shop_Voucher"))
	unknown = pbwire.AppendBytes(unknown, 2, []byte("Page_Not_Exist"))
	unknown = pbwire.AppendBytes(unknown, 3, []byte("x"))
	if _, status, err := s.commitShopBuyLocked(unknown, 1); err == nil || status != http.StatusNotImplemented {
		t.Fatalf("unknown page status=%d err=%v, want 501", status, err)
	}
	// 空请求 → 400。
	if _, status, err := s.commitShopBuyLocked(nil, 1); err == nil || status != http.StatusBadRequest {
		t.Fatalf("empty request status=%d err=%v, want 400", status, err)
	}
}

// shopBuyReq 构造 POST /shop/buy 请求：{1: shopId, 2: pageId, 3: commodityId, 4: check, 5: count}。
func shopBuyReq(shopID, pageID, commodityID, check string, count uint64) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(shopID))
	b = pbwire.AppendBytes(b, 2, []byte(pageID))
	b = pbwire.AppendBytes(b, 3, []byte(commodityID))
	if check != "" {
		b = pbwire.AppendBytes(b, 4, []byte(check))
	}
	return pbwire.AppendUvarint(b, 5, count)
}

// TestShopCommodityGrantItems：普通商品发 #6；礼包类（#6.Kind=="ProductNode"）发 #7 内容列表。
func TestShopCommodityGrantItems(t *testing.T) {
	s := shopFixture(t)
	// 普通商品：#6 == #7[0]，只发一个奖励。
	page := findShopPageBody(s.partialShopsBody, "Page_VipPage1")
	if page == nil {
		t.Fatal("Page_VipPage1 missing")
	}
	var normal *shopCommodity
	for _, c := range parseShopCommodities(page) {
		if c.ID == "Monthly_C3Gem_1_stamina_can_3" {
			cc := c
			normal = &cc
			break
		}
	}
	if normal == nil {
		t.Fatal("Monthly_C3Gem_1_stamina_can_3 missing")
	}
	if normal.Reward.Kind != "StaminaCan" {
		t.Fatalf("normal reward kind = %q, want StaminaCan", normal.Reward.Kind)
	}
	if got := normal.grantItems(); len(got) != 1 || got[0].ID != "stamina_can_3" || got[0].Count != 1 {
		t.Fatalf("normal grantItems = %+v", got)
	}
	// 礼包商品：Real Lv17 VIP 奖励 = gold×8000000 + stamina_can_3×22 + badge_VipLv_5×1。
	rewardPage := findShopPageBody(s.partialShopsBody, "Page_Vip_Reward")
	if rewardPage == nil {
		t.Fatal("Page_Vip_Reward missing")
	}
	var pack *shopCommodity
	for _, c := range parseShopCommodities(rewardPage) {
		if c.ID == "Vip_Reward_1_Vip_Reward17" {
			cc := c
			pack = &cc
			break
		}
	}
	if pack == nil {
		t.Fatal("Vip_Reward_1_Vip_Reward17 missing")
	}
	if pack.Reward.Kind != "ProductNode" {
		t.Fatalf("pack reward kind = %q, want ProductNode", pack.Reward.Kind)
	}
	if len(pack.Rewards) != 3 {
		t.Fatalf("pack content items = %d, want 3", len(pack.Rewards))
	}
	want := map[string]uint64{"gold": 8000000, "stamina_can_3": 22, "badge_VipLv_5": 1}
	got := pack.grantItems()
	if len(got) != len(want) {
		t.Fatalf("pack grantItems = %d items, want %d", len(got), len(want))
	}
	for _, it := range got {
		if want[it.ID] != it.Count {
			t.Fatalf("pack content %s×%d, want ×%d", it.ID, it.Count, want[it.ID])
		}
	}
}

// TestShopBuyProductNodeGrantsContents：买 VIP Lv17 特权奖励（ProductNode 礼包）应发放 #7 的全部内容，
// 不能再把礼包壳 Vip_Reward17 本身塞进背包。
func TestShopBuyProductNodeGrantsContents(t *testing.T) {
	s := shopFixture(t)
	page := findShopPageBody(s.partialShopsBody, "Page_Vip_Reward")
	if page == nil {
		t.Fatal("Page_Vip_Reward missing")
	}
	var com *shopCommodity
	for _, c := range parseShopCommodities(page) {
		if c.ID == "Vip_Reward_1_Vip_Reward17" {
			cc := c
			com = &cc
			break
		}
	}
	if com == nil {
		t.Fatal("Vip_Reward_1_Vip_Reward17 missing")
	}
	beforeGold := itemCountOf(t, s.loginBody, "gold")
	beforeStamina := itemCountOf(t, s.loginBody, "stamina_can_3")
	req := shopBuyReq("Shop_Vip_Information", "Page_Vip_Reward", "Vip_Reward_1_Vip_Reward17", com.Check, 1)

	delta, status, err := s.commitShopBuyLocked(req, 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("shop buy status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "Vip_Reward17"); got != 0 {
		t.Fatalf("ProductNode shell granted to inventory: %d", got)
	}
	if got, want := itemCountOf(t, s.loginBody, "gold"), beforeGold+8000000-com.Cost.Count; got != want {
		t.Fatalf("gold = %d, want %d", got, want)
	}
	if got, want := itemCountOf(t, s.loginBody, "stamina_can_3"), beforeStamina+22; got != want {
		t.Fatalf("stamina_can_3 = %d, want %d", got, want)
	}
	if got := itemCountOf(t, s.loginBody, "badge_VipLv_5"); got != 1 {
		t.Fatalf("badge_VipLv_5 = %d, want 1", got)
	}
	records := gainItemRecords(t, delta)
	if len(records) != 3 {
		t.Fatalf("GainItemEvent records = %d, want 3", len(records))
	}
	for _, want := range []string{"gold", "stamina_can_3", "badge_VipLv_5"} {
		if !bytes.Contains(delta, []byte(want)) {
			t.Fatalf("delta missing reward record for %s", want)
		}
	}
}

// TestShopOutfitBuyGrantsOutfit 外观商店（ShopOutfit / Page_ShopOutfit，13 条商品）：
// 成本是外观币 outfitcoin（Kind Outfitcoin），奖励是 Outfit 类物品（如 Lynn_7_outfit1）。
func TestShopOutfitBuyGrantsOutfit(t *testing.T) {
	s := shopFixture(t)
	page := findShopPageBody(s.partialShopsBody, "Page_ShopOutfit")
	if page == nil {
		t.Fatal("Page_ShopOutfit missing")
	}
	coms := parseShopCommodities(page)
	if len(coms) != 13 {
		t.Fatalf("Page_ShopOutfit commodities = %d, want 13 (12 captured + offline amano extra)", len(coms))
	}
	var extra *shopCommodity
	for _, c := range coms {
		if c.ID == outfitExtraCommodityID {
			cc := c
			extra = &cc
		}
	}
	if extra == nil || extra.Cost.ID != "outfitcoin" || extra.Cost.Count != outfitExtraCost ||
		extra.Reward.ID != outfitExtraItemID || extra.Reward.Kind != "Outfit" {
		t.Fatalf("offline outfit commodity = %+v", extra)
	}
	var com *shopCommodity
	for _, c := range coms {
		if c.ID == "ShopOutfit_Lynn_7_outfit1" {
			cc := c
			com = &cc
			break
		}
	}
	if com == nil {
		t.Fatal("ShopOutfit_Lynn_7_outfit1 missing")
	}
	if com.Cost.ID != "outfitcoin" || com.Cost.Kind != "Outfitcoin" || com.Cost.Count != 7 {
		t.Fatalf("cost = %+v, want outfitcoin/Outfitcoin/7", com.Cost)
	}
	if com.Reward.ID != "Lynn_7_outfit1" || com.Reward.Kind != "Outfit" || com.Reward.Count != 1 {
		t.Fatalf("reward = %+v, want Lynn_7_outfit1/Outfit/1", com.Reward)
	}

	login, _, err := GiveItem(s.loginBody, "outfitcoin", "Outfitcoin", 20)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	beforeCoin := itemCountOf(t, s.loginBody, "outfitcoin")
	beforeOutfit := itemCountOf(t, s.loginBody, "Lynn_7_outfit1")

	req := shopBuyReq("ShopOutfit", "Page_ShopOutfit", com.ID, com.Check, 1)
	delta, status, err := s.commitShopBuyLocked(req, 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("shop buy status=%d err=%v", status, err)
	}
	if got, want := itemCountOf(t, s.loginBody, "outfitcoin"), beforeCoin-7; got != want {
		t.Fatalf("outfitcoin = %d, want %d", got, want)
	}
	if got, want := itemCountOf(t, s.loginBody, "Lynn_7_outfit1"), beforeOutfit+1; got != want {
		t.Fatalf("Lynn_7_outfit1 = %d, want %d", got, want)
	}
	records := gainItemRecords(t, delta)
	if len(records) != 1 || !bytes.Contains(records[0], []byte("Lynn_7_outfit1")) {
		t.Fatalf("GainItemEvent records = %d, want 1 record for Lynn_7_outfit1", len(records))
	}

	// 外观币不足：20-7=13，再买一次 7 后剩 6，第三次要 409 Conflict。
	if _, status, err := s.commitShopBuyLocked(req, 1766600000); err != nil || status != http.StatusOK {
		t.Fatalf("buy #2 status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "outfitcoin"); got != 6 {
		t.Fatalf("outfitcoin after 2 buys = %d, want 6", got)
	}
	if _, status, err := s.commitShopBuyLocked(req, 1766600000); err == nil || status != http.StatusConflict {
		t.Fatalf("buy with insufficient outfitcoin status=%d err=%v, want 409", status, err)
	}
}

// 离线补充的第 13 件外观 amano_1_outfit1（朱弦圣谕）可按 3 外观币购买，
// 并写入外观实例模块 50；重复应用投影不会重复追加商品。
func TestShopOutfitBuysOfflineAmanoExtra(t *testing.T) {
	s := shopFixture(t)
	if again := appendOutfitShopExtra(s.partialShopsBody); !bytes.Equal(again, s.partialShopsBody) {
		t.Fatal("appendOutfitShopExtra is not idempotent")
	}
	page := findShopPageBody(s.partialShopsBody, "Page_ShopOutfit")
	if page == nil {
		t.Fatal("Page_ShopOutfit missing")
	}
	var extra *shopCommodity
	for _, c := range parseShopCommodities(page) {
		if c.ID == outfitExtraCommodityID {
			cc := c
			extra = &cc
		}
	}
	if extra == nil {
		t.Fatalf("%s missing", outfitExtraCommodityID)
	}
	if extra.Check != "Outfitamano_1_outfit11-Outfitcoinoutfitcoin3-1-1-0-0" {
		t.Fatalf("check = %q", extra.Check)
	}
	login, _, err := GiveItem(s.loginBody, "outfitcoin", "Outfitcoin", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	beforeCoin := itemCountOf(t, s.loginBody, "outfitcoin")
	beforeOwned := itemCountOf(t, s.loginBody, outfitExtraItemID)
	if beforeOwned != 0 {
		t.Fatalf("fixture already owns %s", outfitExtraItemID)
	}
	req := shopBuyReq("ShopOutfit", "Page_ShopOutfit", extra.ID, extra.Check, 1)
	delta, status, err := s.commitShopBuyLocked(req, 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("buy extra outfit status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "outfitcoin"); got != beforeCoin-outfitExtraCost {
		t.Fatalf("outfitcoin = %d, want %d", got, beforeCoin-outfitExtraCost)
	}
	if got := itemCountOf(t, s.loginBody, outfitExtraItemID); got != 1 {
		t.Fatalf("%s count = %d, want 1", outfitExtraItemID, got)
	}
	if outfit := loginModuleBlock(s.loginBody, outfitsModuleNumber); !bytes.Contains(outfit, []byte(outfitExtraItemID)) {
		t.Fatalf("module %d missing %s instance", outfitsModuleNumber, outfitExtraItemID)
	}
	if len(gainItemRecords(t, delta)) == 0 {
		t.Fatal("no GainItemEvent record for extra outfit")
	}
}

func TestShopBuyECoinRequiresOrder(t *testing.T) {
	s := shopFixture(t)
	seedGrantItem(t, s, "ecoin", "Ecoin", 200000)
	start := s.loginBody
	for _, tc := range []struct{ shop, page, sku string }{
		{"Shop_IAP", "Page_IAP", "iap_diamond5_1_1stGifts1"},
		{"Shop_Pass", "Page_PassEvent026", "PassEvent026_Basic"},
		{"Shop_Pass", "Page_PassEvent026", "PassEvent026_Premium"},
	} {
		item := findShopCommodityRaw(findShopPageBody(s.partialShopsBody, tc.page), tc.sku)
		if item == nil {
			t.Fatalf("missing catalog item %s", tc.sku)
		}
		w := passPost(s, "/shop/buy", shopBuyReq(tc.shop, tc.page, tc.sku, protoStringField(item, 13), 1))
		if w.Code != http.StatusNotImplemented || !bytes.Equal(start, s.loginBody) || s.rev != 0 {
			t.Fatalf("direct ECoin purchase %s: status=%d", tc.sku, w.Code)
		}
	}
}
