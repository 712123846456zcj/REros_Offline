package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func guideAchievementRecord(t *testing.T, module []byte) []byte {
	t.Helper()
	for _, f := range mustFields(module) {
		if f.Num == 1 && f.Wire == 2 && protoStringField(f.Data, 1) == "1" {
			return f.Data
		}
	}
	t.Fatal("missing tutorial achievement")
	return nil
}

func TestGuideDrawsPersist(t *testing.T) {
	s := gachaFixture(t)
	s.offlineAccount = &offlineAccountState{FreshStart: true}
	s.cleared102 = false
	s.loginBody = replayForProgress(t, "login_initial")
	s.offlineStarterLogin = s.loginBody
	s.teamSetEasy0102Body = replayForProgress(t, "team_set_easy0102")
	req := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(residentPool)), 2, []byte(residentUnit))
	for n := 1; n <= 2; n++ {
		delta := dailyCall(t, s, "POST", "/gacha/play", req, 200)
		for _, profile := range [][]byte{tutorialModule(delta, 2), gachaBytes(loginModuleBlock(s.loginBody, 2), 2)} {
			if got := stageVar(gachaBytes(profile, 14), 4); got != uint64(n) {
				t.Fatalf("profile draw count = %d, want %d", got, n)
			}
		}
		for _, record := range [][]byte{guideAchievementRecord(t, tutorialModule(delta, achievementModule)), achievementTestModule(t, s.loginBody)["1"]} {
			if stageVar(record, 9) != uint64(n) || stageVar(record, 14) != 1 || stageVar(record, 10) != 0 {
				t.Fatalf("draw %d: achievement progress=%d completed=%d claimed=%d", n, stageVar(record, 9), stageVar(record, 14), stageVar(record, 10))
			}
		}
		s.loadProgress()
		if s.gachaCount != n || s.guideStep != n {
			t.Fatal(n, s.guideStep)
		}
		pools, err := parseGachaPools(s.loginBody)
		if err != nil || pools[residentPool].draws != uint64(n) || pools[residentPool].counter != uint64(n) {
			t.Fatal("pool counters", err)
		}
		if !bytes.Contains(loginModuleBlock(s.loginBody, 7), []byte("artifact_Uni_SSR_1")) || bytes.Contains(loginModuleBlock(s.loginBody, 5), []byte("suit_Kart_1")) != (n == 2) {
			t.Fatal("instances", n)
		}
		assertSavedProgress(t, s)
	}
	dailyCall(t, s, "POST", "/gacha/play", req, 409)
	dailyCall(t, s, "POST", "/team/set", nil, 200)
	if !bytes.Contains(loginModuleBlock(s.loginBody, 4), []byte("suit_Kart_1")) {
		t.Fatal("team")
	}
	s.cleared102 = true
	s.guideStep = 0
	before := bytes.Clone(s.loginBody)
	if err := s.syncGuideDrawsLocked(true); err != nil || !bytes.Equal(before, s.loginBody) {
		t.Fatal("not idempotent", err)
	}
	var err error
	s.loginBody, _, err = GiveItem(s.loginBody, residentTicket, "GachaTicket", -3)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody, _, err = GiveItem(s.loginBody, "gem", "Gem", 10000)
	if err != nil {
		t.Fatal(err)
	}
	before = bytes.Clone(s.loginBody)
	dailyCall(t, s, "POST", "/gacha/play", req, 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("unexpected debit")
	}
}

func TestGuideDrawCountRecovery(t *testing.T) {
	for _, tc := range []struct {
		name              string
		fresh, cleared103 bool
		draws             int
		before, want      uint64
	}{
		{"missing", true, false, 2, 0, 2},
		{"stale", true, false, 2, 1, 2},
		{"profile-already-correct", true, false, 2, 2, 2},
		{"higher", true, false, 2, 7, 7},
		{"legacy", false, false, 2, 0, 0},
		{"later", true, true, 2, 0, 0},
		{"not-started", true, false, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := gachaFixture(t)
			s.offlineAccount = &offlineAccountState{FreshStart: tc.fresh}
			s.gachaCount, s.guideStep, s.cleared103 = tc.draws, 3, tc.cleared103
			snapshot := func(n uint64) []byte {
				login := replayForProgress(t, "login_initial")
				if n == 0 {
					return login
				}
				top, blocks, err := splitBlk2(login)
				if err != nil {
					t.Fatal(err)
				}
				idx, _, profile, err := loginModule(blocks, 2)
				if err != nil {
					t.Fatal(err)
				}
				counts, _ := setVarintField(gachaBytes(profile, 14), 4, n)
				profile, _ = pbwire.ReplaceBytes(profile, 14, counts)
				blocks, err = setLoginModule(blocks, idx, 2, profile)
				if err != nil {
					t.Fatal(err)
				}
				return rebuildBlk2(top, blocks)
			}
			s.loginBody = snapshot(tc.before)
			want := snapshot(tc.want)
			repair := tc.fresh && !tc.cleared103 && tc.draws > 0
			if repair {
				// Only this single record should become identical to the captured second draw.
				top, blocks, err := splitBlk2(want)
				if err != nil {
					t.Fatal(err)
				}
				idx, _, mod, err := loginModule(blocks, achievementModule)
				if err != nil {
					t.Fatal(err)
				}
				fs := mustFields(mod)
				for i, f := range fs {
					if f.Num == 1 && f.Wire == 2 && protoStringField(f.Data, 1) == "1" {
						fs[i].Data = guideAchievementRecord(t, tutorialModule(replayForProgress(t, "gacha_play2"), achievementModule))
					}
				}
				blocks, err = setLoginModule(blocks, idx, achievementModule, encodeFields(fs))
				if err != nil {
					t.Fatal(err)
				}
				want = rebuildBlk2(top, blocks)
			}
			for range 2 {
				if err := s.syncGuideDrawsLocked(true); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(want, s.loginBody) || s.guideStep != 3 {
					t.Fatal("unexpected snapshot or reward replay")
				}
				if repair {
					assertSavedProgress(t, s)
				}
			}
		})
	}
}

