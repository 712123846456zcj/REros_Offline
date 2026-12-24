package offline

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// moduleOf 取 login 里某模块的 payload 字节。
func moduleOf(t *testing.T, login []byte, num int) []byte {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	_, _, payload, err := loginModule(blocks, num)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// deltaHasModule 判断 delta 的 repeated #2 模块块里是否带指定模块号。
func deltaHasModule(delta []byte, num int) bool {
	for _, f := range mustFields(delta) {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		for _, g := range mustFields(f.Data) {
			if g.Num == num && g.Wire == 2 {
				return true
			}
		}
	}
	return false
}

func TestOutfitsModuleRoundTrip(t *testing.T) {
	// key 必须是外观物品 id 本身，且 ExpireAt=-1（客户端 IsOutfitItemOwned 判 x.ExpireAt == -1）。
	inst := map[string]string{"A_outfit1": "A_outfit1", "B_outfit2": "B_outfit2"}
	mod := buildOutfitsModule(inst, 1766600000)
	got := OwnedOutfits(mod)
	if len(got) != 2 || got["A_outfit1"] != "A_outfit1" || got["B_outfit2"] != "B_outfit2" {
		t.Fatalf("OwnedOutfits = %v", got)
	}
	if !outfitsModuleNormalized(mod) {
		t.Fatalf("built module not normalized: %x", mod)
	}
	for _, e := range outfitEntriesOfModule(mod) {
		if e.Key != e.ItemID || e.ExpireAt != outfitExpireForever {
			t.Fatalf("entry = %+v, want key==itemID and ExpireAt=^uint64(0)", e)
		}
	}
	// 空实例表：replace 空消息（协议现状 \x0a\x02\x12\x00）。
	if empty := buildOutfitsModule(nil, 0); !bytes.Equal(empty, []byte{0x0a, 0x02, 0x12, 0x00}) {
		t.Fatalf("empty module = %x, want 0a021200", empty)
	}
}

func TestShopOutfitBuyAddsOutfitInstance(t *testing.T) {
	s := shopFixture(t)
	login, _, err := GiveItem(s.loginBody, "outfitcoin", "Outfitcoin", 20)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	req := shopBuyReq("ShopOutfit", "Page_ShopOutfit", "ShopOutfit_Lynn_7_outfit1",
		"OutfitLynn_7_outfit11-Outfitcoinoutfitcoin7-1-1-0-0", 1)
	delta, status, err := s.commitShopBuyLocked(req, 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("buy status=%d err=%v", status, err)
	}
	if !bytes.Contains(delta, []byte("Lynn_7_outfit1")) {
		t.Fatalf("delta missing outfit instance entry")
	}
	if !deltaHasModule(delta, outfitsModuleNumber) {
		t.Fatalf("delta missing Outfits module %d", outfitsModuleNumber)
	}
	owned := OwnedOutfits(moduleOf(t, s.loginBody, outfitsModuleNumber))
	if owned["Lynn_7_outfit1"] != "Lynn_7_outfit1" {
		t.Fatalf("owned outfits = %v, want Lynn_7_outfit1", owned)
	}
	// 再买一次：背包数量累加，但实例表不重复。
	if _, status, err := s.commitShopBuyLocked(req, 1766600000); err != nil || status != http.StatusOK {
		t.Fatalf("second buy status=%d err=%v", status, err)
	}
	owned = OwnedOutfits(moduleOf(t, s.loginBody, outfitsModuleNumber))
	n := 0
	for _, id := range owned {
		if id == "Lynn_7_outfit1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Lynn_7_outfit1 instances = %d, want 1", n)
	}
}

