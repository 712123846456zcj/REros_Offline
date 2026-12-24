package offline

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// readReplayLogin 读回放原件 login.proto（未经 VIP 改写）。
func readReplayLogin(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if err != nil {
		t.Skipf("replay login.proto 不可读，跳过: %v", err)
	}
	return b
}

func TestProfileVipRoundTrip(t *testing.T) {
	login := readReplayLogin(t)
	_, blk2, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, profile, err := loginModule(blk2, 2)
	if err != nil || idx < 0 {
		t.Fatalf("profile module missing: %v", err)
	}
	got := parseProfileVip(profile)
	if got.level == 0 {
		t.Fatalf("replay profile vip level = 0, want >0")
	}
	mod := setProfileVip(profile, 9, 15123)
	if lv, exp := func() (uint64, uint64) { v := parseProfileVip(mod); return v.level, v.exp }(); lv != 9 || exp != 15123 {
		t.Fatalf("round trip = %d/%d, want 9/15123", lv, exp)
	}
}

func TestApplyStartVipSetsLevel17(t *testing.T) {
	login := readReplayLogin(t)
	// 回放里档案 #12 是 {1:1}（VIP 1 / 0 EXP）。
	if lv, exp := ProfileVip(login); lv == 0 && exp == 0 {
		t.Fatal("replay login has no vip field")
	}
	out, changed := applyStartVip(login)
	if !changed {
		t.Fatal("applyStartVip: changed = false, want true")
	}
	lv, exp := ProfileVip(out)
	if lv != StartVipLevel || exp != StartVipExp {
		t.Fatalf("vip = %d/%d, want %d/%d", lv, exp, StartVipLevel, StartVipExp)
	}
	// 其余模块字节必须保持不变：只允许档案模块（模块 2）里的 #12 变。
	_, before, _ := splitBlk2(login)
	_, after, _ := splitBlk2(out)
	if len(before) != len(after) {
		t.Fatalf("block count %d -> %d", len(before), len(after))
	}
	pIdx, _, _, _ := loginModule(before, 2)
	for i := range before {
		if i == pIdx {
			continue
		}
		if !bytes.Equal(before[i].Data, after[i].Data) {
			t.Fatalf("block %d changed unexpectedly", i)
		}
	}
	// 档案模块除 #12 外的字段也不变。
	_, _, p0, _ := loginModule(before, 2)
	_, _, p1, _ := loginModule(after, 2)
	strip := func(mod []byte) []byte {
		var b []byte
		for _, f := range mustFields(mod) {
			if f.Num == 12 {
				continue
			}
			b = appendField(b, f)
		}
		return b
	}
	if !bytes.Equal(strip(p0), strip(p1)) {
		t.Fatal("profile fields other than #12 changed")
	}
	// 再来一次应为幂等（不再改写）。
	if out2, changed2 := applyStartVip(out); changed2 || !bytes.Equal(out2, out) {
		t.Fatal("applyStartVip not idempotent")
	}
}

func TestApplyStartVipKeepsHigher(t *testing.T) {
	login := readReplayLogin(t)
	top, blk2, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, profile, err := loginModule(blk2, 2)
	if err != nil || idx < 0 {
		t.Fatalf("profile module missing: %v", err)
	}
	blk2, err = setLoginModule(blk2, idx, 2, setProfileVip(profile, 18, 700000))
	if err != nil {
		t.Fatal(err)
	}
	higher := rebuildBlk2(top, blk2)
	if lv, exp := ProfileVip(higher); lv != 18 || exp != 700000 {
		t.Fatalf("setup vip = %d/%d", lv, exp)
	}
	out, changed := applyStartVip(higher)
	if changed {
		t.Fatal("applyStartVip changed a higher vip")
	}
	if lv, exp := ProfileVip(out); lv != 18 || exp != 700000 {
		t.Fatalf("vip = %d/%d, want 18/700000", lv, exp)
	}
}

