package offline

import (
	"bytes"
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
	if len(rewardTotals) != 3 || rewardTotals["gold"] != gold || rewardTotals["stamina_can_2"] != 1 || rewardTotals["daily"] != points {
		t.Fatalf("unexpected batch rewards: %+v", rewardTotals)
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
