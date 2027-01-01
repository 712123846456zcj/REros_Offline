package offline

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func dailyRequest(chapter, id string, skip uint64) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte("Daily"))
	if skip > 0 {
		b = pbwire.AppendBytes(b, 3, []byte(chapter))
		b = pbwire.AppendBytes(b, 4, []byte(id))
		return pbwire.AppendUvarint(b, 5, skip)
	}
	b = pbwire.AppendBytes(b, 2, []byte(chapter))
	b = pbwire.AppendBytes(b, 3, []byte(id))
	return pbwire.AppendBytes(b, 4, gachaBytes(stageSettlementBody(id), 4))
}

func dailyCall(t *testing.T, s *Server, method, path string, body []byte, want int) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Nonce", "801")
	s.Handler().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s: got %d want %d: %.120s", path, w.Code, want, w.Body.String())
	}
	return w.Body.Bytes()
}

func TestDailyGoldAndReturnToSelection(t *testing.T) {
	s := stageFixtureServer(t)
	const id = "DailyStageGoldFree01"
	const path = "/stage/" + id
	req := dailyRequest("GoldFree", id, 0)
	gold, gem := itemCountOf(t, s.loginBody, "gold"), itemCountOf(t, s.loginBody, "gem")
	main := loginModuleBlock(s.loginBody, 11)
	before := s.loginBody
	s.stageUpdateBody = []byte("never replay")
	dailyCall(t, s, "POST", "/stage_skip", dailyRequest("GoldFree", id, 1), 409)
	dailyCall(t, s, "PATCH", path, dailyRequest("Gift", id, 0), 400)
	dailyCall(t, s, "PATCH", path, dailyRequest("GoldFree", "DailyStageGoldFree02", 0), 400)
	dailyCall(t, s, "PATCH", path, stageSettlementBody(id), 400)
	loss := bytes.Replace(req, []byte{8, 1, 18}, []byte{8, 2, 18}, 1)
	if got := dailyCall(t, s, "PATCH", path, loss, 200); len(got) != 0 || !bytes.Equal(before, s.loginBody) {
		t.Fatal("bad or lost stage changed state / replayed")
	}
	d := dailyCall(t, s, "PATCH", path, req, 200)
	groups := stageProjectionChildren(t, d, 1)
	if len(groups) != 2 || protoStringField(gachaBytes(groups[0], 4), 2) != "first_time" || stageVar(d, 4) <= 801 {
		t.Fatal("bad daily result groups or revision")
	}
	for i, want := range [][]stageRewardItem{{{"gem", "Gem", 30}, {"gold", "Gold", 45000}}, {{"gold", "Gold", 9000}}} {
		records := stageProjectionChildren(t, gachaBytes(groups[i], 4), 1)
		if len(records) != len(want) {
			t.Fatalf("group %d count %d", i, len(records))
		}
		for j, rec := range records {
			if got, _ := parseStageRewardItem(gachaBytes(gachaBytes(rec, 1), 1)); got != want[j] {
				t.Fatalf("shown %v want %v", got, want[j])
			}
		}
	}
	if itemCountOf(t, s.loginBody, "gold") != gold+54000 || itemCountOf(t, s.loginBody, "gem") != gem+30 {
		t.Fatal("wrong daily first payment")
	}
	if !bytes.Equal(main, loginModuleBlock(s.loginBody, 11)) || s.stageStars[id] != 0 {
		t.Fatal("main campaign polluted")
	}
	daily := loginModuleBlock(s.loginBody, 16)
	if st := dailyStageNode(gachaBytes(daily, 16), "GoldFree", id); stageVar(st, 4) != 1 || len(stageProjectionChildren(t, st, 3)) != 0 {
		t.Fatal("daily node wrong")
	}
	if !bytes.Contains(d, daily) || bytes.Contains(d, main) {
		t.Fatal("wrong delta campaign")
	}
	login := dailyCall(t, s, "POST", "/login", nil, 200)
	if !bytes.Equal(loginModuleBlock(login, 16), daily) {
		t.Fatal("login lost daily state")
	}
	raw, err := os.ReadFile("../../data/replay/player_partial_after_gacha2.proto")
	if err != nil {
		t.Fatal(err)
	}
	s.partialBody, s.partialAfterBody, s.partialAfterGachaBody, s.partialAfterGacha2Body = raw, raw, raw, raw
	if got := dailyCall(t, s, "GET", "/player/partial?proj=main_campaign&proj=daily_campaign&proj=event_campaign&proj=boss_fights", nil, 200); !bytes.Contains(got, daily) {
		t.Fatal("selection lost daily state")
	}
	old := pbwire.AppendBytes(nil, 2, loginModuleBlock(before, 16))
	if got := s.applyCharacterDelta(old); !bytes.Contains(got, daily) || !bytes.Equal(loginModuleBlock(s.loginBody, 16), daily) {
		t.Fatal("replay lost first-clear marker")
	}
	disk, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(disk, s.loginBody) {
		t.Fatal("daily not saved")
	}
	s = stageFixtureServer(t)
	s.loginBody = disk
	d = dailyCall(t, s, "PATCH", path, req, 200)
	if len(stageProjectionChildren(t, d, 1)) != 1 {
		t.Fatal("repeated first clear")
	}
	dailyCall(t, s, "POST", "/stage_skip", dailyRequest("GoldFree", id, 2), 200)
	if itemCountOf(t, s.loginBody, "gold") != gold+81000 || itemCountOf(t, s.loginBody, "gem") != gem+30 {
		t.Fatal("repeat or skip incorrect")
	}
}

