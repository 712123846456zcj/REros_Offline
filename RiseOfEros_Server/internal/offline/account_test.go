package offline

import "testing"

func inventoryHas(t *testing.T, login []byte, id string) bool {
	t.Helper()
	inv, err := Inventory(login)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range inv {
		if it.ID == id {
			return true
		}
	}
	return false
}

// TestGiveItemDropsZeroCountEntry 背包条目减到 0 时整条删除，且对不存在的物品用负增量不会新建空条目。
func TestGiveItemDropsZeroCountEntry(t *testing.T) {
	s := shopFixture(t)
	login, _, err := GiveItem(s.loginBody, "gm_marker_item", "Special", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	if got := itemCountOf(t, s.loginBody, "gm_marker_item"); got != 5 {
		t.Fatalf("count after grant = %d, want 5", got)
	}
	login, _, err = GiveItem(s.loginBody, "gm_marker_item", "Special", -5)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	if inventoryHas(t, s.loginBody, "gm_marker_item") {
		t.Fatalf("zero-count entry should be removed from inventory")
	}
	login, _, err = GiveItem(s.loginBody, "gm_never_had", "Special", -3)
	if err != nil {
		t.Fatal(err)
	}
	if inventoryHas(t, login, "gm_never_had") {
		t.Fatalf("negative delta on missing item must not create an entry")
	}
}

// TestPruneInventoryLeftovers 启动迁移删除 ProductNode 壳条目，保留正常物品，且幂等。
func TestPruneInventoryLeftovers(t *testing.T) {
	s := shopFixture(t)
	login, _, err := GiveItem(s.loginBody, "Vip_Reward17", "ProductNode", 1)
	if err != nil {
		t.Fatal(err)
	}
	if login, _, err = GiveItem(login, "gm_keep_item", "Special", 2); err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	if !inventoryHas(t, s.loginBody, "Vip_Reward17") {
		t.Fatal("fixture should contain the ProductNode shell")
	}
	n, err := s.PruneInventoryLeftovers()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned = %d, want 1", n)
	}
	if inventoryHas(t, s.loginBody, "Vip_Reward17") {
		t.Fatal("ProductNode shell still in inventory")
	}
	if !inventoryHas(t, s.loginBody, "gm_keep_item") {
		t.Fatal("normal item should be kept")
	}
	if n, err := s.PruneInventoryLeftovers(); err != nil || n != 0 {
		t.Fatalf("second prune n=%d err=%v, want 0/nil", n, err)
	}
}
