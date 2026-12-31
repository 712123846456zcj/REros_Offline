package offline

import (
	"bytes"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func equipmentPaymentMsg(id, kind string, count uint64, uid string) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(id))
	b = pbwire.AppendBytes(b, 2, []byte(kind))
	if count != 0 {
		b = pbwire.AppendUvarint(b, 3, count)
	}
	if uid != "" {
		b = pbwire.AppendBytes(b, 4, []byte(uid))
	}
	return b
}

func equipmentPaymentCount(t *testing.T, s *Server, uid string) int {
	t.Helper()
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, 8)
	if err != nil || idx < 0 {
		t.Fatalf("module 8 missing: %v", err)
	}
	n := 0
	for _, e := range gachaEntriesOf(mod) {
		if protoStringField(e.Data, 1) == uid {
			n++
		}
	}
	return n
}

func TestEquipmentUpgradeBulkCapturedRequest(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "equip_earrings_ironwall2set_T4_LGD")
	rewriteEquipmentCustomData(t, s, uid, func(kv map[string]string) {
		kv["Level"] = "5"
		kv["Exp"] = "1070"
	})
	fodderUID := suitEquipAppend(t, s, "eqpt_T1_Atk_armor_White")
	rewriteEquipmentCustomData(t, s, fodderUID, func(kv map[string]string) {
		kv["Level"] = "2"
		kv["Exp"] = "0"
	})
	seedGrantItem(t, s, "gold", "Gold", 100000)
	seedGrantItem(t, s, "exp_equip_2", "EquipmentExp", 12)
	seedGrantItem(t, s, "exp_equip_1", "EquipmentExp", 3)
	before := s.loginBody

	req := pbwire.AppendUvarint(nil, 1, 1070)
	req = pbwire.AppendUvarint(req, 2, 5)
	for _, pay := range [][]byte{
		equipmentPaymentMsg("exp_equip_3", "EquipmentExp", 0, "exp_equip_3"),
		equipmentPaymentMsg("exp_equip_2", "EquipmentExp", 10, "exp_equip_2"),
		equipmentPaymentMsg("exp_equip_1", "EquipmentExp", 2, "exp_equip_1"),
		equipmentPaymentMsg("exp_equip_0", "EquipmentExp", 0, "exp_equip_0"),
		equipmentPaymentMsg("eqpt_T1_Atk_armor_White", "Equipment", 1, fodderUID),
	} {
		req = pbwire.AppendBytes(req, 3, pay)
	}
	d := dailyCall(t, s, "POST", "/player/equipment/"+uid+"/upgrade", req, 200)
	for _, mod := range []int{3, 8} {
		if !bytes.Equal(mustDeltaModule(t, d, mod), loginModuleBlock(s.loginBody, mod)) {
			t.Fatal("delta", mod)
		}
	}
	// 10*6000 + 2*1500 stacks, plus ceil(154*0.6)+500 = 593 from the equipment fodder.
	if got, want := itemCountOf(t, s.loginBody, "gold"), itemCountOf(t, before, "gold")-63593; got != want {
		t.Fatalf("gold = %d, want %d", got, want)
	}
	if itemCountOf(t, s.loginBody, "exp_equip_2")+10 != itemCountOf(t, before, "exp_equip_2") ||
		itemCountOf(t, s.loginBody, "exp_equip_1")+2 != itemCountOf(t, before, "exp_equip_1") {
		t.Fatal("wrong equipment material quantities")
	}
	if equipmentPaymentCount(t, s, fodderUID) != 0 {
		t.Fatal("equipment fodder was not consumed")
	}
	kv := itemCustomDataMap(equipStateOf(t, s.loginBody, uid))
	if kv["Level"] != "16" || kv["Exp"] != "0" {
		t.Fatalf("target level/exp = %s/%s, want 16/0", kv["Level"], kv["Exp"])
	}
	assertSavedProgress(t, s)
}

