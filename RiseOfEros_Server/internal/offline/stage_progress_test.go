package offline

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func TestStage103Progress(t *testing.T) {
	emptyStage := pbwire.AppendBytes(nil, 1, []byte(stage103ID))
	for range stageClearStars {
		emptyStage = pbwire.AppendBytes(emptyStage, 3, nil)
	}
	story := pbwire.AppendBytes(nil, 1, []byte("MainStageAvg01A"))
	chapter := pbwire.AppendBytes(nil, 1, []byte(stageEasyChapter1))
	chapter = pbwire.AppendBytes(chapter, 3, story)
	chapter = pbwire.AppendBytes(chapter, 3, emptyStage)
	chapter = pbwire.AppendBytes(chapter, 4, []byte{8, 9})
	chapter = pbwire.AppendUvarint(chapter, 5, 9)
	chapters := pbwire.AppendBytes(nil, 1, chapter)
	easy := pbwire.AppendBytes(nil, 1, []byte("Easy"))
	easy = pbwire.AppendBytes(easy, 2, chapters)
	hard := pbwire.AppendBytes(nil, 1, []byte("Hard"))
	hard = pbwire.AppendBytes(hard, 2, chapters)
	campaign := pbwire.AppendBytes(nil, 1, easy)
	campaign = pbwire.AppendBytes(campaign, 1, hard)
	fixture := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 11, campaign))
	fixture = pbwire.AppendBytes(fixture, 2, pbwire.AppendBytes(nil, 16, []byte{8, 1}))
	fixture = pbwire.AppendUvarint(fixture, 4, 100)

	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "progress.json"), []byte(`{"cleared":true,"cleared102":true,"signed_in":true,"gacha_count":7}`), 0o644); err != nil {
		t.Fatal(err)
	}
	newServer := func() *Server {
		s := &Server{
			stateDir: stateDir, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			partialBody: fixture, partialAfterBody: fixture,
			partialSignInAfterBody: []byte{1}, partialShopsBody: []byte{2}, stageUpdateBody: []byte{3},
		}
		s.loadProgress()
		return s
	}
	s := newServer()
	request := func(method, path string, body []byte) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d", method, path, w.Code)
		}
		return w.Body.Bytes()
	}
	patchPath := "/stage/" + stage103ID
	projectionPath := "/player/partial?proj=main_campaign&proj=daily_campaign"
	prefix := pbwire.AppendBytes(nil, 1, []byte("Main"))
	prefix = pbwire.AppendBytes(prefix, 2, []byte(stageEasyChapter1))
	settlement := func(id string, result uint64, stats bool) []byte {
		b := pbwire.AppendBytes(bytes.Clone(prefix), 3, []byte(id))
		data := pbwire.AppendUvarint(nil, 1, result)
		if stats {
			data = pbwire.AppendBytes(data, 2, pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 1, []byte("ActionCount"))))
		}
		return pbwire.AppendBytes(b, 4, data)
	}
	for _, b := range [][]byte{nil, {0xff}, settlement(stage103ID, 0, true), settlement(stage103ID, 1, false), settlement("MainStageEasy0104", 1, true)} {
		request(http.MethodPatch, patchPath, b)
	}
	if got := request(http.MethodGet, projectionPath, nil); !bytes.Equal(projectionWithoutRevision(t, got), projectionWithoutRevision(t, fixture)) {
		t.Fatal("old save or non-settlement changed the chapter projection")
	}
	valid := settlement(stage103ID, 1, true)
	if got := request(http.MethodPatch, patchPath, valid); !bytes.Equal(got, []byte{3}) {
		t.Fatal("settlement response should still use the original fallback")
	}
	got := request(http.MethodGet, projectionPath, nil)
	lookup := func(body []byte, num int) [][]byte {
		t.Helper()
		return stageProjectionChildren(t, body, num)
	}
	mod := lookup(got, 2)
	group := lookup(lookup(mod[0], 11)[0], 1)
	ch := lookup(lookup(group[0], 2)[0], 1)[0]
	rows := lookup(ch, 3)
	clearedStory := pbwire.AppendBytes(nil, 1, []byte("MainStageAvg01A"))
	clearedStory = pbwire.AppendUvarint(clearedStory, 2, 1)
	clearedStory = pbwire.AppendUvarint(clearedStory, 4, 1)
	// Hard 与 Easy 在夹具里共用同一份章节字节，通用化后两个难度投影同形。
	if !bytes.Equal(lookup(group[1], 2)[0], lookup(group[0], 2)[0]) || !bytes.Equal(rows[0], clearedStory) || !bytes.Equal(mod[1], lookup(fixture, 2)[1]) || !bytes.Equal(lookup(ch, 4)[0], []byte{8, 9}) || stageProjectionVar(t, got, 4) <= 100 {
		t.Fatal("unrelated stages, projections, threshold or revision changed")
	}
	assertStageProjection(t, ch, rows[1], 12)
	request(http.MethodPatch, patchPath, valid)
	s = newServer()
	if next := request(http.MethodGet, projectionPath, nil); !bytes.Equal(projectionWithoutRevision(t, next), projectionWithoutRevision(t, got)) || !bytes.Equal(projectionWithoutRevision(t, projectClear103(next)), projectionWithoutRevision(t, got)) {
		t.Fatal("duplicate settlement or restart changed the projected total")
	}
	for query, want := range map[string]byte{"sign_ins": 1, "shops": 2} {
		if got := request(http.MethodGet, "/player/partial?proj="+query, nil); !bytes.Equal(got, []byte{want}) {
			t.Errorf("%s: separate projection changed: %x", query, got)
		}
	}
	if !s.cleared102 || !s.signedIn || s.gachaCount != 7 {
		t.Fatal("unrelated progress fields changed")
	}
}

