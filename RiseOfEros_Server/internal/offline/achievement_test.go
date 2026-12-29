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
	"reflect"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const achievementRewardPath = "/player/achieve_mission/reward"

func achievementTestEntry(id string, count, completed, rewarded uint64, reward stageRewardItem) []byte {
	criteria := pbwire.AppendBytes(nil, 1, []byte("FixtureCriteria"))
	criteria = pbwire.AppendUvarint(criteria, 2, 1)
	m := pbwire.AppendBytes(nil, 1, []byte(id))
	m = pbwire.AppendBytes(m, 3, []byte("4001")) // group ID is not request ID
	m = pbwire.AppendBytes(m, 7, criteria)
	m = pbwire.AppendUvarint(m, 9, count)
	m = pbwire.AppendUvarint(m, 10, rewarded)
	if reward.ID != "" {
		m = pbwire.AppendBytes(m, 11, itemMsg(reward.ID, reward.Kind, reward.Count))
	}
	return pbwire.AppendUvarint(m, 14, completed)
}

func achievementTestFixture(t *testing.T, entries ...[]byte) *Server {
	t.Helper()
	var module, inv, blocks []byte
	for _, m := range entries {
		module = pbwire.AppendBytes(module, 1, m)
	}
	for _, item := range []stageRewardItem{{"gold", "Gold", 500}, {"gem", "Gem", 42}, {"gacha_ticket_resident", "GachaTicket", 2}} {
		inv = pbwire.AppendBytes(inv, 1, gachaEntry(item.ID, itemMsg(item.ID, item.Kind, item.Count)))
	}
	for _, m := range []struct {
		num  int
		data []byte
	}{
		{3, inv}, {9, pbwire.AppendUvarint(nil, 100, 1)}, {20, module},
	} {
		blocks = pbwire.AppendBytes(blocks, 2, pbwire.AppendBytes(nil, m.num, m.data))
	}
	s := &Server{loginBody: pbwire.AppendBytes(nil, 2, blocks), log: slog.New(slog.NewTextHandler(io.Discard, nil)), stateDir: t.TempDir()}
	if err := s.writeLoginStateLocked(s.loginBody); err != nil {
		t.Fatal(err)
	}
	return s
}

func achievementTestRequest(ids ...string) []byte {
	var req []byte
	for _, id := range ids {
		req = pbwire.AppendBytes(req, 1, []byte(id))
	}
	return req
}

func achievementTestClaim(s *Server, method string, req []byte, nonce string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, achievementRewardPath, bytes.NewReader(req))
	if nonce != "" {
		r.Header.Set("Nonce", nonce)
	}
	s.Handler().ServeHTTP(w, r)
	return w
}

func achievementTestModule(t *testing.T, login []byte) map[string][]byte {
	t.Helper()
	entries := map[string][]byte{}
	for _, f := range mustFields(gachaBytes(loginModuleBlock(login, achievementModule), achievementModule)) {
		if f.Num == 1 && f.Wire == 2 {
			entries[protoStringField(f.Data, 1)] = f.Data
		}
	}
	return entries
}

func TestAchievementRewardCapturedBatch(t *testing.T) {
	ids := []string{"4001", "7001", "17001", "25001", "1000001", "7922001"}
	want := []stageRewardItem{{"gold", "Gold", 1000}, {"gem", "Gem", 100}, {"gem", "Gem", 30}, {"badge_LevelUpEros_0", "Badge", 1}, {"gacha_ticket_resident", "GachaTicket", 10}, {"gem", "Gem", 100}}
	var entries [][]byte
	for i, id := range ids {
		entries = append(entries, achievementTestEntry(id, 1, 1, 0, want[i]))
	}
	other := achievementTestEntry("400001", 2, 1, 0, stageRewardItem{"gem", "Gem", 200})
	s := achievementTestFixture(t, append(entries, other)...)
	before := s.loginBody
	req, err := hex.DecodeString("0a04343030310a04373030310a0531373030310a0532353030310a07313030303030310a0737393232303031")
	if err != nil {
		t.Fatal(err)
	}
	w := achievementTestClaim(s, http.MethodPost, req, "103")
	if w.Code != http.StatusOK {
		t.Fatalf("reward failed: %d %s", w.Code, w.Body.String())
	}
	if got := missionTestItems(t, w.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("rewards = %+v, want %+v", got, want)
	}
	delta := mustFields(w.Body.Bytes())
	if missionValue(delta, 4) != 104 || missionValue(delta, 5) != 1 {
		t.Fatal("missing newer sync nonce")
	}
	mods := map[int][]byte{}
	for _, f := range delta {
		if f.Num == 2 && f.Wire == 2 {
			m := mustFields(f.Data)
			if len(m) != 1 {
				t.Fatal("unexpected update shape")
			}
			mods[m[0].Num] = f.Data
		}
	}
	if len(mods) != 2 || !bytes.Equal(mods[3], loginModuleBlock(s.loginBody, 3)) || !bytes.Equal(mods[20], loginModuleBlock(s.loginBody, 20)) {
		t.Fatal("expected only the current inventory and achievement modules")
	}
	persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(persisted, s.loginBody) || !bytes.Equal(loginModuleBlock(before, 9), loginModuleBlock(persisted, 9)) {
		t.Fatalf("wrong persisted state: %v", err)
	}
	claimed := achievementTestModule(t, persisted)
	for i, id := range ids {
		expected, _ := setVarintField(entries[i], 10, 1)
		if !bytes.Equal(expected, claimed[id]) {
			t.Fatalf("unexpected changes to achievement %s", id)
		}
	}
	if !bytes.Equal(claimed["400001"], other) {
		t.Fatal("same group ID was accidentally claimed")
	}
	items, err := Inventory(persisted)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]uint64{}
	for _, it := range items {
		counts[it.ID] = it.Count
	}
	if !reflect.DeepEqual(counts, map[string]uint64{"gold": 1500, "gem": 272, "gacha_ticket_resident": 12, "badge_LevelUpEros_0": 1}) {
		t.Fatalf("wrong balances: %v", counts)
	}
	reloaded := &Server{loginBody: persisted, stateDir: s.stateDir, log: s.log}
	w = achievementTestClaim(reloaded, http.MethodPost, req, "104")
	if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(reloaded.loginBody, persisted) {
		t.Fatalf("claim replay changed state or reissued rewards: HTTP %d", w.Code)
	}
}