func TestVipLevelForExp(t *testing.T) {
	s := &Server{}
	cases := []struct {
		exp  uint64
		want uint64
	}{
		{0, 1}, {99, 1}, {100, 2}, {299, 2}, {300, 3}, {1100, 4},
		{15000, 9}, {32500, 11}, {55000, 12}, {162000, 14}, {325000, 15},
		{550000, 16}, {624949, 16}, {624950, 17}, {999999, 17}, {1 << 40, 17},
	}
	for _, c := range cases {
		if got := s.VipLevelForExp(c.exp); got != c.want {
			t.Errorf("VipLevelForExp(%d) = %d, want %d", c.exp, got, c.want)
		}
	}
	if err := s.LoadVipLevels(filepath.Join("..", "..", "data", "tables", "vip_levels.csv")); err != nil {
		t.Fatalf("LoadVipLevels: %v", err)
	}
	if s.VipLevelsCount() != 17 {
		t.Fatalf("VipLevelsCount = %d, want 17", s.VipLevelsCount())
	}
	if got := s.VipLevelForExp(624950); got != 17 {
		t.Errorf("table VipLevelForExp(624950) = %d, want 17", got)
	}
}

// —— VIP 限定商品 criteriaFulfill ——

// testVipCommodity 造一条最小 Commodity：{1:id, 10:criteria(可选), 11:Meta{2:JSON}}。
func testVipCommodity(id, vipLevel, familiaLevel string, criteria *bool) []byte {
	json := `{"VipLimitedLevel":"` + vipLevel + `","FamiliaShopLevel":"` + familiaLevel + `"}`
	meta := pbwire.AppendBytes(nil, 2, []byte(json))
	c := pbwire.AppendBytes(nil, 1, []byte(id))
	if criteria != nil {
		v := uint64(0)
		if *criteria {
			v = 1
		}
		c = pbwire.AppendUvarint(c, 10, v)
	}
	return pbwire.AppendBytes(c, 11, meta)
}

// testShopPage 造一个页 body：{1:pageId, 4:Commodity×N}。
func testShopPage(pageID string, commodities ...[]byte) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(pageID))
	for _, c := range commodities {
		b = pbwire.AppendBytes(b, 4, c)
	}
	return b
}

// commodityCriteria 读商品 #10 criteriaFulfill：缺失/0 → false，1 → true。
func commodityCriteria(commodity []byte) bool {
	for _, f := range mustFields(commodity) {
		if f.Num == 10 && f.Wire == 0 {
			return f.Var == 1
		}
	}
	return false
}

// collectShopCommodities 收集 shops 投影里所有页 body 的 repeated #4 商品（页 body = #1 字符串 + 有 #4）。
func collectShopCommodities(raw []byte) [][]byte {
	var out [][]byte
	var walk func(b []byte, depth int)
	walk = func(b []byte, depth int) {
		if depth > 16 {
			return
		}
		fs, err := pbwire.Decode(b)
		if err != nil {
			return
		}
		has4, isPage := false, false
		for _, f := range fs {
			if f.Num == 1 && f.Wire == 2 {
				isPage = true
			}
			if f.Num == 4 && f.Wire == 2 {
				has4 = true
			}
		}
		if isPage && has4 {
			for _, f := range fs {
				if f.Num == 4 && f.Wire == 2 {
					out = append(out, f.Data)
				}
			}
			return
		}
		for _, f := range fs {
			if f.Wire == 2 && len(f.Data) > 1 {
				walk(f.Data, depth+1)
			}
		}
	}
	walk(raw, 0)
	return out
}

