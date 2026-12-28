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

// suitEquipReq 构造 BattleSuitEquipRequest：repeated #1 map entry {1: 槽键, 2: 装备 uid}。
func suitEquipReq(pairs ...[2]string) []byte {
	var b []byte
	for _, p := range pairs {
		entry := pbwire.AppendBytes(nil, 1, []byte(p[0]))
		entry = pbwire.AppendBytes(entry, 2, []byte(p[1]))
		b = pbwire.AppendBytes(b, 1, entry)
	}
	return b
}

// suitEquipAppend 往夹具的模块 8 里加一件装备实例，返回新 uid。
func suitEquipAppend(t *testing.T, s *Server, itemID string) string {
	t.Helper()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, raw, err := loginModule(blocks, 8)
	if err != nil {
		t.Fatal(err)
	}
	module := append([]byte(nil), raw...)
	uids := map[string]bool{}
	for _, e := range gachaEntriesOf(module) {
		if uid := protoStringField(e.Data, 1); uid != "" {
			uids[uid] = true
		}
	}
	uid, err := newEquipmentUID(uids)
	if err != nil {
		t.Fatal(err)
	}
	state, err := s.newEquipmentState(itemID, uid, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	module = pbwire.AppendBytes(module, 1, gachaEntry(uid, state))
	if idx < 0 {
		blocks = append(blocks, pbwire.Field{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 8, module)})
	} else if blocks, err = setLoginModule(blocks, idx, 8, module); err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
	return uid
}

// equipStateOf 在模块 8 中找 uid 的装备实例 state。
func equipStateOf(t *testing.T, login []byte, uid string) []byte {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, module, err := loginModule(blocks, 8)
	if err != nil || idx < 0 {
		t.Fatalf("equipment module missing: %v", err)
	}
	for _, e := range gachaEntriesOf(module) {
		if protoStringField(e.Data, 1) == uid {
			return gachaBytes(e.Data, 2)
		}
	}
	t.Fatalf("equipment %q not in module 8", uid)
	return nil
}

func TestBattleSuitEquipApi(t *testing.T) {
	s := gachaFixture(t)
	earrings := suitEquipAppend(t, s, "eqpt_T1_Def_earrings_Green")
	glovesA := suitEquipAppend(t, s, "eqpt_T1_Def_gloves_Green")
	glovesB := suitEquipAppend(t, s, "eqpt_T1_Def_gloves_White")

	// 1) 老战装用类型名键（Earrings → EarringsId）
	delta, status, err := s.commitBattleSuitEquipLocked("suit_Ines_3",
		suitEquipReq([2]string{"Earrings", earrings}), 1700000000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("equip failed status=%d err=%v", status, err)
	}
	state := suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if got := suitCustomDataValue(state, "EarringsId"); got != earrings {
		t.Fatalf("EarringsId = %q, want %q", got, earrings)
	}
	if got := suitCustomDataValue(equipStateOf(t, s.loginBody, earrings), "BattleSuitId"); got != "suit_Ines_3" {
		t.Fatalf("earrings BattleSuitId = %q, want suit_Ines_3", got)
	}
	reg := deltaMods(t, delta)
	if reg[5] == nil || reg[8] == nil {
		t.Fatalf("delta missing modules: %v", reg)
	}

	// 2) 同槽顶替：旧手套清空 BattleSuitId
	if _, st, e := s.commitBattleSuitEquipLocked("suit_Ines_3",
		suitEquipReq([2]string{"EquipmentSlot1", glovesA}), 1700000000); e != nil || st != http.StatusOK {
		t.Fatalf("equip glovesA status=%d err=%v", st, e)
	}
	if _, st, e := s.commitBattleSuitEquipLocked("suit_Ines_3",
		suitEquipReq([2]string{"GlovesId", glovesB}), 1700000000); e != nil || st != http.StatusOK {
		t.Fatalf("equip glovesB status=%d err=%v", st, e)
	}
	state = suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if got := suitCustomDataValue(state, "GlovesId"); got != glovesB {
		t.Fatalf("GlovesId = %q, want %q", got, glovesB)
	}
	if got := suitCustomDataValue(equipStateOf(t, s.loginBody, glovesA), "BattleSuitId"); got != "" {
		t.Fatalf("replaced glovesA BattleSuitId = %q, want empty", got)
	}

	// 3) 跨战装挪动：原战装槽位清空
	if _, st, e := s.commitBattleSuitEquipLocked("suit_mobileturrent_001",
		suitEquipReq([2]string{"Gloves", glovesB}), 1700000000); e != nil || st != http.StatusOK {
		t.Fatalf("move glovesB status=%d err=%v", st, e)
	}
	state = suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if got := suitCustomDataValue(state, "GlovesId"); got != "" {
		t.Fatalf("old suit GlovesId = %q, want empty", got)
	}
	state = suitCustomOf(t, s.loginBody, "suit_mobileturrent_001")
	if got := suitCustomDataValue(state, "GlovesId"); got != glovesB {
		t.Fatalf("new suit GlovesId = %q, want %q", got, glovesB)
	}
	if got := suitCustomDataValue(equipStateOf(t, s.loginBody, glovesB), "BattleSuitId"); got != "suit_mobileturrent_001" {
		t.Fatalf("glovesB BattleSuitId = %q, want suit_mobileturrent_001", got)
	}

	// 4) 卸下（空串）
	if _, st, e := s.commitBattleSuitEquipLocked("suit_mobileturrent_001",
		suitEquipReq([2]string{"Gloves", ""}), 1700000000); e != nil || st != http.StatusOK {
		t.Fatalf("unequip status=%d err=%v", st, e)
	}
	state = suitCustomOf(t, s.loginBody, "suit_mobileturrent_001")
	if got := suitCustomDataValue(state, "GlovesId"); got != "" {
		t.Fatalf("after unequip GlovesId = %q, want empty", got)
	}
	if got := suitCustomDataValue(equipStateOf(t, s.loginBody, glovesB), "BattleSuitId"); got != "" {
		t.Fatalf("after unequip glovesB BattleSuitId = %q, want empty", got)
	}

	// 5) 校验分支
	if _, st, _ := s.commitBattleSuitEquipLocked("suit_Ines_3",
		suitEquipReq([2]string{"Earrings", "deadbeefdeadbeefdeadbeef"}), 1700000000); st != http.StatusNotFound {
		t.Fatalf("unknown equipment status = %d, want 404", st)
	}
	if _, st, _ := s.commitBattleSuitEquipLocked("suit_Nope_1",
		suitEquipReq([2]string{"Earrings", earrings}), 1700000000); st != http.StatusNotFound {
		t.Fatalf("unknown suit status = %d, want 404", st)
	}
}

