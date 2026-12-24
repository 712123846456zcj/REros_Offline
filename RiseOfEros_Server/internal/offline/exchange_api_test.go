package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// exchangeItemMsg 构造 ItemRequest{1 itemId, 2 type, 3 quantity, 4 instanceId}。
func exchangeItemMsg(id, typ string, qty uint64) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(id))
	b = pbwire.AppendBytes(b, 2, []byte(typ))
	b = pbwire.AppendUvarint(b, 3, qty)
	return pbwire.AppendBytes(b, 4, []byte(id))
}

// exchangeReqBody 构造 ItemExchangeRequest{1 exchangeId, 2 source(支付), 3 exchange(换得)}。
func exchangeReqBody(exchangeID string, pay, get []byte) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(exchangeID))
	b = pbwire.AppendBytes(b, 2, pay)
	return pbwire.AppendBytes(b, 3, get)
}

func invCount(t *testing.T, login []byte, id string) uint64 {
	t.Helper()
	inv, err := Inventory(login)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range inv {
		if it.ID == id {
			return it.Count
		}
	}
	return 0
}

func TestPlayerExchangeDiamondToGem(t *testing.T) {
	s := gachaFixture(t)
	// 回放夹具里没有神之玉条目，先发一点。
	login, _, err := GiveItem(s.loginBody, "diamond", "Diamond", 100)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	beforeDiamond := invCount(t, s.loginBody, "diamond")
	beforeGem := invCount(t, s.loginBody, "gem")
	if beforeDiamond < 2 {
		t.Fatalf("fixture diamond = %d, want >=2", beforeDiamond)
	}
	req := exchangeReqBody("Exchange",
		exchangeItemMsg("diamond", "Diamond", 2),
		exchangeItemMsg("gem", "Gem", 120))
	delta, status, err := s.commitPlayerExchangeLocked(req, 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("exchange status=%d err=%v", status, err)
	}
	if got := invCount(t, s.loginBody, "diamond"); got != beforeDiamond-2 {
		t.Fatalf("diamond = %d, want %d", got, beforeDiamond-2)
	}
	if got := invCount(t, s.loginBody, "gem"); got != beforeGem+120 {
		t.Fatalf("gem = %d, want %d", got, beforeGem+120)
	}
	// 增量里应带 GainItemEvent（gem×120）与背包模块块。
	if !bytes.Contains(delta, []byte("gem")) {
		t.Fatalf("delta missing gem gain record")
	}
	if len(mustFields(delta)) == 0 {
		t.Fatalf("delta empty")
	}
	// 比例不整除：3 神之玉 换 120 梦之晶（应为 180）→ 400。
	bad := exchangeReqBody("Exchange",
		exchangeItemMsg("diamond", "Diamond", 3),
		exchangeItemMsg("gem", "Gem", 120))
	if _, status, err := s.commitPlayerExchangeLocked(bad, 1766600000); err == nil || status != http.StatusBadRequest {
		t.Fatalf("bad ratio status=%d err=%v, want 400", status, err)
	}
	// 未知 ExchangeID → 400。
	unknown := exchangeReqBody("NoSuchExchange",
		exchangeItemMsg("diamond", "Diamond", 1),
		exchangeItemMsg("gem", "Gem", 60))
	if _, status, err := s.commitPlayerExchangeLocked(unknown, 1766600000); err == nil || status != http.StatusBadRequest {
		t.Fatalf("unknown exchange status=%d err=%v, want 400", status, err)
	}
	// 余额不足 → 409，且余额不变。
	poor := exchangeReqBody("Exchange",
		exchangeItemMsg("diamond", "Diamond", 200000),
		exchangeItemMsg("gem", "Gem", 12000000))
	if _, status, err := s.commitPlayerExchangeLocked(poor, 1766600000); err == nil || status != http.StatusConflict {
		t.Fatalf("insufficient status=%d err=%v, want 409", status, err)
	}
	if got := invCount(t, s.loginBody, "diamond"); got != beforeDiamond-2 {
		t.Fatalf("diamond after rejected = %d, want %d", got, beforeDiamond-2)
	}
}

func TestPlayerExchangeRoute(t *testing.T) {
	s := gachaFixture(t)
	login, _, err := GiveItem(s.loginBody, "diamond", "Diamond", 10)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	beforeGem := invCount(t, s.loginBody, "gem")
	body := exchangeReqBody("Exchange",
		exchangeItemMsg("diamond", "Diamond", 1),
		exchangeItemMsg("gem", "Gem", 60))
	req := httptest.NewRequest(http.MethodPost, "/player/exchange", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.handlePlayerExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("route status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("route returned empty body")
	}
	if got := invCount(t, s.loginBody, "gem"); got != beforeGem+60 {
		t.Fatalf("gem = %d, want %d", got, beforeGem+60)
	}
}
