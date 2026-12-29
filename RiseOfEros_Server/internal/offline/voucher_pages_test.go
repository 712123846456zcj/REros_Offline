package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalVoucherPagesPreserveCapturedPages(t *testing.T) {
	s := shopFixture(t)
	raw := s.partialShopsBody
	pages, err := loadLocalVoucherPages()
	if err != nil || len(pages) != 17 {
		t.Fatalf("local voucher table: pages=%d err=%v", len(pages), err)
	}
	out := appendLocalVoucherPages(raw, pages)
	if bytes.Equal(out, raw) || !bytes.Equal(out, appendLocalVoucherPages(out, pages)) {
		t.Fatal("local voucher projection is missing or not idempotent")
	}
	for _, page := range pages {
		if findShopPageBody(raw, page.id) != nil || !shopContainsPage(out, "Shop_Voucher", page.id) {
			t.Fatalf("page %s not appended under the exact shop", page.id)
		}
	}
	for _, id := range []string{"Page_BattleSuit_GachaLC029", "Page_Artifact_GachaEventArS001", "Page_Accessory_250930", passPage026, "Page_IAP"} {
		before := findShopPageBody(raw, id)
		if len(before) == 0 || !bytes.Equal(before, findShopPageBody(out, id)) {
			t.Fatalf("captured page %s changed", id)
		}
	}
	if findShopPageBody(out, "Page_BattleSuitEnergy_Character_ToKerleira") != nil {
		t.Fatal("undefined old voucher page substituted")
	}
	conflict := pages[0]
	conflict.id = "Page_BattleSuit_GachaLC029"
	if !bytes.Equal(raw, appendLocalVoucherPages(raw, []localVoucherPage{conflict})) {
		t.Fatal("captured page overwritten by fallback")
	}
}

func TestLocalVoucherProjectionAndEveryOption(t *testing.T) {
	s := shopFixture(t)
	pages, err := loadLocalVoucherPages()
	if err != nil {
		t.Fatal(err)
	}
	s.partialShopsBody = appendLocalVoucherPages(s.partialShopsBody, pages)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/player/partial?proj=shops", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("shops projection: HTTP %d", w.Code)
	}
	base := s.loginBody
	var exercised int
	for _, page := range pages {
		coms := parseShopCommodities(findShopPageBody(w.Body.Bytes(), page.id))
		if len(coms) != len(page.options) {
			t.Fatalf("page %s projected %d of %d choices", page.id, len(coms), len(page.options))
		}
		for i, com := range coms {
			want := page.options[i].reward
			t.Run(page.id+"/"+want.ID, func(t *testing.T) {
				s.loginBody = base
				seedGrantItem(t, s, page.cost.ID, page.cost.Kind, 1)
				before := invCount(t, s.loginBody, page.cost.ID)
				if com.Cost != page.cost || com.Reward != want || com.Check == "" {
					t.Fatalf("wrong voucher option: %+v", com)
				}
				owned := suitEntries(t, s.loginBody, want.ID)
				artifacts := len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 7), 7)))
				stack := invCount(t, s.loginBody, want.ID)
				delta, code, err := s.commitShopBuyLocked(shopBuyReq("Shop_Voucher", page.id, com.ID, com.Check, 1), 1766500000)
				if err != nil || code != http.StatusOK || invCount(t, s.loginBody, page.cost.ID) != before-1 || len(gainItemRecords(t, delta)) != 1 {
					t.Fatalf("exchange status=%d err=%v", code, err)
				}
				switch want.Kind {
				case "BattleSuit":
					if suitEntries(t, s.loginBody, want.ID) != 1 || owned > 1 {
						t.Fatal("missing or duplicated suit instance")
					}
				case "Artifact":
					entries := gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 7), 7))
					if len(entries) != artifacts+1 || protoStringField(gachaBytes(entries[artifacts].Data, 2), 2) != want.ID {
						t.Fatal("missing artifact instance")
					}
				case "GiftBox":
					if invCount(t, s.loginBody, want.ID) != stack+1 {
						t.Fatal("chosen set did not reach inventory")
					}
				}
			})
			exercised++
		}
	}
	if exercised != 238 {
		t.Fatalf("exercised %d options, want 238", exercised)
	}
}

func TestLocalVoucherRejectsWrongCheckAndOverspend(t *testing.T) {
	s := shopFixture(t)
	pages, err := loadLocalVoucherPages()
	if err != nil {
		t.Fatal(err)
	}
	s.partialShopsBody = appendLocalVoucherPages(s.partialShopsBody, pages)
	page := pages[0]
	com := parseShopCommodities(findShopPageBody(s.partialShopsBody, page.id))[0]
	seedGrantItem(t, s, page.cost.ID, page.cost.Kind, 1)
	before, rev := s.loginBody, s.rev
	for _, tc := range []struct {
		shop, page, item, check string
		quantity                uint64
		status                  int
	}{
		{"Shop_NotVoucher", page.id, com.ID, com.Check, 1, 400},
		{"Shop_Voucher", pages[1].id, com.ID, com.Check, 1, 400},
		{"Shop_Voucher", page.id, com.ID, "", 1, 400},
		{"Shop_Voucher", page.id, com.ID, "wrong", 1, 400},
		{"Shop_Voucher", page.id, com.ID, com.Check, 2, 409},
	} {
		w := passPost(s, "/shop/buy", shopBuyReq(tc.shop, tc.page, tc.item, tc.check, tc.quantity))
		if w.Code != tc.status || !bytes.Equal(before, s.loginBody) || rev != s.rev {
			t.Fatalf("status=%d want=%d; balance or rev changed", w.Code, tc.status)
		}
	}
}