func TestBattleSuitEquipRoute(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "eqpt_T1_Def_ring_Green")
	body := suitEquipReq([2]string{"Ring", uid})
	req := httptest.NewRequest(http.MethodPost, "/player/battle_suit/suit_Ines_3/equip", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.handleBattleSuit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("route status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("route returned empty body")
	}
	state := suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if got := suitCustomDataValue(state, "RingId"); got != uid {
		t.Fatalf("RingId = %q, want %q", got, uid)
	}
	// 空 map（0 字节请求体）保持 200 且回合法 delta（客户端「自动选择」无推荐时会发）
	req2 := httptest.NewRequest(http.MethodPost, "/player/battle_suit/suit_Ines_3/equip", strings.NewReader(""))
	rec2 := httptest.NewRecorder()
	s.handleBattleSuit(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.Len() == 0 {
		t.Fatalf("empty equip route status=%d body=%d", rec2.Code, rec2.Body.Len())
	}
}

// suitSetCustom 改写夹具某个战装（模块 5）的 customData 键值。
func suitSetCustom(t *testing.T, s *Server, suitID string, updates map[string]string) {
	t.Helper()
	top, blocks, err := splitBlk2(s.loginBody)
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
	kv := itemCustomDataMap(state)
	for k, v := range updates {
		kv[k] = v
	}
	updated, _, serr := setSuitCustomData(state, kv)
	if serr != nil {
		t.Fatal(serr)
	}
	var out []byte
	for _, e := range gachaEntriesOf(module) {
		id := protoStringField(e.Data, 1)
		if id == suitID {
			out = pbwire.AppendBytes(out, 1, gachaEntry(id, updated))
			continue
		}
		out = appendField(out, e)
	}
	if blocks, err = setLoginModule(blocks, idx, 5, out); err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
}

// TestFixBattleSuitSlots 迁移旧存档：EquipmentSlotN 上的槽位值要搬到客户端实际读的 EarringsId 这套键。
func TestFixBattleSuitSlots(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "eqpt_T1_Def_earrings_Green")
	alias := suitEquipAppend(t, s, "eqpt_T1_Def_gloves_Green")
	// 模拟线上存档：槽位值只在 EquipmentSlot0，客户端读的 EarringsId 为空。
	suitSetCustom(t, s, "suit_Ines_3", map[string]string{"EarringsId": "", "EquipmentSlot0": uid})

	n, err := s.FixBattleSuitSlots()
	if err != nil || n != 1 {
		t.Fatalf("FixBattleSuitSlots = %d, %v; want 1, nil", n, err)
	}
	state := suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if got := suitCustomDataValue(state, "EarringsId"); got != uid {
		t.Fatalf("EarringsId = %q, want %q", got, uid)
	}
	if got := suitCustomDataValue(state, "EquipmentSlot0"); got != uid {
		t.Fatalf("EquipmentSlot0 mirror = %q, want %q", got, uid)
	}
	if n2, err := s.FixBattleSuitSlots(); err != nil || n2 != 0 {
		t.Fatalf("second FixBattleSuitSlots = %d, %v; want 0, nil", n2, err)
	}

	// 带镜像键的战装穿戴时：规范键与镜像键同步写。
	if _, st, e := s.commitBattleSuitEquipLocked("suit_Ines_3",
		suitEquipReq([2]string{"EarringsId", alias}), 1700000000); e != nil || st != http.StatusOK {
		t.Fatalf("equip alias status=%d err=%v", st, e)
	}
	state = suitCustomOf(t, s.loginBody, "suit_Ines_3")
	if got := suitCustomDataValue(state, "EarringsId"); got != alias {
		t.Fatalf("after equip EarringsId = %q, want %q", got, alias)
	}
	if got := suitCustomDataValue(state, "EquipmentSlot0"); got != alias {
		t.Fatalf("after equip EquipmentSlot0 mirror = %q, want %q", got, alias)
	}
	// 没有镜像键的战装不会凭空多出 EquipmentSlotN 键。
	if _, st, e := s.commitBattleSuitEquipLocked("suit_mobileturrent_001",
		suitEquipReq([2]string{"Earrings", uid}), 1700000000); e != nil || st != http.StatusOK {
		t.Fatalf("equip on old suit status=%d err=%v", st, e)
	}
	oldState := suitCustomOf(t, s.loginBody, "suit_mobileturrent_001")
	if got := suitCustomDataValue(oldState, "EarringsId"); got != uid {
		t.Fatalf("old suit EarringsId = %q, want %q", got, uid)
	}
	if _, has := itemCustomDataMap(oldState)["EquipmentSlot0"]; has {
		t.Fatal("old suit should not gain EquipmentSlot0 mirror")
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
	req2 := httptest.NewRequest(http.MethodPost, "/player/battle_suit/suit_Ines_3/future_action", strings.NewReader(""))
	rec2 := httptest.NewRecorder()
	s.handleBattleSuit(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.Len() != 0 {
		t.Fatalf("unimplemented action = %d/%d bytes, want 200/0", rec2.Code, rec2.Body.Len())
	}
}

// suitOutfitReq 构造 SetOutfitRequest{1: outfitId}；空串（预设）等价于 0 字节 body。
func suitOutfitReq(outfitID string) []byte {
	if outfitID == "" {
		return nil
	}
	return pbwire.AppendBytes(nil, 1, []byte(outfitID))
}

func TestBattleSuitOutfitApi(t *testing.T) {
	s := gachaFixture(t)
	setOutfitsModuleForTest(t, s, buildOutfitsModule(map[string]string{
		"Kart_8_outfit1": "Kart_8_outfit1",
	}, 1766600000))
	if got := suitCustomDataValue(suitCustomOf(t, s.loginBody, "suit_Ines_3"), "OutfitId"); got != "" {
		t.Fatalf("initial OutfitId = %q, want empty", got)
	}
	delta, status, err := s.commitBattleSuitOutfitLocked("suit_Ines_3", suitOutfitReq("Kart_8_outfit1"), 1766600000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("outfit status=%d err=%v", status, err)
	}
	if len(delta) == 0 || !deltaHasModule(delta, 5) {
		t.Fatalf("delta missing module 5: %x", delta)
	}
	if got := suitCustomDataValue(suitCustomOf(t, s.loginBody, "suit_Ines_3"), "OutfitId"); got != "Kart_8_outfit1" {
		t.Fatalf("OutfitId = %q, want Kart_8_outfit1", got)
	}
	if _, status, err := s.commitBattleSuitOutfitLocked("suit_Ines_3", suitOutfitReq("Nope_outfit1"), 1766600000); status != http.StatusNotFound || err == nil {
		t.Fatalf("unowned outfit status=%d err=%v, want 404", status, err)
	}
	if _, status, err := s.commitBattleSuitOutfitLocked("suit_Ines_3", suitOutfitReq(""), 1766600000); err != nil || status != http.StatusOK {
		t.Fatalf("clear outfit status=%d err=%v", status, err)
	}
	if got := suitCustomDataValue(suitCustomOf(t, s.loginBody, "suit_Ines_3"), "OutfitId"); got != "" {
		t.Fatalf("OutfitId after clear = %q, want empty", got)
	}
	req := httptest.NewRequest(http.MethodPost, "/player/battle_suit/suit_Ines_3/outfit", strings.NewReader(string(suitOutfitReq("Kart_8_outfit1"))))
	rec := httptest.NewRecorder()
	s.handleBattleSuit(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("route status=%d body=%d", rec.Code, rec.Body.Len())
	}
}