func TestEquipmentUpgradeFodderOnlyUsesRatioAndExtraExp(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "eqpt_T1_Atk_armor_White")
	fodderUID := suitEquipAppend(t, s, "eqpt_T1_Atk_armor_White")
	rewriteEquipmentCustomData(t, s, fodderUID, func(kv map[string]string) {
		kv["Level"] = "10"
		kv["Exp"] = "0"
	})
	seedGrantItem(t, s, "gold", "Gold", 5000)
	before := s.loginBody

	req := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 2, 1), 1, 0)
	req = pbwire.AppendBytes(req, 3, equipmentPaymentMsg("eqpt_T1_Atk_armor_White", "Equipment", 1, fodderUID))
	dailyCall(t, s, "POST", "/player/equipment/"+uid+"/upgrade", req, 200)
	// T1 level 10 total exp = 1569; ceil(float32(1569)*float32(0.6)) + 500 = 1442.
	if got, want := itemCountOf(t, s.loginBody, "gold"), itemCountOf(t, before, "gold")-1442; got != want {
		t.Fatalf("gold = %d, want %d", got, want)
	}
	if equipmentPaymentCount(t, s, fodderUID) != 0 {
		t.Fatal("equipment fodder was not consumed")
	}
	kv := itemCustomDataMap(equipStateOf(t, s.loginBody, uid))
	if kv["Level"] == "1" && kv["Exp"] == "0" {
		t.Fatal("target equipment did not gain experience")
	}
	assertSavedProgress(t, s)
}

func TestEquipmentUpgradeBulkRejectsInvalidFodderAtomically(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "equip_earrings_ironwall2set_T4_LGD")
	rewriteEquipmentCustomData(t, s, uid, func(kv map[string]string) {
		kv["Level"] = "5"
		kv["Exp"] = "1070"
	})
	fodderUID := suitEquipAppend(t, s, "eqpt_T1_Atk_armor_White")
	seedGrantItem(t, s, "gold", "Gold", 10)
	seedGrantItem(t, s, "exp_equip_2", "EquipmentExp", 10)
	seedGrantItem(t, s, "exp_equip_1", "EquipmentExp", 2)
	before := s.loginBody

	base := pbwire.AppendUvarint(nil, 1, 1070)
	base = pbwire.AppendUvarint(base, 2, 5)
	base = pbwire.AppendBytes(base, 3, equipmentPaymentMsg("exp_equip_2", "EquipmentExp", 10, "exp_equip_2"))
	base = pbwire.AppendBytes(base, 3, equipmentPaymentMsg("exp_equip_1", "EquipmentExp", 2, "exp_equip_1"))
	goodFodder := pbwire.AppendBytes(bytes.Clone(base), 3, equipmentPaymentMsg("eqpt_T1_Atk_armor_White", "Equipment", 1, fodderUID))
	path := "/player/equipment/" + uid + "/upgrade"

	// Insufficient gold: no stack, instance, or target change may be published.
	dailyCall(t, s, "POST", path, goodFodder, 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("failed bulk upgrade changed the save")
	}
	dailyCall(t, s, "POST", path, pbwire.AppendBytes(bytes.Clone(base), 3, equipmentPaymentMsg("eqpt_T1_Atk_armor_White", "Equipment", 1, uid)), 400)
	dailyCall(t, s, "POST", path, pbwire.AppendBytes(bytes.Clone(base), 3, equipmentPaymentMsg("eqpt_T1_Atk_armor_White", "Equipment", 1, "missing")), 409)
	dailyCall(t, s, "POST", path, pbwire.AppendBytes(bytes.Clone(base), 3, equipmentPaymentMsg("eqpt_T1_Atk_armor_White", "Equipment", 1, "")), 400)
	zeroOnly := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, 1070), 2, 5)
	zeroOnly = pbwire.AppendBytes(zeroOnly, 3, equipmentPaymentMsg("exp_equip_2", "EquipmentExp", 0, "exp_equip_2"))
	dailyCall(t, s, "POST", path, zeroOnly, 400)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("invalid bulk requests changed the save")
	}
}