func TestStage103ProjectionReplay(t *testing.T) {
	for name, want := range map[string]uint64{
		"player_partial.proto": 12, "player_partial_after.proto": 9,
		"player_partial_after_gacha29.proto": 9, "player_partial_after_gacha2.proto": 12,
	} {
		t.Run(name, func(t *testing.T) {
			fixture, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", name))
			if os.IsNotExist(err) {
				t.Skip("local replay fixture not available")
			}
			if err != nil {
				t.Fatal(err)
			}
			body := projectClear103(fixture)
			for _, mod := range stageProjectionChildren(t, body, 2) {
				for _, campaign := range stageProjectionChildren(t, mod, 11) {
					for _, group := range stageProjectionChildren(t, campaign, 1) {
						if protoStringField(group, 1) != "Easy" {
							continue
						}
						chapters := stageProjectionChildren(t, group, 2)[0]
						for _, chapter := range stageProjectionChildren(t, chapters, 1) {
							if protoStringField(chapter, 1) != stageEasyChapter1 {
								continue
							}
							for _, row := range stageProjectionChildren(t, chapter, 3) {
								if protoStringField(row, 1) == stage103ID {
									assertStageProjection(t, chapter, row, want)
									return
								}
							}
						}
					}
				}
			}
			t.Fatal("1-3 not located in real replay fixture")
		})
	}
}