func TestShopVipLimitedLevel(t *testing.T) {
	yes := true
	cases := []struct {
		name string
		raw  []byte
		want uint64
		ok   bool
	}{
		{"vip5", testVipCommodity("c1", "5", "", &yes), 5, true},
		{"vip17", testVipCommodity("c2", "17", "", nil), 17, true},
		{"empty level", testVipCommodity("c3", "", "", nil), 0, false},
		{"familia gate", testVipCommodity("c4", "3", "2", nil), 0, false},
		{"no meta", pbwire.AppendBytes(nil, 1, []byte("c5")), 0, false},
	}
	for _, c := range cases {
		got, ok := shopVipLimitedLevel(c.raw)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: shopVipLimitedLevel = %d,%v; want %d,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestApplyShopVipCriteria(t *testing.T) {
	f := false
	limited2 := testVipCommodity("Monthly_C3Gem_1_stamina_can_3", "2", "", nil)
	limited5 := testVipCommodity("Monthly_C3Gem_1_evolve_key_SR", "5", "", &f)
	plain := pbwire.AppendUvarint(pbwire.AppendBytes(nil, 1, []byte("plain_item")), 10, 1)
	page := testShopPage("Page_VipPage1", limited2, limited5, plain)
	raw := pbwire.AppendBytes(nil, 1, page)

	out := applyShopVipCriteria(raw, 17)
	cs := collectShopCommodities(out)
	if len(cs) != 3 {
		t.Fatalf("commodities = %d, want 3", len(cs))
	}
	for i, c := range cs {
		if !commodityCriteria(c) {
			t.Errorf("vip=17 commodity[%d] criteria = false, want true", i)
		}
	}
	// 非 VIP 限定商品字节不变。
	if !bytes.Equal(cs[2], plain) {
		t.Error("non-vip commodity changed")
	}
	// VIP 等级不足时，超限商品写成 0（存在但为 false）；等级够的写 1。
	out5 := applyShopVipCriteria(raw, 3)
	cs5 := collectShopCommodities(out5)
	if !commodityCriteria(cs5[0]) {
		t.Error("vip=3: level 2 commodity criteria = false, want true")
	}
	if commodityCriteria(cs5[1]) {
		t.Error("vip=3: level 5 commodity criteria = true, want false")
	}
	if has, ok := shopVipLimitedLevel(cs5[1]); !ok || has != 5 {
		t.Errorf("vip=3: limited level lost: %d,%v", has, ok)
	}
	// 等级够的写 1。
	out6 := applyShopVipCriteria(raw, 6)
	if !commodityCriteria(collectShopCommodities(out6)[1]) {
		t.Error("vip=6: level 5 commodity criteria = false, want true")
	}
}

func TestApplyShopVipCriteriaRealReplay(t *testing.T) {
	path := filepath.Join("..", "..", "data", "replay", "player_partial_shops.proto")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("replay player_partial_shops.proto 不可读，跳过: %v", err)
	}
	before := collectShopCommodities(raw)
	if len(before) < 2000 {
		t.Fatalf("commodities = %d, want >= 2000", len(before))
	}
	out := applyShopVipCriteria(raw, StartVipLevel)
	after := collectShopCommodities(out)
	if len(after) != len(before) {
		t.Fatalf("commodities %d -> %d", len(before), len(after))
	}
	limitedCount, unlocked := 0, 0
	for i := range before {
		lvl, ok := shopVipLimitedLevel(before[i])
		if !ok {
			if !bytes.Equal(before[i], after[i]) {
				t.Fatalf("non-vip commodity[%d] changed", i)
			}
			continue
		}
		limitedCount++
		want := StartVipLevel >= lvl
		if got := commodityCriteria(after[i]); got != want {
			t.Fatalf("commodity[%d] vip level %d: criteria = %v, want %v", i, lvl, got, want)
		}
		if want {
			unlocked++
		}
	}
	if limitedCount < 50 {
		t.Fatalf("vip-limited commodities = %d, want >= 50", limitedCount)
	}
	if unlocked != limitedCount {
		t.Fatalf("unlocked = %d, want all %d", unlocked, limitedCount)
	}
	// Page_VipPage1 仍是可解析的页，16 条商品齐全且全部解锁。
	if page := findShopPageBody(out, "Page_VipPage1"); page == nil {
		t.Fatal("Page_VipPage1 missing after rewrite")
	} else if got := len(parseShopCommodities(page)); got != 16 {
		t.Fatalf("Page_VipPage1 commodities = %d, want 16", got)
	} else {
		for _, c := range collectShopCommodities(page) {
			if !commodityCriteria(c) {
				t.Fatal("Page_VipPage1 has locked commodity at vip 17")
			}
		}
	}
	// VIP 10 时：限定等级 <=10 的解锁，>10 的仍锁。
	out10 := applyShopVipCriteria(raw, 10)
	cs10 := collectShopCommodities(out10)
	for i := range before {
		lvl, ok := shopVipLimitedLevel(before[i])
		if !ok {
			continue
		}
		if got, want := commodityCriteria(cs10[i]), uint64(10) >= lvl; got != want {
			t.Fatalf("vip=10 commodity[%d] (level %d): criteria = %v, want %v", i, lvl, got, want)
		}
	}
}