func TestAchievementRewardSingleAndEligibility(t *testing.T) {
	reward := stageRewardItem{"gold", "Gold", 1000}
	s := achievementTestFixture(t,
		achievementTestEntry("4001", 1, 1, 0, reward),
		achievementTestEntry("uncompleted", 1, 0, 0, reward),
		achievementTestEntry("below", 0, 1, 0, reward),
		achievementTestEntry("claimed", 1, 1, 1, reward),
	)
	for _, id := range []string{"uncompleted", "below", "claimed"} {
		before := s.loginBody
		w := achievementTestClaim(s, http.MethodPost, achievementTestRequest(id), "")
		if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 || !bytes.Equal(before, s.loginBody) {
			t.Fatalf("ineligible %s: HTTP %d and unexpected state", id, w.Code)
		}
	}
	w := achievementTestClaim(s, http.MethodPost, []byte{0x0a, 0x04, '4', '0', '0', '1'}, "")
	if w.Code != http.StatusOK || !reflect.DeepEqual(missionTestItems(t, w.Body.Bytes()), []stageRewardItem{reward}) {
		t.Fatalf("captured single reward failed: HTTP %d", w.Code)
	}
	w = achievementTestClaim(s, http.MethodPost, achievementTestRequest("4001", "4001"), "")
	if w.Code != http.StatusOK || len(missionTestItems(t, w.Body.Bytes())) != 0 {
		t.Fatalf("duplicate claim failed: HTTP %d", w.Code)
	}
}

func TestAchievementRewardInvalidBatchIsAtomic(t *testing.T) {
	reward := stageRewardItem{"gold", "Gold", 1000}
	duplicate := achievementTestEntry("duplicate", 1, 1, 0, reward)
	s := achievementTestFixture(t, achievementTestEntry("4001", 1, 1, 0, reward), duplicate, duplicate,
		achievementTestEntry("unsupported", 1, 1, 0, stageRewardItem{"familia_infamilia", "FamiliaStar", 6}),
		achievementTestEntry("missing-reward", 1, 1, 0, stageRewardItem{}))
	before := s.loginBody
	for _, tc := range []struct {
		method string
		req    []byte
		nonce  string
		want   int
	}{
		{http.MethodGet, nil, "", http.StatusMethodNotAllowed},
		{http.MethodPost, nil, "", http.StatusBadRequest},
		{http.MethodPost, []byte{0x0a, 0x01, 0xff}, "", http.StatusBadRequest},
		{http.MethodPost, pbwire.AppendBytes(nil, 2, []byte("4001")), "", http.StatusBadRequest},
		{http.MethodPost, achievementTestRequest("4001"), "2147483647", http.StatusBadRequest},
		{http.MethodPost, achievementTestRequest("4001", "unknown"), "", http.StatusUnprocessableEntity},
		{http.MethodPost, achievementTestRequest("4001", "duplicate"), "", http.StatusUnprocessableEntity},
		{http.MethodPost, achievementTestRequest("4001", "unsupported"), "", http.StatusUnprocessableEntity},
		{http.MethodPost, achievementTestRequest("4001", "missing-reward"), "", http.StatusUnprocessableEntity},
	} {
		w := achievementTestClaim(s, tc.method, tc.req, tc.nonce)
		if w.Code != tc.want || !bytes.Equal(before, s.loginBody) || s.rev != 0 {
			t.Fatalf("request %x: got status %d, want %d without state or revision changes", tc.req, w.Code, tc.want)
		}
	}
	path := filepath.Join(s.stateDir, "login.proto")
	persisted, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, persisted) {
		t.Fatalf("invalid claim changed the file: %v", err)
	}
	s.stateDir = path // Not a directory; the transaction cannot write a replacement file.
	w := achievementTestClaim(s, http.MethodPost, achievementTestRequest("4001"), "103")
	if w.Code != http.StatusInternalServerError || !bytes.Equal(before, s.loginBody) || s.rev != 0 {
		t.Fatalf("failed write mutated state: HTTP %d", w.Code)
	}
}
