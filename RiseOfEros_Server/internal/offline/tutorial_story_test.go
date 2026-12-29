package offline

import (
	"bytes"
	"github.com/eros-offline/riseofeseros/internal/pbwire"
	"testing"
)

func TestFirstChapterStoryGuide(t *testing.T) {
	for _, mode := range []string{"new", "recover", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			s := stageFixtureServer(t)
			s.loginBody = replayForProgress(t, "login_initial")
			s.offlineAccount = &offlineAccountState{FreshStart: mode != "legacy"}
			s.stageUpdateByID[stage102ID] = replayForProgress(t, "stage_easy0102")
			s.stageUpdateByID[guideStoryID] = replayForProgress(t, "stage_avg01b")
			v, _ := encodeTutorialFlags([]string{"1-2_Start", "1-2_Result_End"})
			e := pbwire.AppendBytes(nil, 1, []byte("TUTORIAL_FLAG_DATA"))
			s.storageState = pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(e, 2, v))
			s.stageStars = map[string]int{stage102ID: 3}
			gems := itemCountOf(t, s.loginBody, "gem")
			if mode == "new" {
				s.cleared102 = false
				dailyCall(t, s, "PATCH", "/stage/"+stage102ID, stageSettlementBody(stage102ID), 200)
				if s.tutorialFlags() != "1-2_Start,1-2_Result_End" {
					t.Fatal("premature story flag")
				}
				delta := dailyCall(t, s, "PATCH", "/stage/"+guideStoryID, stageStorySettlementBody(guideStoryID), 200)
				if len(stageProjectionChildren(t, delta, 1)) != 1 {
					t.Fatal("expected single first reward")
				}
				for _, m := range []int{2, 3, 11} {
					if !bytes.Equal(mustDeltaModule(t, delta, m), loginModuleBlock(s.loginBody, m)) {
						t.Fatal("wrong live module", m)
					}
				}
				mustDeltaModule(t, delta, 9)
				gems += 30
			} else {
				s.stageStars[guideStoryID] = 0
				dailyCall(t, s, "POST", "/login", nil, 200)
				if mode == "legacy" {
					if s.tutorialFlags() != "1-2_Start,1-2_Result_End" {
						t.Fatal("legacy change")
					}
					return
				}
			}
			for i := 0; i < 2; i++ {
				p, _ := parseProfileProgress(gachaBytes(loginModuleBlock(s.loginBody, 2), 2))
				if p.level != 2 || p.exp != 72 {
					t.Fatal("level", p)
				}
				st, stars := stageEntryOf(t, gachaBytes(loginModuleBlock(s.loginBody, 11), 11), guideStoryID)
				if !stageNodeCleared(st) || stars != 9 {
					t.Fatal("chapter", stars)
				}
				if s.tutorialFlags() != "1-2_Start,1-2_Result_End,AVG02_Result_End" {
					t.Fatal("story flags", s.tutorialFlags())
				}
				if itemCountOf(t, s.loginBody, "gem") != gems {
					t.Fatal("first reward")
				}
				assertSavedProgress(t, s)
				dailyCall(t, s, "POST", "/login", nil, 200)
			}
		})
	}
}

func TestFreshChapterPartialAndRelogin(t *testing.T) {
	const storyA = "MainStageAvg01A"
	s := stageFixtureServer(t)
	s.cleared102 = false
	s.offlineAccount = &offlineAccountState{FreshStart: true}
	s.loginBody = replayForProgress(t, "login_initial")
	s.offlineStarterLogin = s.loginBody
	s.partialBody = replayForProgress(t, "player_partial")
	s.partialAfterBody = replayForProgress(t, "player_partial_after")
	s.partialAfterGachaBody = replayForProgress(t, "player_partial_after_gacha29")
	s.partialAfterGacha2Body = replayForProgress(t, "player_partial_after_gacha2")
	s.postGachaStorage = replayForProgress(t, "storage_gacha_entry")
	s.teamSetEasy0102Body = replayForProgress(t, "team_set_easy0102")
	stages := []string{storyA, stage101ID, stage102ID, guideStoryID, stage103ID}
	for i, name := range []string{"stage_avg01a", "stage_easy0101", "stage_easy0102", "stage_avg01b"} {
		s.stageUpdateByID[stages[i]] = replayForProgress(t, name)
	}
	check := func(step int) {
		t.Helper()
		s.loadProgress()
		partial := dailyCall(t, s, "GET", "/player/partial", nil, 200)
		login := dailyCall(t, s, "POST", "/login", nil, 200)
		for source, campaign := range map[string][]byte{"partial": tutorialModule(partial, 11), "login": gachaBytes(loginModuleBlock(login, 11), 11)} {
			for i, id := range stages {
				node, stars := stageEntryOf(t, campaign, id)
				if stageNodeCleared(node) != (i < step) || stars != []uint64{3, 3, 6, 9, 9}[step] {
					t.Errorf("step %d %s: %s clear=%v stars=%d", step, source, id, stageNodeCleared(node), stars)
					break
				}
			}
		}
	}
	check(0)
	for _, bad := range [][]byte{nil, stageStorySettlementBody(guideStoryID)} {
		dailyCall(t, s, "PATCH", "/stage/"+storyA, bad, 200)
		s.loadProgress()
		if _, ok := s.stageStars[storyA]; ok {
			t.Fatal("invalid story clear")
		}
	}
	dailyCall(t, s, "PATCH", "/stage/"+storyA, replayForProgress(t, "stage_avg01a_req"), 200)
	check(1)
	if stars, ok := s.stageStars[storyA]; !ok || stars != 0 {
		t.Error("first story not persisted")
	}
	dailyCall(t, s, "PATCH", "/stage/"+stage101ID, replayForProgress(t, "stage_easy0101_req"), 200)
	check(2)
	req := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(residentPool)), 2, []byte(residentUnit))
	for range 2 {
		dailyCall(t, s, "POST", "/gacha/play", req, 200)
	}
	check(2)
	dailyCall(t, s, "PATCH", "/stage/"+stage102ID, stageSettlementBody(stage102ID), 200)
	check(3)
	dailyCall(t, s, "PATCH", "/stage/"+guideStoryID, stageStorySettlementBody(guideStoryID), 200)
	check(4)
	before := bytes.Clone(s.loginBody)
	check(4)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("relogin changed settled account")
	}
}
