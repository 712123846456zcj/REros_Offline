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
	s.partialShopsBody = b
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