func TestLoginProjectsSavedCampaignWithoutRewritingSnapshot(t *testing.T) {
	base, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if os.IsNotExist(err) {
		t.Skip("local login replay not available")
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{loginBody: bytes.Clone(base), stateDir: t.TempDir(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	get := func() []byte {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("login status %d", w.Code)
		}
		return w.Body.Bytes()
	}
	if got := get(); !bytes.Equal(got, base) {
		t.Fatal("login with no saved progress must return the original snapshot")
	}
	progress := filepath.Join(s.stateDir, "progress.json")
	originalMods := loginMods(t, base)
	chapter := func(module []byte) ([]byte, map[string][]byte) {
		t.Helper()
		for _, campaign := range stageProjectionChildren(t, module, 11) {
			for _, group := range stageProjectionChildren(t, campaign, 1) {
				if protoStringField(group, 1) != "Easy" {
					continue
				}
				for _, chapters := range stageProjectionChildren(t, group, 2) {
					for _, row := range stageProjectionChildren(t, chapters, 1) {
						if protoStringField(row, 1) != stageEasyChapter1 {
							continue
						}
						stages := make(map[string][]byte)
						for _, stage := range stageProjectionChildren(t, row, 3) {
							stages[protoStringField(stage, 1)] = stage
						}
						return row, stages
					}
				}
			}
		}
		t.Fatal("first chapter missing")
		return nil, nil
	}
	_, originalStages := chapter(originalMods[11])
	for _, tc := range []struct {
		name, save string
		wantStars  uint64
		cleared103 bool
	}{
		{"1-2 only", `{"cleared":true,"cleared102":true}`, 9, false},
		{"1-2 and 1-3", `{"cleared":true,"cleared102":true,"cleared103":true}`, 12, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(progress, []byte(tc.save), 0o644); err != nil {
				t.Fatal(err)
			}
			s.loadProgress()
			got := get()
			mods := loginMods(t, got)
			row, stages := chapter(mods[11])
			assertStageProjection(t, row, stages[stage102ID], tc.wantStars)
			if tc.cleared103 {
				assertStageProjection(t, row, stages[stage103ID], tc.wantStars)
			}
			for id, orig := range originalStages {
				if id == stage102ID || (tc.cleared103 && id == stage103ID) {
					continue
				}
				if tc.cleared103 && id == "MainStageAvg01B" {
					if stageProjectionVar(t, stages[id], 2) != 1 || stageProjectionVar(t, stages[id], 4) != 1 {
						t.Fatalf("story node before the furthest cleared stage must be cleared: %s", id)
					}
					continue
				}
				if !bytes.Equal(stages[id], orig) {
					t.Fatalf("unrelated stage changed: %s", id)
				}
			}
			for id, orig := range originalMods {
				if id != 11 && !bytes.Equal(mods[id], orig) {
					t.Fatalf("unrelated login module changed: %d", id)
				}
			}
			if !bytes.Equal(s.loginBody, base) || !bytes.Equal(get(), got) || !bytes.Equal(projectLoginCampaign(got, true, tc.cleared103), got) {
				t.Fatal("login mutated the snapshot or counted stars twice")
			}
			if _, err := os.Stat(filepath.Join(s.stateDir, "login.proto")); !os.IsNotExist(err) {
				t.Fatalf("login must not write a login snapshot: %v", err)
			}
		})
	}
}

// projectionWithoutRevision 去掉 partial 响应顶层的修订号 #4 与同步标志 #5，便于比较投影内容。
func projectionWithoutRevision(t *testing.T, body []byte) []byte {
	t.Helper()
	fs, err := pbwire.Decode(body)
	if err != nil {
		t.Fatalf("decode partial projection: %v", err)
	}
	var out []byte
	for _, f := range fs {
		if f.Num == 4 || f.Num == 5 {
			continue
		}
		switch f.Wire {
		case 0:
			out = pbwire.AppendUvarint(out, f.Num, f.Var)
		case 2:
			out = pbwire.AppendBytes(out, f.Num, f.Data)
		default:
			t.Fatalf("unexpected partial field %d wire %d", f.Num, f.Wire)
		}
	}
	return out
}

func assertStageProjection(t *testing.T, chapter, row []byte, want uint64) {
	t.Helper()
	if stageProjectionVar(t, chapter, 5) != want || stageProjectionVar(t, row, 2) != 1 || stageProjectionVar(t, row, 4) != 1 {
		t.Fatalf("wrong projected clear or chapter total: row=%x want total=%d", row, want)
	}
	stars := stageProjectionChildren(t, row, 3)
	if len(stars) != stageClearStars {
		t.Fatalf("got %d stars, want %d", len(stars), stageClearStars)
	}
	for _, star := range stars {
		if stageProjectionVar(t, star, 1) != 1 {
			t.Fatalf("unearned star: %x", star)
		}
	}
}

func stageProjectionChildren(t *testing.T, body []byte, num int) [][]byte {
	t.Helper()
	fields, err := pbwire.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, f := range fields {
		if f.Num == num && f.Wire == 2 {
			out = append(out, f.Data)
		}
	}
	return out
}

func stageProjectionVar(t *testing.T, body []byte, num int) uint64 {
	t.Helper()
	fields, err := pbwire.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fields {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	t.Fatalf("varint field #%d missing", num)
	return 0
}

func TestCampaignChapterProgressAndUnlock(t *testing.T) {
	clearedBattle := func(id string) []byte {
		stage := pbwire.AppendBytes(nil, 1, []byte(id))
		for range stageClearStars {
			stage = pbwire.AppendBytes(stage, 3, []byte{8, 1})
		}
		stage = pbwire.AppendUvarint(stage, 2, 1)
		return pbwire.AppendUvarint(stage, 4, 1)
	}
	clearedStory := func(id string) []byte {
		stage := pbwire.AppendBytes(nil, 1, []byte(id))
		stage = pbwire.AppendUvarint(stage, 2, 1)
		return pbwire.AppendUvarint(stage, 4, 1)
	}
	ch1 := pbwire.AppendBytes(nil, 1, []byte("MainEasy1"))
	ch1 = pbwire.AppendUvarint(ch1, 2, 1)
	ch1 = pbwire.AppendBytes(ch1, 3, clearedBattle("MainStageEasy0101"))
	ch1 = pbwire.AppendBytes(ch1, 3, clearedStory("MainStageAvg01A"))
	ch1 = pbwire.AppendUvarint(ch1, 5, 6)
	ch2 := pbwire.AppendBytes(nil, 1, []byte("MainEasy2"))
	ch2 = pbwire.AppendBytes(ch2, 3, pbwire.AppendBytes(nil, 1, []byte("MainStageAvg02A")))
	battle := pbwire.AppendBytes(nil, 1, []byte("MainStageEasy0201"))
	for range stageClearStars {
		battle = pbwire.AppendBytes(battle, 3, nil)
	}
	ch2 = pbwire.AppendBytes(ch2, 3, battle)
	ch2 = pbwire.AppendBytes(ch2, 4, []byte{8, 12})
	chPrequel := pbwire.AppendBytes(nil, 1, []byte("MainPrequel1"))
	chPrequel = pbwire.AppendBytes(chPrequel, 3, pbwire.AppendBytes(nil, 1, []byte("MainStageAvgP1A")))
	chapters := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, ch1), 1, chPrequel)
	chapters = pbwire.AppendBytes(chapters, 1, ch2)
	easy := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("Easy")), 2, chapters)
	campaign := pbwire.AppendBytes(nil, 1, easy)

	// 清第 2 章剧情关：写进 MainEasy2（不再被 MainEasy1 硬编码挡掉），并解锁第 2 章。
	out, ok := clearCampaignModule(campaign, "MainStageAvg02A")
	if !ok {
		t.Fatal("clearCampaignModule did not apply chapter-2 story clear")
	}
	chaptersOut := campaignGroupChapters(t, out, "Easy")
	if len(chaptersOut) != 3 {
		t.Fatalf("chapters = %d, want 3", len(chaptersOut))
	}
	if stageVar(chaptersOut[1], 2) != 0 {
		t.Fatalf("MainPrequel1 unexpectedly available (夹在中间的序章不能当下一章)")
	}
	ch2Out := chaptersOut[2]
	if stageVar(ch2Out, 2) != 1 {
		t.Fatalf("MainEasy2 available = %d, want 1", stageVar(ch2Out, 2))
	}
	stagesOut := stageProjectionChildren(t, ch2Out, 3)
	if !stageNodeCleared(stagesOut[0]) || !bytes.Equal(stagesOut[0], clearedStory("MainStageAvg02A")) {
		t.Fatalf("Avg02A not cleared: %x", stagesOut[0])
	}
	if stageVar(stagesOut[1], 4) != 0 {
		t.Fatalf("Easy0201 unexpectedly cleared: %x", stagesOut[1])
	}
	if stageVar(chaptersOut[0], 5) != 6 {
		t.Fatalf("MainEasy1 total stars changed")
	}

	// 再清第 2 章第 1 个战斗关：补出 #5=3（原章节无 #5），2 章仍未完成。
	out2, ok := clearCampaignModule(out, "MainStageEasy0201")
	if !ok {
		t.Fatal("clearCampaignModule did not apply chapter-2 battle clear")
	}
	ch2Out = campaignGroupChapters(t, out2, "Easy")[2]
	if got := stageVar(ch2Out, 5); got != stageClearStars {
		t.Fatalf("MainEasy2 total stars = %d, want %d", got, stageClearStars)
	}
	// 第 2 章还没清完：章节总星没到 36 之前不应解锁第 3 章（此处无第 3 章，检查未越界即可）。
	// 重复投影幂等。
	if again, ok := clearCampaignModule(out2, "MainStageEasy0201"); ok || !bytes.Equal(again, out2) {
		t.Fatal("duplicate clear must be a no-op")
	}
}

func campaignGroupChapters(t *testing.T, campaign []byte, groupID string) [][]byte {
	t.Helper()
	fields, err := pbwire.Decode(campaign)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 || protoStringField(f.Data, 1) != groupID {
			continue
		}
		for _, g := range stageProjectionChildren(t, f.Data, 2) {
			chapters := stageProjectionChildren(t, g, 1)
			if len(chapters) > 0 {
				return chapters
			}
		}
	}
	t.Fatalf("group %s not found", groupID)
	return nil
}
