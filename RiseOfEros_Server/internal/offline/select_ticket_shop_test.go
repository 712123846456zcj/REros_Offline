package offline

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func selectTicketSKU(ticketID string) string {
	return selectTicketSKUPrefix + strings.TrimPrefix(ticketID, "gacha_ticket_")
}

func selectTicketCheckString(ticketID string) string {
	return fmt.Sprintf("GachaTicket%s1-Gemgem180--1--1-0-0", ticketID)
}

// loadSelectTicketFixture 在 gachaFixture 基础上加载真实商店回放并做精选契约投影。
func loadSelectTicketFixture(t *testing.T) *Server {
	t.Helper()
	s := gachaFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "player_partial_shops.proto"))
	if err != nil {
		t.Skipf("player_partial_shops.proto 缺失，跳过: %v", err)
	}
	s.partialShopsBody = appendSelectTicketCommodities(raw)
	return s
}

// TestNewProjectsSelectTicketShop 验证 New() 加载商店回放时自动完成精选契约投影。
func TestNewProjectsSelectTicketShop(t *testing.T) {
	dir := t.TempDir()
	replay := filepath.Join(dir, "replay")
	if err := os.MkdirAll(replay, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login.proto", "player_partial_shops.proto"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", name))
		if err != nil {
			t.Skipf("data/replay/%s 缺失，跳过", name)
		}
		if err := os.WriteFile(filepath.Join(replay, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	lp := findShopPageBody(s.partialShopsBody, "Page_GachaTicket")
	if lp == nil || len(parseShopCommodities(lp)) != 3+len(selectTicketIDs) {
		t.Fatalf("New() partialShopsBody missing select tickets: %d", len(parseShopCommodities(lp)))
	}
}

func TestSelectTicketShopProjection(t *testing.T) {
	s := loadSelectTicketFixture(t)
	page := findShopPageBody(s.partialShopsBody, "Page_GachaTicket")
	if page == nil {
		t.Fatal("Page_GachaTicket missing from partial shops")
	}
	coms := parseShopCommodities(page)
	if len(coms) != 3+len(selectTicketIDs) {
		t.Fatalf("Page_GachaTicket commodities=%d, want %d", len(coms), 3+len(selectTicketIDs))
	}
	byID := map[string]shopCommodity{}
	for _, c := range coms {
		byID[c.ID] = c
	}
	for _, id := range selectTicketIDs {
		sku := selectTicketSKU(id)
		c, ok := byID[sku]
		if !ok {
			t.Fatalf("select ticket commodity %s missing", sku)
		}
		if c.Cost.ID != "gem" || c.Cost.Kind != "Gem" || c.Cost.Count != 180 {
			t.Fatalf("%s cost=%+v, want gem/Gem/180", sku, c.Cost)
		}
		if c.Reward.ID != id || c.Reward.Kind != "GachaTicket" || c.Reward.Count != 1 {
			t.Fatalf("%s reward=%+v, want %s/GachaTicket/1", sku, c.Reward, id)
		}
		if len(c.Rewards) != 1 || c.Rewards[0] != c.Reward {
			t.Fatalf("%s #7 rewards=%+v, want reward copy", sku, c.Rewards)
		}
		if c.Check != selectTicketCheckString(id) {
			t.Fatalf("%s check=%q, want %q", sku, c.Check, selectTicketCheckString(id))
		}
	}
	// 原始 3 个契约仍在。
	for _, id := range []string{"Resource_Resident_1_BattleSuitTicket", "Resource_Resident_1_ResidentTicket", "Resource_Resident_1_ArtifactTicket"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("original commodity %s missing", id)
		}
	}
	// 元数据含精选契约名称。
	raw := findShopCommodityRaw(page, selectTicketSKU("gacha_ticket_GachaEvent313"))
	if raw == nil || !bytes.Contains(gachaBytes(raw, 11), []byte("羁绊契约(精选)")) {
		t.Fatal("select ticket meta missing 羁绊契约(精选) name")
	}
	// 幂等：再次投影字节不变。
	again := appendSelectTicketCommodities(s.partialShopsBody)
	if !bytes.Equal(again, s.partialShopsBody) {
		t.Fatal("appendSelectTicketCommodities is not idempotent")
	}
	// /login 投影辅助也带 19 个商品，且不改动 s.loginBody 原字节。
	loginProjected := appendSelectTicketCommoditiesToLogin(s.loginBody)
	lp := findShopPageBody(loginProjected, "Page_GachaTicket")
	if lp == nil || len(parseShopCommodities(lp)) != 3+len(selectTicketIDs) {
		t.Fatal("login projection missing select ticket commodities")
	}
	if len(parseShopCommodities(findShopPageBody(s.loginBody, "Page_GachaTicket"))) != 3 {
		t.Fatal("appendSelectTicketCommoditiesToLogin mutated base login snapshot")
	}
	// 未启用本地礼包投影时 /login 快照保持原样（既有快照零改动约定）。
	if !bytes.Equal(s.projectLoginPacks(s.loginBody), s.loginBody) {
		t.Fatal("projectLoginPacks must leave snapshot untouched without local packs")
	}
}

func TestShopBuyAllSelectTickets(t *testing.T) {
	s := loadSelectTicketFixture(t)
	gemKind, ok := gachaItemType(s, "gem")
	if !ok {
		t.Fatal("gem item type missing")
	}
	login, _, err := GiveItem(s.loginBody, "gem", gemKind, 10000)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	beforeGem := itemCountOf(t, s.loginBody, "gem")
	before := map[string]uint64{}
	for _, id := range selectTicketIDs {
		before[id] = itemCountOf(t, s.loginBody, id)
	}
	for i, id := range selectTicketIDs {
		req := pbwire.AppendBytes(nil, 1, []byte(selectTicketShopID))
		req = pbwire.AppendBytes(req, 2, []byte(selectTicketPageID))
		req = pbwire.AppendBytes(req, 3, []byte(selectTicketSKU(id)))
		req = pbwire.AppendBytes(req, 4, []byte(selectTicketCheckString(id)))
		req = pbwire.AppendUvarint(req, 5, 1)
		if _, status, err := s.commitShopBuyLocked(req, uint64(1766500000+i)); err != nil || status != 200 {
			t.Fatalf("buy %s: status=%d err=%v", id, status, err)
		}
		if got := itemCountOf(t, s.loginBody, id); got != before[id]+1 {
			t.Fatalf("%s count=%d, want %d", id, got, before[id]+1)
		}
	}
	if got, want := itemCountOf(t, s.loginBody, "gem"), beforeGem-uint64(180*len(selectTicketIDs)); got != want {
		t.Fatalf("gem after buys=%d, want %d", got, want)
	}
	// 校验串不匹配被拒。
	req := pbwire.AppendBytes(nil, 1, []byte(selectTicketShopID))
	req = pbwire.AppendBytes(req, 2, []byte(selectTicketPageID))
	req = pbwire.AppendBytes(req, 3, []byte(selectTicketSKU("gacha_ticket_GachaEvent313")))
	req = pbwire.AppendBytes(req, 4, []byte("bad-check"))
	if _, status, _ := s.commitShopBuyLocked(req, 1766501000); status != 400 {
		t.Fatalf("bad check status=%d, want 400", status)
	}
}
