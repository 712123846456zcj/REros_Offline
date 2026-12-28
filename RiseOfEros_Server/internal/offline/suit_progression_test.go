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

func suitProgressionRequest(t *testing.T, s *Server, action string, body []byte, status int) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	path := "/player/battle_suit/" + awakeTestSuit + "/" + action
	s.handleBattleSuit(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	if rec.Code != status {
		t.Fatalf("%s status=%d, want %d: %q", action, rec.Code, status, rec.Body.Bytes())
	}
	return rec.Body.Bytes()
}

func giveSuitProgressionFixtures(t *testing.T, s *Server, costs ...gachaCost) {
	t.Helper()
	for _, cost := range costs {
		var err error
		s.loginBody, _, err = GiveItem(s.loginBody, cost.id, cost.kind, int64(cost.count))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestBattleSuitBreakthroughRouteAndLevelCap(t *testing.T) {
	s := awakeFixture(t, 3, 0, 0, 1000000)
	s.suitTotals = make([]uint64, 70)
	for i := range s.suitTotals {
		s.suitTotals[i] = uint64(i) * 1000
	}
	s.suitItemExp = map[string]uint64{"exp_suit_3": 30000}
	suitSetCustom(t, s, awakeTestSuit, map[string]string{"Level": "6", "BreakThroughLevel": "0", "Exp": "55"})
	giveSuitProgressionFixtures(t, s,
		gachaCost{"exp_suit_3", "BattleSuitExp", 10},
		gachaCost{"break_through_defense_0", "BattleSuitBreakThrough", 10},
		gachaCost{"break_through_defense_1", "BattleSuitBreakThrough", 10},
		gachaCost{"break_through_spirit_0", "BattleSuitBreakThrough", 10},
	)
	before := bytes.Clone(s.loginBody)
	suitProgressionRequest(t, s, "break_through", nil, http.StatusConflict)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("failed low-level breakthrough mutated the save")
	}
	up := func(lv uint64, status int) {
		suitProgressionRequest(t, s, "upgrade", suitUpgradeReq(lv, 0, suitPay{"exp_suit_3", "BattleSuitExp", 3}), status)
	}
	up(6, http.StatusOK)
	state := suitCustomOf(t, s.loginBody, awakeTestSuit)
	if lv, xp := suitCustomDataValue(state, "Level"), suitCustomDataValue(state, "Exp"); lv != "20" || xp != "0" {
		t.Fatalf("level/exp=%s/%s, want 20/0", lv, xp)
	}
	before = bytes.Clone(s.loginBody)
	up(20, http.StatusConflict)
	suitProgressionRequest(t, s, "break_through", []byte{0x10, 0x00}, http.StatusBadRequest)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("invalid requests changed the save")
	}
	delta := suitProgressionRequest(t, s, "break_through", nil, http.StatusOK)
	dm := deltaMods(t, delta)
	if len(dm[3]) == 0 || len(dm[5]) == 0 {
		t.Fatal("missing inventory or suit in breakthrough delta")
	}
	for id, want := range map[string]uint64{"break_through_defense_0": 2, "break_through_defense_1": 2, "break_through_spirit_0": 2, "gold": 940000, "exp_suit_3": 7} {
		if got := invCount(t, s.loginBody, id); got != want {
			t.Errorf("%s=%d, want %d", id, got, want)
		}
	}
	state = suitCustomOf(t, s.loginBody, awakeTestSuit)
	for k, want := range map[string]string{"BreakThroughLevel": "1", "Level": "20", "Exp": "0", "Rarity": "2", "Rank": "3", "Skill0": "1"} {
		if got := suitCustomDataValue(state, k); got != want {
			t.Errorf("%s=%s, want %s", k, got, want)
		}
	}
	before = bytes.Clone(s.loginBody)
	suitProgressionRequest(t, s, "break_through", nil, http.StatusConflict)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("replayed breakthrough changed state")
	}
	up(20, http.StatusOK)
	if lv := suitCustomDataValue(suitCustomOf(t, s.loginBody, awakeTestSuit), "Level"); lv != "40" {
		t.Fatalf("level after breakthrough=%s, want 40", lv)
	}
	suitProgressionRequest(t, s, "break_through", pbwire.AppendUvarint(nil, 1, 1), http.StatusConflict) // next stage is missing materials
	data, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(data, s.loginBody) {
		t.Fatalf("persisted snapshot differs: %v", err)
	}
}

func TestBattleSuitEvolveRoute(t *testing.T) {
	s := awakeFixture(t, 5, 0, 0, 150001)
	suitSetCustom(t, s, awakeTestSuit, map[string]string{"BreakThroughLevel": "1", "Exp": "777"})
	giveSuitProgressionFixtures(t, s, gachaCost{"evolve_key_SSR", "BattleSuitEvolve", 3}, gachaCost{"evolve_defense_SSR_1", "BattleSuitEvolve", 11}, gachaCost{"evolve_defense_SSR_0", "BattleSuitEvolve", 19})
	before := bytes.Clone(s.loginBody)
	suitProgressionRequest(t, s, "evolve", nil, http.StatusConflict)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("rank rejection spent materials")
	}
	suitSetCustom(t, s, awakeTestSuit, map[string]string{"Rank": "6"})
	before = bytes.Clone(s.loginBody)
	suitProgressionRequest(t, s, "evolve", nil, http.StatusConflict)
	suitProgressionRequest(t, s, "evolve", []byte{0x08, 0x02}, http.StatusBadRequest)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("inventory or malformed request rejection spent materials")
	}
	giveSuitProgressionFixtures(t, s, gachaCost{"evolve_defense_SSR_0", "BattleSuitEvolve", 2})
	old := suitCustomOf(t, s.loginBody, awakeTestSuit)
	delta := suitProgressionRequest(t, s, "evolve", nil, http.StatusOK)
	mods := deltaMods(t, delta)
	if len(mods[3]) == 0 || len(mods[5]) == 0 {
		t.Fatal("missing inventory or suit in evolve delta")
	}
	for _, item := range []string{"gold", "evolve_key_SSR", "evolve_defense_SSR_0", "evolve_defense_SSR_1"} {
		if got := invCount(t, s.loginBody, item); got != 1 {
			t.Errorf("%s=%d, want 1", item, got)
		}
	}
	want, _, err := setSuitCustomData(old, map[string]string{"Rarity": "3"})
	if err != nil || !bytes.Equal(want, suitCustomOf(t, s.loginBody, awakeTestSuit)) {
		t.Fatal("evolve changed fields other than rarity")
	}
	before = bytes.Clone(s.loginBody)
	suitProgressionRequest(t, s, "evolve", nil, http.StatusConflict)
	data, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(data, before) || !bytes.Equal(before, s.loginBody) {
		t.Fatalf("persisted snapshot differs after evolve/replay: %v", err)
	}
}

func TestBattleSuitProgressionTables(t *testing.T) {
	r, err := suitProgression()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.breaks) != 705 || len(r.evolve) != 282 {
		t.Fatalf("progression costs: breakthrough=%d evolve=%d", len(r.breaks), len(r.evolve))
	}
	for i, want := range []uint64{20, 40, 50, 60, 65, 70} {
		if got := r.caps[i]; got.level != want || got.canBreak != (i < 5) {
			t.Errorf("stage %d = %+v", i, got)
		}
	}
}
