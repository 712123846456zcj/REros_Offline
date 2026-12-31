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

func towerModuleOf(t *testing.T, s *Server) []byte {
	t.Helper()
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, mod, err := loginModule(blocks, 23)
	if err != nil || len(mod) == 0 {
		t.Fatalf("module 23 missing: %v", err)
	}
	return mod
}

func towerTeamsFromModule(t *testing.T, mod []byte) [][]byte {
	t.Helper()
	fields, err := pbwire.Decode(mod)
	if err != nil {
		t.Fatal(err)
	}
	var teams [][]byte
	for _, f := range fields {
		if f.Num == 1 && f.Wire == 2 {
			teams = append(teams, f.Data)
		}
	}
	return teams
}

func makeTowerTeamRequest(idx uint64, teamName, suit, artifact, familia string) []byte {
	member := pbwire.AppendBytes(nil, 1, []byte(suit))
	member = pbwire.AppendBytes(member, 2, []byte(artifact))
	wave := pbwire.AppendBytes(nil, 1, member)
	wave = pbwire.AppendBytes(wave, 2, []byte(familia))
	team := pbwire.AppendBytes(nil, 1, []byte(teamName))
	team = pbwire.AppendBytes(team, 2, wave)
	req := pbwire.AppendUvarint(nil, 1, idx)
	return pbwire.AppendBytes(req, 2, team)
}

func postTowerTeamSet(t *testing.T, s *Server, body []byte) (int, []byte) {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tower_team/set", bytes.NewReader(body)))
	return w.Code, w.Body.Bytes()
}

func TestTowerTeamSetPersistsAndReturnsModuleDelta(t *testing.T) {
	s, dir := teamFixture(t)
	// login.proto 中队伍名为 GBK 编码「第1队」。
	teamName := string([]byte{0xb5, 0xda, '1', 0xb6, 0xd3})
	before := towerTeamsFromModule(t, towerModuleOf(t, s))
	if len(before) != 6 {
		t.Fatalf("initial tower teams = %d, want 6", len(before))
	}
	req := makeTowerTeamRequest(0, teamName, "suit_TowerTest_A", "artifact_TowerTest_A", "familia_tower_1")
	code, body := postTowerTeamSet(t, s, req)
	if code != http.StatusOK {
		t.Fatalf("status = %d body=%s", code, body)
	}
	if len(body) == 0 {
		t.Fatal("empty response body")
	}
	top, err := pbwire.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	var mod23 []byte
	var rev, sync uint64
	for _, f := range top {
		switch {
		case f.Num == 2 && f.Wire == 2:
			inner, err := pbwire.Decode(f.Data)
			if err == nil {
				for _, g := range inner {
					if g.Num == 23 && g.Wire == 2 {
						mod23 = g.Data
					}
				}
			}
		case f.Num == 4 && f.Wire == 0:
			rev = f.Var
		case f.Num == 5 && f.Wire == 0:
			sync = f.Var
		}
	}
	if len(mod23) == 0 {
		t.Fatal("response delta missing module 23")
	}
	if rev == 0 || sync != 1 {
		t.Fatalf("revision/sync = %d/%d, want nonzero/1", rev, sync)
	}
	teams := towerTeamsFromModule(t, mod23)
	if len(teams) != 6 {
		t.Fatalf("delta tower teams = %d, want 6", len(teams))
	}
	if got := protoStringField(teams[0], 1); got != teamName {
		t.Fatalf("team 0 name = %q, want %q", got, teamName)
	}
	if !bytes.Contains(teams[0], []byte("suit_TowerTest_A")) ||
		!bytes.Contains(teams[0], []byte("artifact_TowerTest_A")) ||
		!bytes.Contains(teams[0], []byte("familia_tower_1")) {
		t.Fatal("team 0 does not contain submitted member/familia data")
	}
	// 其他队伍保持原样。
	if !bytes.Equal(teams[1], before[1]) {
		t.Fatal("team 1 was modified unexpectedly")
	}

	// 落盘验证。
	state, err := os.ReadFile(filepath.Join(dir, "state", "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(state, []byte("suit_TowerTest_A")) {
		t.Fatal("tower team not persisted to state/login.proto")
	}
	persisted := towerTeamsFromModule(t, towerModuleOf(t, s))
	if len(persisted) != 6 || !bytes.Equal(persisted[0], teams[0]) {
		t.Fatal("in-memory login snapshot does not match delta")
	}
}

func TestTowerTeamSetRejectsMissingTeam(t *testing.T) {
	s, _ := teamFixture(t)
	code, _ := postTowerTeamSet(t, s, []byte{0x08, 0x01})
	if code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", code)
	}
}

func TestTowerLeaderboardReturnsPermanentEvents(t *testing.T) {
	s, _ := teamFixture(t)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tower/leaderboard", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	top, err := pbwire.Decode(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	events := map[string]bool{}
	var expire uint64
	for _, f := range top {
		switch {
		case f.Num == 1 && f.Wire == 2:
			key := protoStringField(f.Data, 1)
			if key != "" {
				events[key] = true
			}
		case f.Num == 3 && f.Wire == 0:
			expire = f.Var
		}
	}
	for _, want := range []string{"TowerRealm32", "TowerDefinitive"} {
		if !events[want] {
			t.Fatalf("leaderboard events = %v, missing %s", events, want)
		}
	}
	if expire != shopPermanentEnd {
		t.Fatalf("expire = %d, want %d", expire, shopPermanentEnd)
	}
}

