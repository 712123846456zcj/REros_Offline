package offline

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func readShopReplay(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "player_partial_shops.proto"))
	if err != nil {
		t.Skipf("player_partial_shops.proto 缺失，跳过: %v", err)
	}
	return b
}

func assertShopPageTimesPermanent(t *testing.T, pageBody []byte) {
	t.Helper()
	dur := shopPermanentDuration()
	if got := gachaBytes(pageBody, 2); !bytes.Equal(got, dur) {
		t.Fatalf("page %q duration = %x, want %x", protoStringField(pageBody, 1), got, dur)
	}
	for _, f := range mustFields(pageBody) {
		if f.Num == 4 && f.Wire == 2 {
			// 商品 #5 为时限；商品内容 (#6/#7/#11) 不做要求但须存在。
			if got := gachaBytes(f.Data, 5); !bytes.Equal(got, dur) {
				t.Fatalf("commodity %q duration = %x, want %x", protoStringField(f.Data, 1), got, dur)
			}
		}
	}
}

func assertShopModuleTimesPermanent(t *testing.T, module []byte) int {
	t.Helper()
	expireFound := false
	for _, f := range mustFields(module) {
		if f.Num == 2 && f.Wire == 0 {
			expireFound = true
			if f.Var != shopPermanentEnd {
				t.Fatalf("Shops.ExpireAt = %d, want %d", f.Var, shopPermanentEnd)
			}
		}
	}
	if !expireFound {
		t.Fatalf("Shops.ExpireAt missing")
	}
	pages := 0
	for _, entry := range gachaEntriesOf(module) {
		shop := gachaBytes(entry.Data, 2)
		if len(shop) == 0 {
			continue
		}
		for _, pf := range mustFields(shop) {
			if pf.Num != 2 || pf.Wire != 2 {
				continue
			}
			body := gachaBytes(pf.Data, 2)
			if len(body) == 0 || protoStringField(pf.Data, 1) != protoStringField(body, 1) {
				continue
			}
			assertShopPageTimesPermanent(t, body)
			pages++
		}
	}
	return pages
}

// shopPageWithoutTimes 去掉页 #2 时限与商品 #5 时限，用于比较时限改写前后内容是否一致。
func shopPageWithoutTimes(t *testing.T, body []byte) []byte {
	t.Helper()
	var out []byte
	for _, f := range mustFields(body) {
		if f.Num == 2 && f.Wire == 2 {
			continue
		}
		if f.Num == 4 && f.Wire == 2 {
			var commodity []byte
			for _, cf := range mustFields(f.Data) {
				if cf.Num == 5 && cf.Wire == 2 {
					continue
				}
				commodity = appendRawField(commodity, cf)
			}
			out = pbwire.AppendBytes(out, 4, commodity)
			continue
		}
		out = appendRawField(out, f)
	}
	return out
}

func appendRawField(b []byte, f pbwire.Field) []byte {
	switch f.Wire {
	case 0:
		return pbwire.AppendUvarint(b, f.Num, f.Var)
	case 1:
		return pbwire.AppendFixed64(b, f.Num, f.Fixed)
	case 2:
		return pbwire.AppendBytes(b, f.Num, f.Data)
	case 5:
		return pbwire.AppendFixed32(b, f.Num, f.Fixed)
	}
	return b
}

func shopModuleForTest(t *testing.T, raw []byte, loginShape bool) []byte {
	t.Helper()
	if loginShape {
		_, blk2, err := splitBlk2(raw)
		if err != nil {
			t.Fatalf("split login: %v", err)
		}
		_, _, mod, err := loginModule(blk2, 17)
		if err != nil {
			t.Fatalf("login module 17: %v", err)
		}
		if len(mod) == 0 {
			t.Fatal("login module 17 missing")
		}
		return mod
	}
	block := gachaBytes(raw, 2)
	mod := gachaBytes(block, 17)
	if len(mod) == 0 {
		t.Fatal("shops module 17 missing")
	}
	return mod
}