func TestDailyStaticRowsAndMaterials(t *testing.T) {
	s := stageFixtureServer(t)
	daily := gachaBytes(loginModuleBlock(s.loginBody, 16), 16)
	seen := map[string]bool{}
	for _, ch := range stageProjectionChildren(t, daily, 1) {
		for _, node := range stageProjectionChildren(t, ch, 3) {
			id := protoStringField(node, 1)
			if seen[id] || s.stageRewards[id] == nil {
				t.Fatalf("duplicate or unknown %s", id)
			}
			seen[id] = true
			updated, changed := clearDailyStage(daily, protoStringField(ch, 1), id)
			if !changed || stageVar(dailyStageNode(updated, protoStringField(ch, 1), id), 4) != 1 {
				t.Fatal(id)
			}
		}
	}
	if len(seen) != 112 {
		t.Fatalf("daily table: %d rows", len(seen))
	}
	for _, tc := range []struct {
		ch, id, it string
		qty        uint64
	}{{"BattleSuitExpFree", "DailyStageBattleSuitExpFree01", "exp_suit_0", 54}, {"Gift", "DailyStageSuitGift01", "exp_eros_0", 10}} {
		n := itemCountOf(t, s.loginBody, tc.it)
		dailyCall(t, s, "PATCH", "/stage/"+tc.id, dailyRequest(tc.ch, tc.id, 0), 200)
		if itemCountOf(t, s.loginBody, tc.it) != n+tc.qty {
			t.Fatal(tc.it)
		}
	}
	before, rev := s.loginBody, s.rev
	s.stateDir = filepath.Join(s.stateDir, "login.proto")
	dailyCall(t, s, "PATCH", "/stage/DailyStageGoldFree01", dailyRequest("GoldFree", "DailyStageGoldFree01", 0), 500)
	if !bytes.Equal(before, s.loginBody) || s.rev != rev {
		t.Fatal("failed transaction mutated state")
	}
}

// 装备试炼的掉落是实例类（Equipment）：结算组里必须有带实例状态的记录，
// 否则客户端奖励弹窗拿不到能力展示装备掉落（模块 8 虽有入账但界面空白）。
func TestDailyEquipmentDropsShowInstanceRecords(t *testing.T) {
	s := stageFixtureServer(t)
	const id = "DailyStageEquipmentFire01"
	if s.stageRewards[id] == nil {
		t.Skipf("login 奖励表缺少 %s", id)
	}
	before := len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 8), 8)))
	d := dailyCall(t, s, "PATCH", "/stage/"+id, dailyRequest("EquipmentFire", id, 0), 200)
	groups := stageProjectionChildren(t, d, 1)
	if len(groups) != 2 {
		t.Fatalf("groups=%d want first_time+drops", len(groups))
	}
	equipRecords := 0
	for gi, group := range groups {
		records := stageProjectionChildren(t, gachaBytes(group, 4), 1)
		if len(records) == 0 {
			t.Fatalf("group %d has no reward records", gi)
		}
		for _, rec := range records {
			out := gachaBytes(rec, 2)
			if len(out) == 0 {
				continue
			}
			state := gachaBytes(out, 2)
			if !strings.HasPrefix(protoStringField(state, 2), "eqpt_") {
				continue
			}
			equipRecords++
			if stageProjectionVar(t, state, 6) != 1 {
				t.Fatalf("equipment popup record missing #6=1: %x", state)
			}
			if protoStringField(state, 1) == "" {
				t.Fatal("equipment record has empty instance uid")
			}
		}
	}
	if equipRecords == 0 {
		t.Fatal("daily equipment result has no instance records")
	}
	if after := len(gachaEntriesOf(gachaBytes(loginModuleBlock(s.loginBody, 8), 8))); after-before != equipRecords {
		t.Fatalf("module 8 entries %d -> %d, equipment records %d", before, after, equipRecords)
	}
}

// 20 个日常章节各清一关：每章都必须返回带记录的结算组，且状态推进。
func TestDailyAllChaptersClearGrantsRewards(t *testing.T) {
	s := stageFixtureServer(t)
	daily := gachaBytes(loginModuleBlock(s.loginBody, 16), 16)
	chapters := stageProjectionChildren(t, daily, 1)
	if len(chapters) != 20 {
		t.Fatalf("daily chapters=%d want 20", len(chapters))
	}
	for _, ch := range chapters {
		chapterID := protoStringField(ch, 1)
		stageID := ""
		for _, node := range stageProjectionChildren(t, ch, 3) {
			if id := protoStringField(node, 1); s.stageRewards[id] != nil {
				stageID = id
				break
			}
		}
		if stageID == "" {
			t.Fatalf("%s has no reward-backed stage", chapterID)
		}
		rev := s.rev
		d := dailyCall(t, s, "PATCH", "/stage/"+stageID, dailyRequest(chapterID, stageID, 0), 200)
		groups := stageProjectionChildren(t, d, 1)
		if len(groups) == 0 {
			t.Fatalf("%s/%s returned no reward groups", chapterID, stageID)
		}
		for gi, group := range groups {
			if len(stageProjectionChildren(t, gachaBytes(group, 4), 1)) == 0 {
				t.Fatalf("%s/%s group %d has no records", chapterID, stageID, gi)
			}
		}
		if s.rev <= rev {
			t.Fatalf("%s/%s did not advance revision", chapterID, stageID)
		}
	}
}
