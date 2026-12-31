package offline

import (
	"bytes"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func missionTestRequest(ids ...uint64) []byte {
	var req []byte
	for _, id := range ids {
		req = pbwire.AppendBytes(req, 1, pbwire.AppendUvarint(nil, 2, id))
	}
	return req
}

func missionTestClaim(s *Server, req []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/player/mission/reward", bytes.NewReader(req)))
	return w
}

func missionTestItems(t *testing.T, delta []byte) []stageRewardItem {
	t.Helper()
	var out []stageRewardItem
	for _, f := range mustFields(gachaBytes(gachaBytes(delta, 1), 4)) {
		it, ok := parseStageRewardItem(gachaBytes(gachaBytes(f.Data, 1), 1))
		if !ok {
			t.Fatal("invalid reward event")
		}
		out = append(out, it)
	}
	return out
}

// The repository login capture is from a different point in the tutorial.
// Recreate the later client-visible counters without changing reward definitions.
func seedMissionTestProgress(t *testing.T, s *Server) {
	t.Helper()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, missionModule)
	if err != nil || idx < 0 {
		t.Fatalf("mission module: %v", err)
	}
	groups := mustFields(mod)
	for i, group := range groups {
		if group.Num != 11 || group.Wire != 2 {
			continue
		}
		entries := mustFields(group.Data)
		for j, e := range entries {
			if e.Num != 1 || e.Wire != 2 {
				continue
			}
			m := mustFields(e.Data)
			var progress uint64
			switch missionValue(m, 1) {
			case 10002, 10003:
				progress = 60
			case 10007, 10008:
				progress = 5
			default:
				continue
			}
			entries[j].Data, _ = setVarintField(e.Data, 4, progress)
			entries[j].Data, _ = setVarintField(entries[j].Data, 11, 0)
			entries[j].Data, _ = setVarintField(entries[j].Data, 15, 1)
		}
		groups[i].Data = encodeFields(entries)
	}
	blocks, err = setLoginModule(blocks, idx, missionModule, encodeFields(groups))
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
}

func TestMissionRewardCapturedDailyTasks(t *testing.T) {
	s := gachaFixture(t)
	seedMissionTestProgress(t, s)
	invCounts := func() map[string]uint64 {
		t.Helper()
		items, err := Inventory(s.loginBody)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]uint64{}
		for _, i := range items {
			out[i.ID] = i.Count
		}
		return out
	}
	before := invCounts()
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, module, err := loginModule(blocks, missionModule)
	if err != nil {
		t.Fatal(err)
	}
	pointsBefore := missionValue(mustFields(gachaBytes(gachaBytes(module, 11), 3)), 1)
	cases := []struct {
		id, count, points uint64
		item, kind        string
	}{{10002, 1, 20, "stamina_can_2", "StaminaCan"}, {10007, 3000, 10, "gold", "Gold"}, {10008, 5000, 10, "gold", "Gold"}}
	for _, tc := range cases {
		w := missionTestClaim(s, missionTestRequest(tc.id, tc.id))
		if w.Code != http.StatusOK {
			t.Fatalf("mission %d: %d %s", tc.id, w.Code, w.Body.String())
		}
		got := missionTestItems(t, w.Body.Bytes())
		if len(got) != 2 || got[0].ID != tc.item || got[0].Kind != tc.kind || got[0].Count != tc.count || got[1].ID != "daily" || got[1].Kind != "MissionPoint" || got[1].Count != tc.points {
			t.Fatalf("mission %d rewards: %+v", tc.id, got)
		}
	}
	after := invCounts()
	if after["gold"] != before["gold"]+8000 || after["stamina_can_2"] != before["stamina_can_2"]+1 || after["daily"] != before["daily"] {
		t.Fatal("reward balance mismatch")
	}
	persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(persisted, s.loginBody) {
		t.Fatalf("committed state missing on disk: %v", err)
	}
	_, blocks, err = splitBlk2(persisted)
	if err != nil {
		t.Fatal(err)
	}
	_, _, module, err = loginModule(blocks, missionModule)
	if err != nil {
		t.Fatal(err)
	}
	daily := gachaBytes(module, 11)
	if got := missionValue(mustFields(gachaBytes(daily, 3)), 1); got != pointsBefore+40 {
		t.Fatalf("daily points = %d, want %d", got, pointsBefore+40)
	}
	claimed := map[uint64]bool{}
	for _, f := range mustFields(daily) {
		if f.Num == 1 && f.Wire == 2 {
			m := mustFields(f.Data)
			claimed[missionValue(m, 1)] = missionValue(m, 11) == 1
		}
	}
	for _, tc := range cases {
		if !claimed[tc.id] {
			t.Fatalf("mission %d not marked claimed", tc.id)
		}
	}
	for _, id := range []uint64{10002, 10003} { // repeated and not yet eligible
		w := missionTestClaim(s, missionTestRequest(id))
		if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(persisted, s.loginBody) {
			t.Fatalf("unexpected reward or state change for mission %d", id)
		}
	}
}