func TestSyncOutfitsFromInventory(t *testing.T) {
	s := shopFixture(t)
	if _, err := s.SyncOutfitsFromInventory(1766600000); err != nil {
		t.Fatal(err)
	}
	base := len(OwnedOutfits(moduleOf(t, s.loginBody, outfitsModuleNumber)))
	login, _, err := GiveItem(s.loginBody, "Kart_14_outfit1", "Outfit", 2)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	n, err := s.SyncOutfitsFromInventory(1766600000)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("SyncOutfitsFromInventory added = %d, want 1", n)
	}
	owned := OwnedOutfits(moduleOf(t, s.loginBody, outfitsModuleNumber))
	if len(owned) != base+1 || owned["Kart_14_outfit1"] != "Kart_14_outfit1" {
		t.Fatalf("owned outfits = %v", owned)
	}
	if n, err := s.SyncOutfitsFromInventory(1766600000); err != nil || n != 0 {
		t.Fatalf("second sync n=%d err=%v, want 0/nil", n, err)
	}
}

// legacyOutfitsPayload 构造旧布局（map 条目直接挂在 ItemInstanceMapDeltaUpdate.replace 字段下）。
func legacyOutfitsPayload(itemIDs map[string]string, now uint64) []byte {
	var rep []byte
	for k, v := range itemIDs {
		rep = pbwire.AppendBytes(rep, 2, outfitMapEntry(k, v, now))
	}
	return pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 2, rep))
}

func setOutfitsModuleForTest(t *testing.T, s *Server, payload []byte) {
	t.Helper()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, _, err := loginModule(blocks, outfitsModuleNumber)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err = setLoginModule(blocks, idx, outfitsModuleNumber, payload)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
}

func TestOutfitsModuleReplaceWrapper(t *testing.T) {
	mod := buildOutfitsModule(map[string]string{"A_outfit1": "A_outfit1"}, 1766600000)
	if !outfitsModuleHasReplaceWrapper(mod) {
		t.Fatalf("built module missing Replace wrapper: %x", mod)
	}
	got := OwnedOutfits(mod)
	if got["A_outfit1"] != "A_outfit1" {
		t.Fatalf("OwnedOutfits new layout = %v", got)
	}
	legacy := legacyOutfitsPayload(map[string]string{"outfit_A_outfit1": "A_outfit1"}, 1766600000)
	if outfitsModuleHasReplaceWrapper(legacy) {
		t.Fatalf("legacy layout flagged as new: %x", legacy)
	}
	if got := OwnedOutfits(legacy); got["outfit_A_outfit1"] != "A_outfit1" {
		t.Fatalf("OwnedOutfits legacy layout = %v", got)
	}
	if outfitsModuleNormalized(legacy) {
		t.Fatal("legacy payload flagged as normalized")
	}
}

func TestFixOutfitsModuleLayout(t *testing.T) {
	s := shopFixture(t)
	setOutfitsModuleForTest(t, s, legacyOutfitsPayload(map[string]string{
		"outfit_Lynn_7_outfit1": "Lynn_7_outfit1",
		"outfit_Kart_8_outfit1": "Kart_8_outfit1",
	}, 1766600000))
	if outfitsModuleHasReplaceWrapper(moduleOf(t, s.loginBody, outfitsModuleNumber)) {
		t.Fatal("legacy payload flagged as new")
	}
	n, err := s.FixOutfitsModule(1766600000)
	if err != nil || n != 2 {
		t.Fatalf("FixOutfitsModule n=%d err=%v, want 2/nil", n, err)
	}
	fixed := moduleOf(t, s.loginBody, outfitsModuleNumber)
	if !outfitsModuleHasReplaceWrapper(fixed) || !outfitsModuleNormalized(fixed) {
		t.Fatalf("module not normalized after fix: %x", fixed)
	}
	owned := OwnedOutfits(fixed)
	if owned["Lynn_7_outfit1"] != "Lynn_7_outfit1" || owned["Kart_8_outfit1"] != "Kart_8_outfit1" {
		t.Fatalf("owned after fix = %v", owned)
	}
	if n2, err := s.FixOutfitsModule(1766600000); err != nil || n2 != 0 {
		t.Fatalf("second FixOutfitsModule n=%d err=%v, want 0/nil", n2, err)
	}
}
