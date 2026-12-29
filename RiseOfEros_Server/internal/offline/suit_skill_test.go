package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
	delta, status, err := s.commitBattleSuitSkillUpgradeLocked(awakeTestSuit, 0, skillUpgradeReq(1, 2), 0)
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
		{"zero source", 0, skillUpgradeReq(0, 3), 3, 100000, http.StatusBadRequest},
		{"same levels", 0, skillUpgradeReq(1, 1), 3, 100000, http.StatusBadRequest},
		{"reverse levels", 0, skillUpgradeReq(3, 1), 3, 100000, http.StatusBadRequest},
		{"overflow levels", 0, skillUpgradeReq(^uint64(0), 0), 3, 100000, http.StatusBadRequest},
		{"duplicate source", 0, []byte{8, 1, 8, 1, 16, 3}, 3, 100000, http.StatusBadRequest},
		{"batch beyond cap", 0, skillUpgradeReq(1, 5), 3, 100000, http.StatusConflict},
		{"batch gold short", 0, skillUpgradeReq(1, 4), 3, 59999, http.StatusConflict},
		{"cap", 0, skillUpgradeReq(4, 5), 3, 100000, http.StatusConflict},
		{"bad index", 4, skillUpgradeReq(1, 2), 3, 100000, http.StatusBadRequest},
		{"not enough gold", 0, skillUpgradeReq(1, 2), 3, 9999, http.StatusConflict},
		{"unknown field", 0, []byte{8, 1, 16, 2, 24, 1}, 3, 100000, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := awakeFixture(t, tc.rank, 0, 0, tc.gold)
			s.items = []ItemRow{{ID: awakeTestSuit, Kind: "suit", Rarity: "2"}}
			before := append([]byte(nil), s.loginBody...)
			_, status, err := s.commitBattleSuitSkillUpgradeLocked(awakeTestSuit, tc.index, tc.body, 0)
			if status != tc.want || err == nil {
				t.Fatalf("status=%d err=%v, want %d", status, err, tc.want)
			}
			if !bytes.Equal(before, s.loginBody) || s.rev != 0 {
				t.Fatal("rejected skill upgrade modified state")
			}
		})
	}
}

func TestBattleSuitSkillUpgradeBatch(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		slot                 int
		setupCost, batchCost uint64
		body                 []byte
		level                string
	}{
		{"normal partial batch", 0, 0, 30000, []byte{8, 1, 16, 3}, "3"},
		{"captured special max", 1, 75000, 402600, []byte{8, 3, 16, 7}, "7"},
		{"captured ultimate max", 2, 180000, 966240, []byte{8, 3, 16, 7}, "7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := awakeFixture(t, 6, 0, 0, tc.setupCost+tc.batchCost+123)
			s.items = []ItemRow{{ID: awakeTestSuit, Kind: "suit", Rarity: "2"}}
			// Set up the same source levels observed in the capture.
			if tc.setupCost > 0 {
				for start := uint64(1); start < 3; start++ {
					if _, status, err := s.commitBattleSuitSkillUpgradeLocked(awakeTestSuit, tc.slot, skillUpgradeReq(start, start+1), 0); err != nil || status != http.StatusOK {
						t.Fatalf("setup upgrade status=%d err=%v", status, err)
					}
				}
			}
			if got := invCount(t, s.loginBody, "gold"); got != tc.batchCost+123 {
				t.Fatalf("setup gold=%d, want %d", got, tc.batchCost+123)
			}
			before := suitCustomOf(t, s.loginBody, awakeTestSuit)
			path := "/player/battle_suit/" + awakeTestSuit + "/skill/" + strconv.Itoa(tc.slot) + "/upgrade"
			post := func() *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(tc.body))
				r.Header.Set("Nonce", "180")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			w := post()
			if w.Code != http.StatusOK || s.rev != 181 {
				t.Fatalf("batch status=%d rev=%d", w.Code, s.rev)
			}
			persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
			if err != nil || !bytes.Equal(s.loginBody, persisted) || invCount(t, persisted, "gold") != 123 {
				t.Fatalf("batch not persisted with correct total: %v", err)
			}
			mods := deltaMods(t, w.Body.Bytes())
			if len(mods) != 2 || !bytes.Equal(mods[3], loginModuleBlock(persisted, 3)) || !bytes.Equal(mods[5], loginModuleBlock(persisted, 5)) {
				t.Fatal("batch delta differs from saved inventory/suits")
			}
			after := suitCustomOf(t, persisted, awakeTestSuit)
			for i := range 4 {
				key := "Skill" + strconv.Itoa(i)
				want := suitCustomDataValue(before, key)
				if i == tc.slot {
					want = tc.level
				}
				if got := suitCustomDataValue(after, key); got != want {
					t.Fatalf("%s=%q, want %q", key, got, want)
				}
			}
			if replay := post(); replay.Code != http.StatusConflict || !bytes.Equal(persisted, s.loginBody) || s.rev != 181 {
				t.Fatalf("replayed batch changed state: HTTP %d", replay.Code)
			}
		})
	}
}

func TestBattleSuitSkillUpgradeBatchWriteFailure(t *testing.T) {
	s := awakeFixture(t, 6, 0, 0, 100000)
	s.items = []ItemRow{{ID: awakeTestSuit, Kind: "suit", Rarity: "2"}}
	before := bytes.Clone(s.loginBody)
	if err := s.writeLoginStateLocked(before); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.stateDir, "login.proto")
	s.stateDir = path // Not a directory; no replacement file can be written.
	if _, status, err := s.commitBattleSuitSkillUpgradeLocked(awakeTestSuit, 0, skillUpgradeReq(1, 4), 180); status != http.StatusInternalServerError || err == nil {
		t.Fatalf("write failure status=%d err=%v", status, err)
	}
	persisted, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, persisted) || !bytes.Equal(before, s.loginBody) || s.rev != 0 {
		t.Fatalf("failed batch changed currency, skill or revision: %v", err)
	}
}