func TestMissionRewardUnsupportedSelectorIsAtomic(t *testing.T) {
	s := gachaFixture(t)
	seedMissionTestProgress(t, s)
	before := bytes.Clone(s.loginBody)
	for _, tc := range []struct {
		req  []byte
		want int
	}{
		{nil, http.StatusBadRequest},
		{[]byte{0x0a, 0x01, 0xff}, http.StatusBadRequest},
		{missionTestRequest(10007, 999999), http.StatusUnprocessableEntity},
	} {
		w := missionTestClaim(s, tc.req)
		if w.Code != tc.want || !bytes.Equal(before, s.loginBody) {
			t.Fatalf("status = %d, want %d; state must not change", w.Code, tc.want)
		}
	}
}

func TestMissionRewardAllDailyDoesNotReplayPlayerState(t *testing.T) {
	s := gachaFixture(t)
	seedMissionTestProgress(t, s)
	before, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	balance := func(items []InvItem, id string) uint64 {
		for _, it := range items {
			if it.ID == id {
				return it.Count
			}
		}
		return 0
	}
	orig := bytes.Clone(s.loginBody)
	req := []byte{0x4a, 0}
	w := missionTestClaim(s, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	rewardTotals := map[string]uint64{}
	for _, it := range missionTestItems(t, w.Body.Bytes()) {
		rewardTotals[it.ID] += it.Count
	}
	// The login fixture can have its daily login reward already claimed.
	daily := gachaBytes(gachaBytes(loginModuleBlock(orig, missionModule), missionModule), 11)
	gold, points := uint64(8000), uint64(40)
	for _, f := range mustFields(daily) {
		if f.Num == 1 && f.Wire == 2 {
			m := mustFields(f.Data)
			if missionValue(m, 1) == 10001 && missionValue(m, 11) == 0 && missionValue(m, 15) == 1 {
				gold, points = gold+5000, points+20
			}
		}
	}
	want := map[string]uint64{"gold": gold, "stamina_can_2": 1, "daily": points, "exp_suit_1": 2, "exp_equip_1": 2}
	if points >= 50 {
		want["stamina_can_1"] = 1
	}
	if len(rewardTotals) != len(want) {
		t.Fatalf("unexpected batch rewards: %+v, want %+v", rewardTotals, want)
	}
	for id, n := range want {
		if rewardTotals[id] != n {
			t.Fatalf("batch reward %s = %d, want %d", id, rewardTotals[id], n)
		}
	}
	after, err := Inventory(s.loginBody)
	if err != nil || balance(after, "gold") != balance(before, "gold")+gold || balance(after, "stamina_can_2") != balance(before, "stamina_can_2")+1 {
		t.Fatalf("unexpected inventory balance: %v", err)
	}
	for _, f := range mustFields(w.Body.Bytes()) {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		for _, mod := range mustFields(f.Data) {
			if mod.Num != 3 && mod.Num != 6 && mod.Num != missionModule {
				t.Fatalf("unrelated module in mission response: %d", mod.Num)
			}
		}
	}
	for _, mod := range []int{2, 5, 10, 22} {
		if !bytes.Equal(loginModuleBlock(orig, mod), loginModuleBlock(s.loginBody, mod)) {
			t.Fatalf("unrelated save module changed: %d", mod)
		}
	}
	preservedFields := func(login []byte) []byte {
		var out []byte
		for _, f := range mustFields(gachaBytes(loginModuleBlock(login, missionModule), missionModule)) {
			if f.Num != 11 {
				out = appendField(out, f)
			}
		}
		return out
	}
	if !bytes.Equal(preservedFields(orig), preservedFields(s.loginBody)) {
		t.Fatal("weekly/event mission state changed")
	}
	claimed := bytes.Clone(s.loginBody)
	w = missionTestClaim(s, req)
	if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(claimed, s.loginBody) {
		t.Fatal("repeated daily batch must not grant rewards or change the save")
	}
}

func TestMissionRewardCapturedWeeklySelector(t *testing.T) {
	s := gachaFixture(t)
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, missionModule)
	if err != nil || idx < 0 {
		t.Fatalf("mission module: %v", err)
	}
	groups := mustFields(mod)
	seeded := false
	for i, group := range groups {
		if group.Num != 12 || group.Wire != 2 {
			continue
		}
		entries := mustFields(group.Data)
		for j, entry := range entries {
			if entry.Num != 1 || entry.Wire != 2 || missionValue(mustFields(entry.Data), 1) != 11017 {
				continue
			}
			entries[j].Data, _ = setVarintField(entry.Data, 4, 1)
			entries[j].Data, _ = setVarintField(entries[j].Data, 11, 0)
			entries[j].Data, _ = setVarintField(entries[j].Data, 15, 1)
			seeded = true
		}
		groups[i].Data = encodeFields(entries)
	}
	if !seeded {
		t.Fatal("weekly mission 11017 missing")
	}
	blocks, err = setLoginModule(blocks, idx, missionModule, encodeFields(groups))
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
	old := bytes.Clone(s.loginBody)
	encodeWeekly := func(group, id uint64) []byte {
		return pbwire.AppendBytes(nil, 1, pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, group), 2, id))
	}
	for _, c := range []struct {
		req    []byte
		status int
	}{
		{encodeWeekly(2, 11017), http.StatusBadRequest},
		{encodeWeekly(1, 10001), http.StatusUnprocessableEntity},
		{append(missionTestRequest(11017), encodeWeekly(1, 11017)...), http.StatusBadRequest},
	} {
		w := missionTestClaim(s, c.req)
		if w.Code != c.status || !bytes.Equal(old, s.loginBody) {
			t.Fatalf("invalid selector %x: HTTP %d, expected %d with no mutation", c.req, w.Code, c.status)
		}
	}
	req := []byte{0x0a, 0x05, 0x08, 0x01, 0x10, 0x89, 0x56}
	w := missionTestClaim(s, req)
	if w.Code != http.StatusOK {
		t.Fatalf("weekly claim: HTTP %d %s", w.Code, w.Body.String())
	}
	items := missionTestItems(t, w.Body.Bytes())
	if len(items) != 2 || items[0].ID != "exp_eros_2" || items[0].Kind != "BattleSuitGift" || items[0].Count != 2 ||
		items[1].ID != "weekly" || items[1].Kind != "MissionPoint" || items[1].Count != 10 {
		t.Fatalf("unexpected weekly awards: %+v", items)
	}
	module := func(login []byte) []byte { return gachaBytes(loginModuleBlock(login, missionModule), missionModule) }
	if !bytes.Equal(gachaBytes(module(old), 11), gachaBytes(module(s.loginBody), 11)) {
		t.Fatal("weekly selector changed daily missions")
	}
	points := func(login []byte) uint64 {
		return missionValue(mustFields(gachaBytes(gachaBytes(module(login), 12), 3)), 1)
	}
	if points(s.loginBody) != points(old)+10 {
		t.Fatal("weekly point balance did not increase")
	}
	persisted := bytes.Clone(s.loginBody)
	w = missionTestClaim(s, req)
	if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(persisted, s.loginBody) {
		t.Fatal("repeated weekly claim granted rewards or changed the save")
	}
}

