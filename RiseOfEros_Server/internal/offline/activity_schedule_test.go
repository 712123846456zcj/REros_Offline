package offline

import (
	"bytes"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func testVar(t *testing.T, msg []byte, num int) uint64 {
	t.Helper()
	for _, f := range mustFields(msg) {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	t.Fatalf("varint field %d missing in %x", num, msg)
	return 0
}

func testBytes(t *testing.T, msg []byte, num int) []byte {
	t.Helper()
	for _, f := range mustFields(msg) {
		if f.Num == num && f.Wire == 2 {
			return f.Data
		}
	}
	t.Fatalf("bytes field %d missing in %x", num, msg)
	return nil
}

func testMapEntry(t *testing.T, module []byte, key string) []byte {
	t.Helper()
	for _, entry := range gachaEntriesOf(module) {
		if protoStringField(entry.Data, 1) == key {
			return gachaBytes(entry.Data, 2)
		}
	}
	t.Fatalf("map key %q missing", key)
	return nil
}

func TestApplyPermanentActivityTimesCoversAllEventModules(t *testing.T) {
	login := erosTestLogin("suit_Kart_3", "character_Kart", nil, erosTestFilm("suit_Kart_memory_6", 0, false))

	duration := func(start, end uint64) []byte {
		return pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, start), 2, end)
	}

	// 6/34：事件 #2 Duration + 顶层 #2 ExpireAt，同时验证非时间字段不变。
	event6 := pbwire.AppendBytes(nil, 1, []byte("Event6"))
	event6 = pbwire.AppendBytes(event6, 2, duration(111, 222))
	event6 = pbwire.AppendBytes(event6, 3, []byte("keep"))
	mod6 := pbwire.AppendBytes(nil, 1, gachaEntry("PoolA", event6))
	mod6 = pbwire.AppendUvarint(mod6, 2, 999)

	// 9：#11/#12 的 #4 EndAt 与 #13 活动任务的页面 #5 EndAt。
	daily := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 2, 11), 4, 22)
	weekly := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 2, 33), 4, 44)
	page := pbwire.AppendBytes(nil, 1, []byte("Page1"))
	page = pbwire.AppendUvarint(page, 4, 55)
	page = pbwire.AppendUvarint(page, 5, 66)
	event9 := pbwire.AppendBytes(nil, 1, []byte("Event9"))
	event9 = pbwire.AppendBytes(event9, 2, []byte("Name9"))
	event9 = pbwire.AppendBytes(event9, 3, page)
	event9 = pbwire.AppendUvarint(event9, 4, 77)
	mod9 := pbwire.AppendBytes(nil, 11, daily)
	mod9 = pbwire.AppendBytes(mod9, 12, weekly)
	mod9 = pbwire.AppendBytes(mod9, 13, event9)

	// 15：签到 #2.#4 EndTime 归一化，#5 LastSignedAt 保留。
	sign := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 3, 7), 4, 888)
	sign = pbwire.AppendUvarint(sign, 5, 999)
	mod15 := pbwire.AppendBytes(nil, 1, gachaEntry("SignIn1", sign))

	// 21：活动 #2 EndTime、章节 #3.#7 EndTime 与顶层 #2。
	chapter := pbwire.AppendBytes(nil, 1, []byte("Chapter1"))
	chapter = pbwire.AppendUvarint(chapter, 6, 333)
	chapter = pbwire.AppendUvarint(chapter, 7, 444)
	event21 := pbwire.AppendBytes(nil, 1, []byte("Event21"))
	event21 = pbwire.AppendUvarint(event21, 1, 111)
	event21 = pbwire.AppendUvarint(event21, 2, 222)
	event21 = pbwire.AppendBytes(event21, 3, chapter)
	mod21 := pbwire.AppendBytes(nil, 1, gachaEntry("Event052", event21))
	mod21 = pbwire.AppendUvarint(mod21, 2, 555)

	// 30：BossFight Duration/#18/#20 + 顶层 #2。
	event30 := pbwire.AppendBytes(nil, 1, []byte("BossFight1"))
	event30 = pbwire.AppendBytes(event30, 2, duration(111, 222))
	event30 = pbwire.AppendUvarint(event30, 18, 333)
	event30 = pbwire.AppendUvarint(event30, 20, 444)
	mod30 := pbwire.AppendBytes(nil, 1, gachaEntry("BossFight079", event30))
	mod30 = pbwire.AppendUvarint(mod30, 2, 555)

	// 32/34：Duration + 顶层 #2。
	event32 := pbwire.AppendBytes(nil, 1, []byte("Ev32"))
	event32 = pbwire.AppendBytes(event32, 2, duration(111, 222))
	mod32 := pbwire.AppendBytes(nil, 1, gachaEntry("IAPAccu", event32))
	mod32 = pbwire.AppendUvarint(mod32, 2, 555)
	event34 := pbwire.AppendBytes(nil, 1, []byte("Ev34"))
	event34 = pbwire.AppendBytes(event34, 2, duration(111, 222))
	mod34 := pbwire.AppendBytes(nil, 1, gachaEntry("GachaAcc", event34))
	mod34 = pbwire.AppendUvarint(mod34, 2, 555)

	// 41：事件 #3 Duration + 顶层 #2。
	event41 := pbwire.AppendBytes(nil, 1, []byte("Inviter"))
	event41 = pbwire.AppendBytes(event41, 2, []byte("Invitee"))
	event41 = pbwire.AppendBytes(event41, 3, duration(111, 222))
	mod41 := pbwire.AppendBytes(nil, 1, gachaEntry("InvitationEvent007", event41))
	mod41 = pbwire.AppendUvarint(mod41, 2, 555)

	// 42/52：事件 #2 EndAt/ExpireAt + 顶层 #2。
	event42 := pbwire.AppendBytes(nil, 1, []byte("Event42"))
	event42 = pbwire.AppendUvarint(event42, 2, 222)
	mod42 := pbwire.AppendBytes(nil, 1, gachaEntry("IAPFirstPurchaseEvent002", event42))
	mod42 = pbwire.AppendUvarint(mod42, 2, 555)
	event52 := pbwire.AppendBytes(nil, 1, []byte("Event52"))
	event52 = pbwire.AppendUvarint(event52, 2, 222)
	mod52 := pbwire.AppendBytes(nil, 1, gachaEntry("IAPNewbieAccu260324", event52))
	mod52 = pbwire.AppendUvarint(mod52, 2, 555)

	// 44：Pass 事件 Duration 与任务页 NextResetAt。
	passPage := pbwire.AppendBytes(nil, 1, []byte("Page1"))
	passPage = pbwire.AppendBytes(passPage, 2, []byte("missions"))
	passPage = pbwire.AppendUvarint(passPage, 3, 999)
	group := pbwire.AppendBytes(nil, 1, []byte("Group1"))
	group = pbwire.AppendBytes(group, 2, gachaEntry("Page1", passPage))
	event44 := pbwire.AppendBytes(nil, 1, []byte("Pass026"))
	event44 = pbwire.AppendBytes(event44, 2, duration(111, 222))
	event44 = pbwire.AppendUvarint(event44, 4, 30000)
	event44 = pbwire.AppendUvarint(event44, 5, 500)
	event44 = pbwire.AppendUvarint(event44, 7, 6000)
	event44 = pbwire.AppendBytes(event44, 10, group)
	mod44 := pbwire.AppendBytes(nil, 1, gachaEntry("PassEvent026", event44))

	// 53：精选蜜室 Duration #4 + 顶层 #2；Room Begin 保持原值。
	mod53 := spotlightTestModule(t, "ErosSpotlightEvent002", "Room00201", 1)

	// 17 月卡不是活动卡，验证不会被误改。
	mod17 := pbwire.AppendBytes(nil, 1, []byte("card17"))
	mod17 = pbwire.AppendUvarint(mod17, 2, 123456)

	for _, item := range []struct {
		num int
		mod []byte
	}{
		{6, mod6}, {9, mod9}, {15, mod15}, {21, mod21}, {30, mod30},
		{32, mod32}, {34, mod34}, {41, mod41}, {42, mod42}, {44, mod44},
		{52, mod52}, {53, mod53}, {17, mod17},
	} {
		login = attachLoginModule(t, login, item.num, item.mod)
	}

	got, changed, err := applyPermanentActivityTimes(login)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("applyPermanentActivityTimes did not report changes")
	}

	for _, tc := range []struct {
		mod  int
		key  string
		path func([]byte) uint64
		want uint64
	}{
		{6, "PoolA", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 2), 2) }, permanentPoolEnd},
		{6, "PoolA", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 2), 1) }, 111},
		{34, "GachaAcc", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 2), 2) }, permanentPoolEnd},
		{32, "IAPAccu", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 2), 2) }, permanentPoolEnd},
		{41, "InvitationEvent007", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 3), 2) }, permanentPoolEnd},
		{21, "Event052", func(ev []byte) uint64 { return testVar(t, ev, 2) }, permanentPoolEnd},
		{21, "Event052", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 3), 7) }, permanentPoolEnd},
		{21, "Event052", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 3), 6) }, 333},
		{30, "BossFight079", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 2), 2) }, permanentPoolEnd},
		{30, "BossFight079", func(ev []byte) uint64 { return testVar(t, ev, 18) }, permanentPoolEnd},
		{30, "BossFight079", func(ev []byte) uint64 { return testVar(t, ev, 20) }, permanentPoolEnd},
		{42, "IAPFirstPurchaseEvent002", func(ev []byte) uint64 { return testVar(t, ev, 2) }, permanentPoolEnd},
		{52, "IAPNewbieAccu260324", func(ev []byte) uint64 { return testVar(t, ev, 2) }, permanentPoolEnd},
		{44, "PassEvent026", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 2), 2) }, permanentPoolEnd},
		{44, "PassEvent026", func(ev []byte) uint64 { return testVar(t, ev, 4) }, 30000},
		{53, "ErosSpotlightEvent002", func(ev []byte) uint64 { return testVar(t, testBytes(t, ev, 4), 2) }, permanentPoolEnd},
	} {
		ev := testMapEntry(t, loginModulePayload(got, tc.mod), tc.key)
		if have := tc.path(ev); have != tc.want {
			t.Fatalf("module %d event %s: got %d, want %d", tc.mod, tc.key, have, tc.want)
		}
	}

	// 各模块顶层 #2 与模块内其它字段。
	for _, mod := range []int{6, 21, 30, 32, 34, 41, 42, 52} {
		if have := testVar(t, loginModulePayload(got, mod), 2); have != permanentPoolEnd {
			t.Fatalf("module %d top #2 = %d, want %d", mod, have, permanentPoolEnd)
		}
	}
	// 模块 9 的 #11/#12 与 #13 页面。
	mod9got := loginModulePayload(got, 9)
	var dailyGot, weeklyGot []byte
	for _, f := range mustFields(mod9got) {
		switch f.Num {
		case 11:
			dailyGot = f.Data
		case 12:
			weeklyGot = f.Data
		}
	}
	if testVar(t, dailyGot, 4) != permanentPoolEnd || testVar(t, dailyGot, 2) != 11 {
		t.Fatalf("daily group not normalized correctly: %x", dailyGot)
	}
	if testVar(t, weeklyGot, 4) != permanentPoolEnd || testVar(t, weeklyGot, 2) != 33 {
		t.Fatalf("weekly group not normalized correctly: %x", weeklyGot)
	}
	var event9got []byte
	for _, f := range mustFields(mod9got) {
		if f.Num == 13 {
			event9got = f.Data
		}
	}
	if testVar(t, event9got, 4) != permanentPoolEnd {
		t.Fatalf("event9 group end = %d", testVar(t, event9got, 4))
	}
	pageGot := testBytes(t, event9got, 3)
	if testVar(t, pageGot, 4) != 55 || testVar(t, pageGot, 5) != permanentPoolEnd {
		t.Fatalf("event9 page not normalized correctly: %x", pageGot)
	}
	// 模块 15 只改 #2.#4，#5 LastSignedAt 保留。
	signGot := testMapEntry(t, loginModulePayload(got, 15), "SignIn1")
	if testVar(t, signGot, 5) != 999 {
		t.Fatalf("sign-in LastSignedAt changed: %d", testVar(t, signGot, 5))
	}
	if testVar(t, signGot, 4) != permanentPoolEnd {
		t.Fatal("sign-in EndTime not normalized")
	}
	// 模块 53 房间 Begin 保留。
	event53 := testMapEntry(t, loginModulePayload(got, 53), "ErosSpotlightEvent002")
	room53 := testBytes(t, event53, 2)
	if testVar(t, room53, 3) != 1796698800 || testVar(t, room53, 2) != 1 {
		t.Fatalf("Spotlight room Begin/Status changed: %x", room53)
	}
	// 模块 17 未改。
	if have := loginModulePayload(got, 17); !bytes.Equal(have, mod17) {
		t.Fatalf("module 17 changed: %x", have)
	}

	again, changedAgain, err := applyPermanentActivityTimes(got)
	if err != nil {
		t.Fatal(err)
	}
	if changedAgain || !bytes.Equal(again, got) {
		t.Fatal("applyPermanentActivityTimes is not idempotent")
	}
}

func TestApplyPermanentActivityTimesRejectsMalformedModule(t *testing.T) {
	login := erosTestLogin("suit_Kart_3", "character_Kart", nil, erosTestFilm("suit_Kart_memory_6", 0, false))
	login = attachLoginModule(t, login, 6, []byte{0x0a, 0x02, 0xff})
	got, changed, err := applyPermanentActivityTimes(login)
	if err == nil {
		t.Fatal("malformed module 6 was accepted")
	}
	if changed || !bytes.Equal(got, login) {
		t.Fatal("malformed module changed login bytes")
	}
}
