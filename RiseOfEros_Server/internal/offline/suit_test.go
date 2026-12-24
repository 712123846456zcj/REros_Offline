package offline

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

type suitPay struct {
	id    string
	kind  string
	count uint64
}

// suitUpgradeReq 构造 UpgradeRequest：{2: SrcLv, 1: SrcExp, 3: repeated Payment}。
func suitUpgradeReq(srcLv, srcExp uint64, pays ...suitPay) []byte {
	var b []byte
	if srcExp > 0 {
		b = pbwire.AppendUvarint(b, 1, srcExp)
	}
	if srcLv > 0 {
		b = pbwire.AppendUvarint(b, 2, srcLv)
	}
	for _, p := range pays {
		msg := pbwire.AppendBytes(nil, 1, []byte(p.id))
		msg = pbwire.AppendBytes(msg, 2, []byte(p.kind))
		if p.count > 0 {
			msg = pbwire.AppendUvarint(msg, 3, p.count)
		}
		b = pbwire.AppendBytes(b, 3, msg)
	}
	return b
}

// suitCustomOf 在模块 5 中找 suitID 的实例，返回 ownedState。
func suitCustomOf(t *testing.T, login []byte, suitID string) []byte {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, module, err := loginModule(blocks, 5)
	if err != nil || idx < 0 {
		t.Fatalf("battle suit module missing: %v", err)
	}
	_, state, ok := lookupSuitEntry(module, suitID)
	if !ok {
		t.Fatalf("suit %q not in module 5", suitID)
	}
	return state
}

func TestBattleSuitUpgradeApi(t *testing.T) {
	s := gachaFixture(t)
	login, _, err := GiveItem(s.loginBody, "exp_suit_0", "BattleSuitExp", 100)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	before := itemCountOf(t, s.loginBody, "exp_suit_0")

	delta, status, err := s.commitBattleSuitUpgradeLocked("suit_Ines_3",
		suitUpgradeReq(1, 0, suitPay{"exp_suit_0", "BattleSuitExp", 12}), 1700000000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("upgrade failed status=%d err=%v", status, err)
	}
	// 12 × 500 = 6000 总经验：level2=2762, level3=5694 → Lv3，级内 306。
	state := suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if lv := suitCustomDataValue(state, "Level"); lv != "3" {
		t.Fatalf("level = %q, want 3", lv)
	}
	if ex := suitCustomDataValue(state, "Exp"); ex != "306" {
		t.Fatalf("exp = %q, want 306", ex)
	}
	if after := itemCountOf(t, s.loginBody, "exp_suit_0"); after != before-12 {
		t.Fatalf("exp_suit_0 %d -> %d, want -12", before, after)
	}
	reg := deltaMods(t, delta)
	if reg[5] == nil {
		t.Fatal("delta missing battle suit module")
	}
	if reg[3] == nil {
		t.Fatal("delta missing inventory module")
	}
	// 未拥有战装
	if _, st, _ := s.commitBattleSuitUpgradeLocked("suit_Nope_1",
		suitUpgradeReq(1, 0, suitPay{"exp_suit_0", "BattleSuitExp", 1}), 1700000000); st != http.StatusNotFound {
		t.Fatalf("unknown suit status = %d, want 404", st)
	}
	// 库存不足
	if _, st, _ := s.commitBattleSuitUpgradeLocked("suit_Ines_3",
		suitUpgradeReq(3, 306, suitPay{"exp_suit_0", "BattleSuitExp", 100000}), 1700000000); st != http.StatusConflict {
		t.Fatalf("insufficient status = %d, want 409", st)
	}
}

func TestBattleSuitUpgradeRoute(t *testing.T) {
	s := gachaFixture(t)
	login, _, err := GiveItem(s.loginBody, "exp_suit_0", "BattleSuitExp", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = login
	body := suitUpgradeReq(1, 0, suitPay{"exp_suit_0", "BattleSuitExp", 2})
	req := httptest.NewRequest(http.MethodPost, "/player/battle_suit/suit_Ines_3/upgrade", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.handleBattleSuit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("route status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("route returned empty body")
	}
	// 未实现的操作保持 200 空响应
	req2 := httptest.NewRequest(http.MethodPost, "/player/battle_suit/suit_Ines_3/evolve", strings.NewReader(""))
	rec2 := httptest.NewRecorder()
	s.handleBattleSuit(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.Len() != 0 {
		t.Fatalf("unimplemented action = %d/%d bytes, want 200/0", rec2.Code, rec2.Body.Len())
	}
}