func TestMissionRewardActivityChests(t *testing.T) {
	for _, tc := range []struct {
		name    string
		group   int
		request []byte
		points  uint64
		want    []stageRewardItem
	}{
		{"daily", dailyMissionGroup, []byte{0x4a, 0}, 60, []stageRewardItem{
			{ID: "exp_suit_1", Kind: "BattleSuitExp", Count: 2},
			{ID: "exp_equip_1", Kind: "EquipmentExp", Count: 2},
			{ID: "stamina_can_1", Kind: "StaminaCan", Count: 1},
		}},
		{"weekly", weeklyMissionGroup, []byte{0x4a, 0x02, 0x08, 0x01}, 70, []stageRewardItem{
			{ID: "exp_suit_2", Kind: "BattleSuitExp", Count: 2},
			{ID: "exp_equip_1", Kind: "EquipmentExp", Count: 5},
			{ID: "stamina_can_2", Kind: "StaminaCan", Count: 2},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := gachaFixture(t)
			// Recreate the chest-only click with existing activity and no claimable tasks.
			top, blocks, err := splitBlk2(s.loginBody)
			if err != nil {
				t.Fatal(err)
			}
			idx, _, module, err := loginModule(blocks, missionModule)
			if err != nil || idx < 0 {
				t.Fatalf("mission module: %v", err)
			}
			groups := mustFields(module)
			for i, group := range groups {
				if group.Wire != 2 || (group.Num != dailyMissionGroup && group.Num != weeklyMissionGroup) {
					continue
				}
				entries := mustFields(group.Data)
				for j, entry := range entries {
					if entry.Wire != 2 {
						continue
					}
					switch entry.Num {
					case 1:
						entries[j].Data, _ = setVarintField(entry.Data, 15, 0)
					case 3:
						p := tc.points
						if group.Num != tc.group {
							p = 100
						}
						entries[j].Data, _ = setVarintField(entry.Data, 1, p)
					}
				}
				groups[i].Data = encodeFields(entries)
			}
			blocks, err = setLoginModule(blocks, idx, missionModule, encodeFields(groups))
			if err != nil {
				t.Fatal(err)
			}
			s.loginBody = rebuildBlk2(top, blocks)
			old := bytes.Clone(s.loginBody)
			for _, req := range [][]byte{
				{0x4a, 0x02, 0x08, 0x02},                                      // unknown category
				{0x4a, 0x04, 0x08, 0, 0x08, 1},                                // duplicate category
				append(bytes.Clone(tc.request), missionTestRequest(10001)...), // mixed selector
			} {
				w := missionTestClaim(s, req)
				if w.Code != http.StatusBadRequest || !bytes.Equal(old, s.loginBody) {
					t.Fatalf("invalid request %x mutated save or returned %d", req, w.Code)
				}
			}
			w := missionTestClaim(s, tc.request)
			if w.Code != http.StatusOK {
				t.Fatalf("claim: %d %s", w.Code, w.Body.String())
			}
			items := missionTestItems(t, w.Body.Bytes())
			if len(items) != len(tc.want) {
				t.Fatalf("rewards: %+v", items)
			}
			before, err := Inventory(old)
			if err != nil {
				t.Fatal(err)
			}
			after, err := Inventory(s.loginBody)
			if err != nil {
				t.Fatal(err)
			}
			count := func(items []InvItem, id string) uint64 {
				for _, it := range items {
					if it.ID == id {
						return it.Count
					}
				}
				return 0
			}
			for i, want := range tc.want {
				if items[i] != want || count(after, want.ID) != count(before, want.ID)+want.Count {
					t.Fatalf("reward %+v not granted: %+v", want, items)
				}
			}
			moduleOf := func(login []byte) []byte { return gachaBytes(loginModuleBlock(login, missionModule), missionModule) }
			for _, other := range []int{dailyMissionGroup, weeklyMissionGroup, 13} {
				if other != tc.group && !bytes.Equal(gachaBytes(moduleOf(old), other), gachaBytes(moduleOf(s.loginBody), other)) {
					t.Fatalf("group %d changed", other)
				}
			}
			meta := mustFields(gachaBytes(gachaBytes(moduleOf(s.loginBody), tc.group), 3))
			if missionValue(meta, 1) != tc.points {
				t.Fatal("claim consumed points")
			}
			for _, field := range meta {
				if field.Num != 2 || field.Wire != 2 {
					continue
				}
				chest := mustFields(field.Data)
				if (missionValue(chest, 3) != 0) != (missionValue(chest, 2) <= tc.points) {
					t.Fatalf("wrong claimed state: %+v", chest)
				}
			}
			persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
			if err != nil || !bytes.Equal(persisted, s.loginBody) {
				t.Fatalf("claim not persisted: %v", err)
			}
			reloaded := &Server{loginBody: persisted, stateDir: s.stateDir, log: s.log}
			w = missionTestClaim(reloaded, tc.request)
			if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(persisted, reloaded.loginBody) {
				t.Fatal("reloaded save granted a chest twice")
			}
		})
	}
}

