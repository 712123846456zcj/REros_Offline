package offline

import (
	"net/http"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// gachaSelectReq 按 SetGachaSelectionsRequest 形态造请求：{1: eventId, 2: repeated {1: slot, 2: itemMsg}}。
func gachaSelectReq(poolID string, sels [][2]string) []byte {
	body := pbwire.AppendBytes(nil, 1, []byte(poolID))
	for _, s := range sels {
		entry := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(s[0])), 2, itemMsg(s[1], "BattleSuit", 1))
		body = pbwire.AppendBytes(body, 2, entry)
	}
	return body
}

func TestGachaSelectPersistsAndResolvesUP(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)

	req := gachaSelectReq("GachaEvent313", [][2]string{{"SelectPool_Placeholder_Goddess313", "suit_Keleira_6"}})
	delta, status, err := s.commitGachaSelectLocked(req)
	if err != nil || status != http.StatusOK {
		t.Fatalf("select 313: status=%d err=%v", status, err)
	}
	if len(deltaMods(t, delta)[6]) == 0 {
		t.Fatal("select delta missing module 6")
	}
	p := poolOf(t, s.loginBody, "GachaEvent313")
	if sel, ok := p.selection("SelectPool_Placeholder_Goddess313"); !ok || sel.id != "suit_Keleira_6" {
		t.Fatalf("selection not persisted: %+v ok=%v", sel, ok)
	}
	found := false
	for _, r := range p.effectiveRewards() {
		if r.id == "suit_Keleira_6" && r.kind == "BattleSuit" && r.weight > 0.014 {
			found = true
		}
	}
	if !found {
		t.Fatal("effective rewards missing resolved placeholder")
	}

	// Familia 三槽位：先全选，再只改一个槽位，其余槽位保持不变。
	req = gachaSelectReq("GachaEventFamilia", [][2]string{
		{"Select_Familia_0", "suit_Kart_2"},
		{"Select_Familia_1", "suit_Kart_4"},
		{"Select_Familia_2", "suit_Kart_6"},
	})
	if _, status, err = s.commitGachaSelectLocked(req); err != nil || status != http.StatusOK {
		t.Fatalf("select familia: status=%d err=%v", status, err)
	}
	req = gachaSelectReq("GachaEventFamilia", [][2]string{{"Select_Familia_1", "suit_Lynn_2"}})
	if _, status, err = s.commitGachaSelectLocked(req); err != nil || status != http.StatusOK {
		t.Fatalf("reselect familia: status=%d err=%v", status, err)
	}
	fp := poolOf(t, s.loginBody, "GachaEventFamilia")
	if sel, _ := fp.selection("Select_Familia_1"); sel.id != "suit_Lynn_2" {
		t.Fatalf("slot1=%q, want suit_Lynn_2", sel.id)
	}
	if sel, _ := fp.selection("Select_Familia_0"); sel.id != "suit_Kart_2" {
		t.Fatalf("slot0=%q lost after partial reselect", sel.id)
	}
	if len(fp.selectCur) != 3 {
		t.Fatalf("familia selections=%d, want 3", len(fp.selectCur))
	}

	// 非法槽位/非法物品被拒且不改存档。
	before := string(s.loginBody)
	if _, status, _ := s.commitGachaSelectLocked(gachaSelectReq("GachaEvent313", [][2]string{{"No_Such_Slot", "suit_Keleira_6"}})); status != http.StatusBadRequest {
		t.Fatalf("bad slot status=%d", status)
	}
	if _, status, _ := s.commitGachaSelectLocked(gachaSelectReq("GachaEvent313", [][2]string{{"SelectPool_Placeholder_Goddess313", "suit_Lynn_2"}})); status != http.StatusBadRequest {
		t.Fatalf("bad item status=%d", status)
	}
	if string(s.loginBody) != before {
		t.Fatal("rejected select mutated login state")
	}
}

// 选中的 UP 物品以占位行权重进入抽奖：长期频率接近 0.015。
func TestGachaSelectedUPWeight(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	if _, status, err := s.commitGachaSelectLocked(gachaSelectReq("GachaEvent313", [][2]string{{"SelectPool_Placeholder_Goddess313", "suit_Keleira_6"}})); err != nil || status != http.StatusOK {
		t.Fatalf("select: status=%d err=%v", status, err)
	}
	p := poolOf(t, s.loginBody, "GachaEvent313")
	for i := range p.promises {
		p.promises[i].remain = p.promises[i].total // 排除保底影响
	}
	const n = 4000
	hits := 0
	for i := 0; i < n; i++ {
		r := s.pickGachaReward(p, (float64(i)+0.5)/n, map[string]bool{})
		if r.id == "suit_Keleira_6" {
			hits++
		}
	}
	rate := float64(hits) / n
	if rate < 0.005 || rate > 0.03 {
		t.Fatalf("UP rate %.4f outside expected ~0.015", rate)
	}
}