func TestGuideDrawAchievementPreservesState(t *testing.T) {
	entry := achievementTestModule(t, replayForProgress(t, "login_initial"))["1"]
	entry = pbwire.AppendUvarint(entry, 10, 1)
	entry = pbwire.AppendBytes(entry, 99, []byte("keep"))
	wrap := func(b []byte) []byte { return pbwire.AppendBytes(nil, 1, b) }
	high := pbwire.AppendUvarint(entry, 9, 7)
	done := pbwire.AppendUvarint(bytes.Clone(high), 14, 1)
	got, changed, err := guideAchievementFloor(wrap(high), 2)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	record := guideAchievementRecord(t, got)
	if stageVar(record, 9) != 7 || stageVar(record, 10) != 1 || stageVar(record, 14) != 1 || protoStringField(record, 99) != "keep" {
		t.Fatal("lost existing state")
	}
	for _, mod := range [][]byte{nil, wrap(done), append(wrap(entry), wrap(entry)...), wrap(bytes.Replace(entry, []byte("NewbieTutorial"), []byte("Other_Tutorial"), 1)), wrap(bytes.Replace(entry, []byte("GachaPlay"), []byte("OtherPlay"), 1))} {
		got, changed, err := guideAchievementFloor(mod, 2)
		if err != nil || changed || !bytes.Equal(got, mod) {
			t.Fatal("unexpected achievement edit", err)
		}
	}
}

// 真实新档流程：/login 先补 suit_Kart_1 保证 1-1 不崩，但 1-1 后的教学召唤必须
// 在第二次单抽响应里返回第二个角色 suit_Kart_1，才能把指引推进到 1-2。
func TestFreshLoginSecondDrawGrantsSecondCharacter(t *testing.T) {
	s := gachaFixture(t)
	s.offlineAccount = &offlineAccountState{FreshStart: true}
	s.cleared102 = false
	s.loginBody = replayForProgress(t, "login_initial")
	s.offlineStarterLogin = s.loginBody
	s.teamSetEasy0102Body = replayForProgress(t, "team_set_easy0102")
	login := httptest.NewRecorder()
	s.Handler().ServeHTTP(login, httptest.NewRequest(http.MethodPost, "/login", nil))
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", login.Code, login.Body.String())
	}
	s.loginBody = login.Body.Bytes()
	if !bytes.Contains(loginModuleBlock(s.loginBody, 5), []byte("suit_Kart_1")) {
		t.Fatal("/login 未预置 1-1 教学队伍所需 suit_Kart_1")
	}
	req := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(residentPool)), 2, []byte(residentUnit))
	first := dailyCall(t, s, "POST", "/gacha/play", req, http.StatusOK)
	if bytes.Contains(tutorialModule(first, 5), []byte("suit_Kart_1")) {
		t.Fatal("第一次教学单抽不应直接返回第二个角色 suit_Kart_1")
	}
	s.loadProgress()
	if s.gachaCount != 1 || s.guideStep != 1 {
		t.Fatalf("第一次抽卡后 gacha=%d guide=%d, want 1/1", s.gachaCount, s.guideStep)
	}
	second := dailyCall(t, s, "POST", "/gacha/play", req, http.StatusOK)
	if !bytes.Contains(tutorialModule(second, 5), []byte("suit_Kart_1")) {
		t.Fatal("第二次教学单抽响应必须带第二个角色 suit_Kart_1，否则指引会卡在召唤")
	}
	s.loadProgress()
	if s.gachaCount != 2 || s.guideStep != 2 {
		t.Fatalf("第二次抽卡后 gacha=%d guide=%d, want 2/2", s.gachaCount, s.guideStep)
	}
}