func TestMissionRewardRejectsBrokenActivityDefinitions(t *testing.T) {
	row := func(target uint64, items ...[]byte) []byte {
		b := pbwire.AppendUvarint(nil, 2, target)
		for _, it := range items {
			b = pbwire.AppendBytes(b, 1, it)
		}
		return b
	}
	valid := row(20, itemMsg("gem", "Gem", 60))
	for _, bad := range [][]byte{row(20, itemMsg("gem", "Gem", 60)), row(30), row(30, itemMsg("x", "Stamina", 10))} {
		meta := pbwire.AppendUvarint(nil, 1, 60)
		meta = pbwire.AppendBytes(meta, 2, valid)
		meta = pbwire.AppendBytes(meta, 2, bad)
		if updated, rewards, err := settleMissionPoints(meta, 0, true); err == nil || updated != nil || len(rewards) != 0 {
			t.Fatalf("invalid chest produced partial settlement: %+v, %v", rewards, err)
		}
	}
}

// Use a synthetic save so the captured request can be tested without distributing
// the private login snapshots. Other event/track entries intentionally reuse the ID.
func TestMissionRewardEventPageAll(t *testing.T) {
	s := gachaFixture(t)
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, mod, err := loginModule(blocks, missionModule)
	if err != nil || idx < 0 {
		t.Fatalf("mission module: %v", err)
	}
	groups := mustFields(mod)
	seeded := 0
	var pointsBefore uint64
	for i := range groups {
		if groups[i].Num != 13 || groups[i].Wire != 2 {
			continue
		}
		event := mustFields(groups[i].Data)
		if string(gachaBytes(groups[i].Data, 1)) != "tutorial_251223" {
			continue
		}
		if pointState := gachaBytes(groups[i].Data, 5); len(pointState) > 0 {
			pointsBefore = missionValue(mustFields(pointState), 1)
		}
		for j := range event {
			if event[j].Num != 3 || event[j].Wire != 2 {
				continue
			}
			track := mustFields(event[j].Data)
			if string(gachaBytes(event[j].Data, 1)) != "tutorial/day1" {
				continue
			}
			for k := range track {
				if track[k].Num != 3 || track[k].Wire != 2 {
					continue
				}
				m := mustFields(track[k].Data)
				id := missionValue(m, 1)
				if id < 5731 || id > 5733 {
					continue
				}
				track[k].Data, _ = setVarintField(track[k].Data, 4, 2)
				track[k].Data, _ = setVarintField(track[k].Data, 11, 0)
				track[k].Data, _ = setVarintField(track[k].Data, 15, 1)
				seeded++
			}
			event[j].Data = encodeFields(track)
		}
		groups[i].Data = encodeFields(event)
	}
	if seeded != 3 {
		t.Fatalf("seeded %d missions, want 3", seeded)
	}
	blocks, err = setLoginModule(blocks, idx, missionModule, encodeFields(groups))
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
	body := pbwire.AppendBytes(nil, 1, []byte("tutorial_251223"))
	body = pbwire.AppendBytes(body, 2, []byte("tutorial/day1"))
	req := pbwire.AppendBytes(nil, 4, body)
	oldSave := bytes.Clone(s.loginBody)

	trackState := func(login []byte) (map[uint64]uint64, uint64) {
		t.Helper()
		gs := mustFields(gachaBytes(loginModuleBlock(login, missionModule), missionModule))
		_, event, err := findMissionChild(gs, 13, pbwire.Field{Wire: 2, Data: []byte("tutorial_251223")})
		if err != nil {
			t.Fatal(err)
		}
		_, track, err := findMissionChild(event, 3, pbwire.Field{Wire: 2, Data: []byte("tutorial/day1")})
		if err != nil {
			t.Fatal(err)
		}
		status := map[uint64]uint64{}
		for _, f := range track {
			if f.Num == 3 && f.Wire == 2 {
				m := mustFields(f.Data)
				status[missionValue(m, 1)] = missionValue(m, 11)
			}
		}
		return status, missionValue(mustFields(gachaBytes(eventRawForTest(t, gs, "tutorial_251223"), 5)), 1)
	}
	_, _ = trackState(s.loginBody)

	for _, tc := range []struct {
		name string
		req  []byte
		want int
	}{
		{"missing track", pbwire.AppendBytes(nil, 4, pbwire.AppendBytes(nil, 1, []byte("tutorial_251223"))), http.StatusBadRequest},
		{"unknown event", pbwire.AppendBytes(nil, 4, pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("OtherEvent")), 2, []byte("OtherTrack"))), http.StatusBadRequest},
		{"unknown tutorial track", pbwire.AppendBytes(nil, 4, pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("tutorial_251223")), 2, []byte("tutorial/day99"))), http.StatusUnprocessableEntity},
		{"mixed with explicit id", append(bytes.Clone(req), missionTestRequest(5731)...), http.StatusBadRequest},
		{"duplicate event field", pbwire.AppendBytes(nil, 4, pbwire.AppendBytes(pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("tutorial_251223")), 1, []byte("tutorial_251223")), 2, []byte("tutorial/day1"))), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := missionTestClaim(s, tc.req)
			if w.Code != tc.want || !bytes.Equal(oldSave, s.loginBody) {
				t.Fatalf("HTTP %d, want %d; state must not change: %s", w.Code, tc.want, w.Body.String())
			}
		})
	}

	beforeInvItems, err := Inventory(oldSave)
	if err != nil {
		t.Fatal(err)
	}
	beforeInv := map[string]uint64{}
	for _, it := range beforeInvItems {
		beforeInv[it.ID] += it.Count
	}
	w := missionTestClaim(s, req)
	if w.Code != http.StatusOK {
		t.Fatalf("event page claim: HTTP %d %s", w.Code, w.Body.String())
	}
	gotItems := missionTestItems(t, w.Body.Bytes())
	if len(gotItems) == 0 {
		t.Fatal("event page claim returned no rewards")
	}
	rewardTotals := map[string]uint64{}
	for _, it := range gotItems {
		if it.Kind != "MissionPoint" {
			rewardTotals[it.ID] += it.Count
		}
	}
	afterInvItems, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	afterInv := map[string]uint64{}
	for _, it := range afterInvItems {
		afterInv[it.ID] += it.Count
	}
	for id, n := range rewardTotals {
		if afterInv[id] != beforeInv[id]+n {
			t.Fatalf("inventory %s = %d, want %d (reward %d)", id, afterInv[id], beforeInv[id]+n, n)
		}
	}
	status, pointsAfter := trackState(s.loginBody)
	for _, id := range []uint64{5731, 5732, 5733} {
		if status[id] != 1 {
			t.Fatalf("mission %d status = %d, want claimed", id, status[id])
		}
	}
	if pointsAfter != pointsBefore+30 {
		t.Fatalf("event points = %d, want %d", pointsAfter, pointsBefore+30)
	}
	persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(persisted, s.loginBody) {
		t.Fatalf("committed event page claim missing on disk: %v", err)
	}
	claimedSave := bytes.Clone(s.loginBody)
	w = missionTestClaim(s, req)
	if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(claimedSave, s.loginBody) {
		t.Fatal("repeated event page claim granted rewards or changed the save")
	}
	reloaded := &Server{loginBody: persisted, stateDir: s.stateDir, log: s.log}
	w = missionTestClaim(reloaded, req)
	if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(persisted, reloaded.loginBody) {
		t.Fatal("reloaded event page claim granted rewards twice")
	}
}