// 无 #3 Payments 的池（GachaEvent313 / LC029）按池 #11 CostItem × #5 CostItemQty 计价与判 Affordable。
func TestGachaCostItemPayment(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	p := poolOf(t, s.loginBody, "GachaEvent313")
	if p.ticketID != "gacha_ticket_GachaEvent313" {
		t.Fatalf("313 ticket=%q", p.ticketID)
	}
	var single, ten gachaUnit
	for _, u := range p.units {
		switch u.mult {
		case 1:
			single = u
		case 10:
			ten = u
		}
	}
	if single.name == "" || ten.name == "" || single.costItemQty != 1 || ten.costItemQty != 10 {
		t.Fatalf("313 units parsed wrong: single=%+v ten=%+v", single, ten)
	}
	if got := p.paymentFor(single); len(got) != 1 || got[0].id != p.ticketID || got[0].count != 1 {
		t.Fatalf("single payment=%+v", got)
	}
	if got := p.paymentFor(ten); len(got) != 1 || got[0].count != 10 {
		t.Fatalf("ten payment=%+v", got)
	}

	cur := itemCountOf(t, s.loginBody, p.ticketID)
	next, _, err := GiveItem(s.loginBody, p.ticketID, p.ticketKind, -int64(cur))
	if err != nil {
		t.Fatal(err)
	}
	// 神之玉也清零：否则票不足会按 ExchangeID=GachaPlayGacha313 折算成神之玉（1 票 = 2 神之玉）。
	next, _, err = GiveItem(next, "diamond", "Diamond", -int64(itemCountOf(t, next, "diamond")))
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = next
	if s.loginBody, err = s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	}
	if unitAffordable(t, s.loginBody, "GachaEvent313", single.name) {
		t.Fatal("313 single should be unaffordable with 0 tickets")
	}
	if _, status, _ := s.commitGachaDrawLocked("GachaEvent313", single.name, func() float64 { return 0.5 }); status != http.StatusConflict {
		t.Fatalf("draw without tickets status=%d, want 409", status)
	}

	next, _, err = GiveItem(s.loginBody, p.ticketID, p.ticketKind, 15)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = next
	if s.loginBody, err = s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	}
	if !unitAffordable(t, s.loginBody, "GachaEvent313", ten.name) {
		t.Fatal("313 ten should be affordable with 15 tickets")
	}
	if _, status, err := s.commitGachaDrawLocked("GachaEvent313", ten.name, func() float64 { return 0.5 }); err != nil || status != http.StatusOK {
		t.Fatalf("313 ten draw: status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, p.ticketID); got != 5 {
		t.Fatalf("tickets after ten=%d, want 5", got)
	}

	// 票不足时的 ItemExchange 折算：GachaPlayGacha313 1 张精选票 = 2 神之玉（十连 10 票 = 20 神之玉）。
	zeroed, _, err := GiveItem(s.loginBody, p.ticketID, p.ticketKind, -int64(itemCountOf(t, s.loginBody, p.ticketID)))
	if err != nil {
		t.Fatal(err)
	}
	zeroed, _, err = GiveItem(zeroed, "diamond", "Diamond", -int64(itemCountOf(t, zeroed, "diamond")))
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = zeroed
	if s.loginBody, err = s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	}
	if unitAffordable(t, s.loginBody, "GachaEvent313", single.name) {
		t.Fatal("313 single should be unaffordable with 0 tickets and 0 diamond")
	}
	withDiamond, _, err := GiveItem(s.loginBody, "diamond", "Diamond", 50)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = withDiamond
	if s.loginBody, err = s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	}
	if !unitAffordable(t, s.loginBody, "GachaEvent313", single.name) || !unitAffordable(t, s.loginBody, "GachaEvent313", ten.name) {
		t.Fatal("313 should be affordable via diamond exchange with 50 diamonds and 0 tickets")
	}
	if _, status, err := s.commitGachaDrawLocked("GachaEvent313", ten.name, func() float64 { return 0.5 }); err != nil || status != http.StatusOK {
		t.Fatalf("313 ten via exchange: status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "diamond"); got != 30 {
		t.Fatalf("diamond after exchanged ten=%d, want 30", got)
	}
	if got := itemCountOf(t, s.loginBody, p.ticketID); got != 0 {
		t.Fatalf("tickets should stay 0 after exchange draw, got %d", got)
	}
}
