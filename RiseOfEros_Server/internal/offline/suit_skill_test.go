package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func skillUpgradeReq(source, target uint64) []byte {
	b := pbwire.AppendUvarint(nil, 1, source)
	return pbwire.AppendUvarint(b, 2, target)
}

func TestBattleSuitSkillUpgrade(t *testing.T) {
	s := awakeFixture(t, 3, 0, 0, 100000)
	s.items = []ItemRow{{ID: awakeTestSuit, Kind: "suit", Rarity: "2"}}
	before := append([]byte(nil), s.loginBody...)
	delta, status, err := s.commitBattleSuitSkillUpgradeLocked(awakeTestSuit, 0, skillUpgradeReq(1, 2))
	if err != nil || status != http.StatusOK || len(delta) == 0 {
		t.Fatalf("skill upgrade status=%d err=%v delta=%d", status, err, len(delta))
	}
	if got := suitCustomDataValue(suitCustomOf(t, s.loginBody, awakeTestSuit), "Skill0"); got != "2" {
		t.Fatalf("Skill0=%q, want 2", got)
	}
	if got := invCount(t, s.loginBody, "gold"); got != 90000 {
		t.Fatalf("gold=%d, want 90000", got)
	}
	if bytes.Equal(before, s.loginBody) {
		t.Fatal("skill upgrade did not persist a changed snapshot")
	}
	mods := deltaMods(t, delta)
	if mods[3] == nil || mods[5] == nil {
		t.Fatalf("delta missing inventory/suit modules: %v", deltaModuleNums(mods))
	}
}

func TestBattleSuitSkillUpgradeRouteAndReplayProtection(t *testing.T) {
	s := awakeFixture(t, 3, 0, 0, 100000)
	s.items = []ItemRow{{ID: awakeTestSuit, Kind: "suit", Rarity: "2"}}
	body := skillUpgradeReq(1, 2)
	path := "/player/battle_suit/" + awakeTestSuit + "/skill/0/upgrade"
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("route status=%d body=%q", w.Code, w.Body.String())
	}
	if got := suitCustomDataValue(suitCustomOf(t, s.loginBody, awakeTestSuit), "Skill0"); got != "2" {
		t.Fatalf("route Skill0=%q, want 2", got)
	}
	before := invCount(t, s.loginBody, "gold")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	if w.Code != http.StatusConflict || invCount(t, s.loginBody, "gold") != before {
		t.Fatalf("replayed skill upgrade status=%d gold=%d, want 409/%d", w.Code, invCount(t, s.loginBody, "gold"), before)
	}
}

func TestBattleSuitSkillUpgradeValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
		body  []byte
		rank  int
		gold  uint64
		want  int
	}{
		{"bad source", 0, skillUpgradeReq(2, 3), 3, 100000, http.StatusConflict},
		{"bad gap", 0, skillUpgradeReq(1, 3), 3, 100000, http.StatusBadRequest},
		{"cap", 0, skillUpgradeReq(4, 5), 3, 100000, http.StatusConflict},
		{"bad index", 4, skillUpgradeReq(1, 2), 3, 100000, http.StatusBadRequest},
		{"not enough gold", 0, skillUpgradeReq(1, 2), 3, 9999, http.StatusConflict},
		{"unknown field", 0, []byte{8, 1, 16, 2, 24, 1}, 3, 100000, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := awakeFixture(t, tc.rank, 0, 0, tc.gold)
			s.items = []ItemRow{{ID: awakeTestSuit, Kind: "suit", Rarity: "2"}}
			before := append([]byte(nil), s.loginBody...)
			_, status, err := s.commitBattleSuitSkillUpgradeLocked(awakeTestSuit, tc.index, tc.body)
			if status != tc.want || err == nil {
				t.Fatalf("status=%d err=%v, want %d", status, err, tc.want)
			}
			if !bytes.Equal(before, s.loginBody) || s.rev != 0 {
				t.Fatal("rejected skill upgrade modified state")
			}
		})
	}
}