// eventRawForTest returns the decoded field #13 event body whose #1 key matches.
func eventRawForTest(t *testing.T, groups []pbwire.Field, key string) []byte {
	t.Helper()
	for _, g := range groups {
		if g.Num == 13 && g.Wire == 2 && string(gachaBytes(g.Data, 1)) == key {
			return g.Data
		}
	}
	t.Fatalf("event %s missing", key)
	return nil
}

func TestMissionRewardCapturedGuidedSelector(t *testing.T) {
	const event = "GuidedEvent_240702"
	const track = "GuidedEvent_240702/Mission"
	const id = 9990001
	req, err := hex.DecodeString("12350a124775696465644576656e745f323430373032121a4775696465644576656e745f3234303730322f4d697373696f6e18f1dee104")
	if err != nil {
		t.Fatal(err)
	}
	selector := func(event, track string, id uint64) []byte {
		body := pbwire.AppendBytes(nil, 1, []byte(event))
		body = pbwire.AppendBytes(body, 2, []byte(track))
		return pbwire.AppendBytes(nil, 2, pbwire.AppendUvarint(body, 3, id))
	}
	row := func(id, progress, points uint64, rewards ...[]byte) []byte {
		b := pbwire.AppendUvarint(nil, 1, id)
		b = pbwire.AppendBytes(b, 2, pbwire.AppendUvarint(nil, 2, 1))
		b = pbwire.AppendUvarint(b, 4, progress)
		for _, reward := range rewards {
			b = pbwire.AppendBytes(b, 8, reward)
		}
		if points > 0 {
			b = pbwire.AppendUvarint(b, 13, points)
		}
		return pbwire.AppendUvarint(b, 15, 1)
	}
	makeTrack := func(name string, rows ...[]byte) []byte {
		b := pbwire.AppendBytes(nil, 1, []byte(name))
		for _, r := range rows {
			b = pbwire.AppendBytes(b, 3, r)
		}
		return pbwire.AppendUvarint(b, 5, 2732842740)
	}
	makeEvent := func(name string, tracks ...[]byte) []byte {
		b := pbwire.AppendBytes(nil, 1, []byte(name))
		for _, tr := range tracks {
			b = pbwire.AppendBytes(b, 3, tr)
		}
		return b
	}
	award := itemMsg("gold", "Gold", 10000)
	eligible := row(id, 1, 0, award)
	sibling := row(id+1, 1, 0, award)
	wrongTrack := makeTrack("OtherTrack", eligible)
	wrongEvent := makeEvent("OtherEvent", makeTrack(track, eligible))
	module := func(targetRows ...[]byte) []byte {
		b := pbwire.AppendBytes(nil, 11, []byte{0x10, 0x01})
		b = pbwire.AppendBytes(b, 12, []byte{0x10, 0x02})
		b = pbwire.AppendBytes(b, 13, wrongEvent)
		return pbwire.AppendBytes(b, 13, makeEvent(event, wrongTrack, makeTrack(track, targetRows...)))
	}
	entry := pbwire.AppendBytes(nil, 1, []byte("gold"))
	entry = pbwire.AppendBytes(entry, 2, itemMsg("gold", "Gold", 123))
	invBlock := pbwire.AppendBytes(nil, 3, pbwire.AppendBytes(nil, 1, entry))
	makeServer := func(rows ...[]byte) *Server {
		body := pbwire.AppendBytes(nil, 2, invBlock)
		body = pbwire.AppendBytes(body, 2, pbwire.AppendBytes(nil, 9, module(rows...)))
		return &Server{loginBody: pbwire.AppendBytes(nil, 2, body), stateDir: t.TempDir(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	}
	assertNoop := func(t *testing.T, s *Server, request []byte, status int) {
		t.Helper()
		before := bytes.Clone(s.loginBody)
		w := missionTestClaim(s, request)
		if w.Code != status || !bytes.Equal(before, s.loginBody) {
			t.Fatalf("request %x: got HTTP %d, want %d with no mutation: %s", request, w.Code, status, w.Body.String())
		}
		if w.Code == http.StatusOK && len(missionTestItems(t, w.Body.Bytes())) != 0 {
			t.Fatal("no-op claim returned a reward")
		}
	}
	t.Run("scoped payout and durable idempotency", func(t *testing.T) {
		s := makeServer(eligible, sibling)
		assertNoop(t, s, selector(event, track, id+2), http.StatusUnprocessableEntity)
		assertNoop(t, s, selector(event, "OtherTrack", id), http.StatusBadRequest)
		assertNoop(t, s, selector("OtherEvent", track, id), http.StatusBadRequest)
		assertNoop(t, s, selector(event, track, 0), http.StatusBadRequest)
		assertNoop(t, s, append(bytes.Clone(req), missionTestRequest(id)...), http.StatusBadRequest)
		assertNoop(t, s, append(bytes.Clone(req), req...), http.StatusBadRequest)
		bad := pbwire.AppendBytes(nil, 1, []byte(event))
		bad = pbwire.AppendBytes(bad, 1, []byte(event)) // duplicate event, missing track
		assertNoop(t, s, pbwire.AppendBytes(nil, 2, pbwire.AppendUvarint(bad, 3, id)), http.StatusBadRequest)
		w := missionTestClaim(s, req)
		if w.Code != http.StatusOK {
			t.Fatalf("captured claim: HTTP %d %s", w.Code, w.Body.String())
		}
		items := missionTestItems(t, w.Body.Bytes())
		if len(items) != 1 || items[0].ID != "gold" || items[0].Kind != "Gold" || items[0].Count != 10000 {
			t.Fatalf("unexpected guided awards: %+v", items)
		}
		claimed, _ := setVarintField(eligible, 11, 1)
		if got := gachaBytes(loginModuleBlock(s.loginBody, 9), 9); !bytes.Equal(got, module(claimed, sibling)) {
			t.Fatal("expected exactly one claimed flag and preserved other tracks and recurring groups")
		}
		inv, err := Inventory(s.loginBody)
		if err != nil || len(inv) != 1 || inv[0].ID != "gold" || inv[0].Count != 10123 {
			t.Fatalf("inventory after claim: %+v, %v", inv, err)
		}
		persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
		if err != nil || !bytes.Equal(persisted, s.loginBody) {
			t.Fatalf("committed state missing on disk: %v", err)
		}
		reloaded := &Server{loginBody: persisted, stateDir: s.stateDir, log: s.log}
		assertNoop(t, reloaded, req, http.StatusOK)
	})
	t.Run("unmet threshold", func(t *testing.T) {
		assertNoop(t, makeServer(row(id, 0, 0, award)), req, http.StatusOK)
	})
	t.Run("duplicate row", func(t *testing.T) {
		assertNoop(t, makeServer(eligible, eligible), req, http.StatusUnprocessableEntity)
	})
	t.Run("unsupported reward is atomic", func(t *testing.T) {
		for _, unsupported := range [][]byte{itemMsg("stamina", "Stamina", 10), itemMsg("equipment_test", "Equipment", 1)} {
			assertNoop(t, makeServer(row(id, 1, 0, award, unsupported)), req, http.StatusUnprocessableEntity)
		}
		assertNoop(t, makeServer(row(id, 1, 1, award)), req, http.StatusUnprocessableEntity)
	})
}