func towerFloorState(t *testing.T, mod []byte, stageID string) (cleared bool, score uint64, found bool) {
	t.Helper()
	fields, err := pbwire.Decode(mod)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ev, err := pbwire.Decode(f.Data)
		if err != nil || len(ev) < 2 {
			continue
		}
		tower, err := pbwire.Decode(ev[1].Data)
		if err != nil {
			continue
		}
		for _, tf := range tower {
			if tf.Num != 1 || tf.Wire != 2 {
				continue
			}
			ce, err := pbwire.Decode(tf.Data)
			if err != nil || len(ce) < 2 {
				continue
			}
			ch, err := pbwire.Decode(ce[1].Data)
			if err != nil {
				continue
			}
			for _, cf := range ch {
				if cf.Num != 1 || cf.Wire != 2 {
					continue
				}
				fe, err := pbwire.Decode(cf.Data)
				if err != nil || len(fe) < 2 || protoStringField(cf.Data, 1) != stageID {
					continue
				}
				floor, err := pbwire.Decode(fe[1].Data)
				if err != nil {
					continue
				}
				found = true
				for _, ff := range floor {
					switch {
					case ff.Num == 1 && ff.Wire == 0:
						cleared = ff.Var != 0
					case ff.Num == 2 && ff.Wire == 0:
						score = ff.Var
					}
				}
				return cleared, score, true
			}
		}
	}
	return false, 0, false
}

func deltaModule37(t *testing.T, body []byte) []byte {
	t.Helper()
	top, err := pbwire.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range top {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		inner, err := pbwire.Decode(f.Data)
		if err != nil {
			continue
		}
		for _, g := range inner {
			if g.Num == 37 && g.Wire == 2 {
				return g.Data
			}
		}
	}
	return nil
}

func TestTowerStageClearSettlesFirstRewardAndFloorState(t *testing.T) {
	s, dir := teamFixture(t)
	body := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("Tower")), 3, []byte("TowerDefinitiveF1"))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/stage/TowerDefinitiveF1", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	resp := w.Body.Bytes()
	if len(resp) == 0 || len(resp) > 100000 {
		t.Fatalf("unexpected tower clear response size = %d", len(resp))
	}
	items := towerTestRewards(t, resp)
	if len(items) != 2 || items[0] != (stageRewardItem{"gem", "Gem", 50}) || items[1] != (stageRewardItem{"energy_suit_Ines_3", "BattleSuitEnergy", 100}) {
		t.Fatalf("tower rewards = %+v, want 50 gem + 100 Ines_3 fragment", items)
	}
	mod37 := deltaModule37(t, resp)
	if len(mod37) == 0 {
		t.Fatal("tower clear response missing module 37")
	}
	if cleared, score, found := towerFloorState(t, mod37, "TowerDefinitiveF1"); !found || !cleared || score < towerFloorClearScore {
		t.Fatalf("delta floor state = (%v,%d,%v), want cleared & score>=%d", cleared, score, found, towerFloorClearScore)
	}
	_, liveBlocks, liveErr := splitBlk2(s.loginBody)
	if liveErr != nil {
		t.Fatal(liveErr)
	}
	_, _, liveMod37, liveErr := loginModule(liveBlocks, 37)
	if liveErr != nil {
		t.Fatal(liveErr)
	}
	if cleared, score, found := towerFloorState(t, liveMod37, "TowerDefinitiveF1"); !found || !cleared || score < towerFloorClearScore {
		t.Fatalf("in-memory floor state = (%v,%d,%v), want cleared & score>=%d", cleared, score, found, towerFloorClearScore)
	}
	state, err := os.ReadFile(filepath.Join(dir, "state", "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	_, blocks, err := splitBlk2(state)
	if err != nil {
		t.Fatal(err)
	}
	_, _, savedMod37, err := loginModule(blocks, 37)
	if err != nil || len(savedMod37) == 0 {
		t.Fatalf("saved module 37 missing: %v", err)
	}
	if cleared, score, found := towerFloorState(t, savedMod37, "TowerDefinitiveF1"); !found || !cleared || score < towerFloorClearScore {
		t.Fatalf("saved floor state = (%v,%d,%v)", cleared, score, found)
	}
	// 再次通关：200、仍返回合法 delta，但不重复发首通奖励。
	w2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(w2, httptest.NewRequest(http.MethodPatch, "/stage/TowerDefinitiveF1", bytes.NewReader(body)))
	if w2.Code != http.StatusOK {
		t.Fatalf("second clear status = %d", w2.Code)
	}
	if again := towerTestRewards(t, w2.Body.Bytes()); len(again) != 0 {
		t.Fatalf("second clear granted rewards again: %+v", again)
	}
}

func TestTowerStageClearRejectsMissingFloor(t *testing.T) {
	s, _ := teamFixture(t)
	// 奖励表存在但模块 37 中没有该楼层：返回 404，不改存档。
	delete(s.stageRewards, "NoSuchTowerFloor")
	s.stageRewards["TowerNoSuchFloor"] = &stageReward{ID: "TowerNoSuchFloor", First: []stageRewardItem{{"gem", "Gem", 1}}}
	before := append([]byte(nil), s.loginBody...)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/stage/TowerNoSuchFloor", bytes.NewReader(nil)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("login snapshot modified after rejected tower clear")
	}
}
func towerTestRewards(t *testing.T, delta []byte) []stageRewardItem {
	t.Helper()
	var out []stageRewardItem
	for _, f := range mustFields(gachaBytes(gachaBytes(delta, 1), 4)) {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		it, ok := parseStageRewardItem(gachaBytes(gachaBytes(f.Data, 1), 1))
		if !ok {
			t.Fatalf("invalid tower reward event: %x", f.Data)
		}
		out = append(out, it)
	}
	return out
}