func TestApplyPermanentShopTimesVipPage1(t *testing.T) {
	raw := readShopReplay(t)
	rawPage := findShopPageBody(raw, "Page_VipPage1")
	if rawPage == nil {
		t.Fatal("source Page_VipPage1 missing")
	}
	// 原始快照确实含过期时限（1798426800 / 1798772400），否则测试无意义。
	if bytes.Equal(gachaBytes(rawPage, 2), shopPermanentDuration()) {
		// 页级时限本来可能是长期；商品级必须能验证到改写。
		foundExpired := false
		for _, f := range mustFields(rawPage) {
			if f.Num == 4 && f.Wire == 2 && !bytes.Equal(gachaBytes(f.Data, 5), shopPermanentDuration()) {
				foundExpired = true
			}
		}
		if !foundExpired {
			t.Fatal("source Page_VipPage1 has no expiring commodity")
		}
	}

	out := applyPermanentShopTimes(raw)
	page := findShopPageBody(out, "Page_VipPage1")
	if page == nil {
		t.Fatal("output Page_VipPage1 missing")
	}
	coms := parseShopCommodities(page)
	orig := parseShopCommodities(rawPage)
	if len(coms) != 16 || len(coms) != len(orig) {
		t.Fatalf("Page_VipPage1 commodities = %d (orig %d), want 16", len(coms), len(orig))
	}
	for i := range coms {
		if coms[i].ID != orig[i].ID || coms[i].Cost != orig[i].Cost || coms[i].Reward != orig[i].Reward || len(coms[i].Rewards) != len(orig[i].Rewards) {
			t.Fatalf("commodity %d content changed: %+v -> %+v", i, orig[i], coms[i])
		}
	}
	assertShopPageTimesPermanent(t, page)

	// 幂等
	out2 := applyPermanentShopTimes(out)
	if !bytes.Equal(out2, out) {
		t.Fatal("applyPermanentShopTimes not idempotent")
	}
}

func TestApplyPermanentShopTimesAllPages(t *testing.T) {
	raw := readShopReplay(t)
	out := applyPermanentShopTimes(raw)
	module := shopModuleForTest(t, out, false)
	pages := assertShopModuleTimesPermanent(t, module)
	if pages < 208 {
		t.Fatalf("permanent shop pages = %d, want >= 208", pages)
	}
	// 原始快照中确实存在非永久页（Page_VipPage1 等 12 页），验证改写不是空操作。
	rawModule := shopModuleForTest(t, raw, false)
	if bytes.Equal(rawModule, module) {
		t.Fatal("module 17 unchanged after permanent projection")
	}
}

func TestApplyPermanentShopLoginTimes(t *testing.T) {
	login := readReplayLogin(t)
	out := applyPermanentShopLoginTimes(login)
	module := shopModuleForTest(t, out, true)
	pages := assertShopModuleTimesPermanent(t, module)
	if pages == 0 {
		t.Fatal("login module 17 has no shop pages")
	}
	page := findShopPageBody(out, "Page_VipPage1")
	if page == nil {
		t.Fatal("login Page_VipPage1 missing")
	}
	assertShopPageTimesPermanent(t, page)
	if out2 := applyPermanentShopLoginTimes(out); !bytes.Equal(out2, out) {
		t.Fatal("applyPermanentShopLoginTimes not idempotent")
	}
}

func TestShopEndpointsPermanentTimesWithLocalPacks(t *testing.T) {
	s := shopFixture(t)
	if err := s.configureOfflinePacks(packExample); err != nil {
		t.Fatal(err)
	}
	login := dailyCall(t, s, "POST", "/login", nil, 200)
	partial := dailyCall(t, s, "GET", "/player/partial?proj=shops", nil, 200)
	for _, tc := range []struct {
		name  string
		raw   []byte
		login bool
	}{
		{"login", login, true},
		{"shops", partial, false},
	} {
		module := shopModuleForTest(t, tc.raw, tc.login)
		if pages := assertShopModuleTimesPermanent(t, module); pages == 0 {
			t.Fatalf("%s: no permanent shop pages", tc.name)
		}
		page := findShopPageBody(tc.raw, "Page_VipPage1")
		if page == nil {
			t.Fatalf("%s: Page_VipPage1 missing", tc.name)
		}
		assertShopPageTimesPermanent(t, page)
		// 本地礼包投影页在两条响应里都必须保留本地商品且时限永久。
		packPage := findShopPageBody(tc.raw, "Page_PPack_ResidentGlobal")
		if packPage == nil {
			t.Fatalf("%s: Page_PPack_ResidentGlobal missing", tc.name)
		}
		assertShopPageTimesPermanent(t, packPage)
		if got := len(parseShopCommodities(packPage)); got < 70 {
			t.Fatalf("%s: local pack page commodities = %d, want >= 70", tc.name, got)
		}
		if !bytes.Contains(tc.raw, []byte(localPackPrefix)) {
			t.Fatalf("%s: local pack overlay missing", tc.name)
		}
	}
}
