package offline

import (
	"bytes"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func eventRewindRepeated(t *testing.T, msg []byte, num int) []pbwire.Field {
	t.Helper()
	fields, err := pbwire.Decode(msg)
	if err != nil {
		t.Fatal(err)
	}
	var out []pbwire.Field
	for _, f := range fields {
		if f.Num == num && f.Wire == 2 {
			out = append(out, f)
		}
	}
	return out
}

func eventRewindEventBytes(t *testing.T, login []byte, eventID string) []byte {
	t.Helper()
	module := loginModulePayload(login, eventRewindModuleNumber)
	for _, f := range mustFields(module) {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		if protoStringField(f.Data, 1) == eventID {
			return gachaBytes(f.Data, 2)
		}
	}
	t.Fatalf("event rewind %s missing from module 38", eventID)
	return nil
}

func TestEventRewindUnlockConsumesKeyAndPersists(t *testing.T) {
	rules, err := loadEventRewindRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules.events) != 24 {
		t.Fatalf("event rewind events = %d, want 24", len(rules.events))
	}
	rule, ok := rules.events["Event003"]
	if !ok || rule.requiredKeys != 1 || len(rule.chapters) != 1 {
		t.Fatalf("unexpected Event003 rule: %+v", rule)
	}
	if rule.chapters[0].id != "RewindEvent3Ch1" || len(rule.chapters[0].stages) != 8 || rule.reward.ID != "gem" || rule.reward.Count != 60 {
		t.Fatalf("unexpected Event003 chapter/reward: %+v reward=%+v", rule.chapters[0], rule.reward)
	}

	login := attachLoginModule(t, erosTestLogin("suit_Kart_3", "character_Kart", nil), eventRewindModuleNumber, nil)
	s := newErosTestServer(t, login)
	seedGrantItem(t, s, eventRewindKeyItemID, eventRewindKeyItemKind, 2)

	delta := dailyCall(t, s, "POST", "/event_rewinds/Event003", nil, 200)
	if !bytes.Equal(mustDeltaModule(t, delta, eventRewindModuleNumber), loginModuleBlock(s.loginBody, eventRewindModuleNumber)) {
		t.Fatal("delta missing updated module 38")
	}
	if !bytes.Equal(mustDeltaModule(t, delta, 3), loginModuleBlock(s.loginBody, 3)) {
		t.Fatal("delta missing updated inventory module 3")
	}
	if got := itemCountOf(t, s.loginBody, eventRewindKeyItemID); got != 1 {
		t.Fatalf("rewind key count = %d, want 1", got)
	}
	event := eventRewindEventBytes(t, s.loginBody, "Event003")
	if protoStringField(event, 1) != "Event003" {
		t.Fatalf("event id = %q", protoStringField(event, 1))
	}
	chapters := eventRewindRepeated(t, event, 2)
	if len(chapters) != 1 || protoStringField(chapters[0].Data, 1) != "RewindEvent3Ch1" {
		t.Fatalf("Event003 chapters = %+v", chapters)
	}
	stages := eventRewindRepeated(t, chapters[0].Data, 2)
	if len(stages) != 8 {
		t.Fatalf("Event003 stages = %d, want 8", len(stages))
	}
	for i, stage := range stages {
		if got := protoStringField(stage.Data, 1); got != rule.chapters[0].stages[i] {
			t.Fatalf("stage %d id = %q, want %q", i, got, rule.chapters[0].stages[i])
		}
		if stageVar(stage.Data, 2) != 0 {
			t.Fatalf("stage %q clear flag = %d, want 0", protoStringField(stage.Data, 1), stageVar(stage.Data, 2))
		}
	}
	assertSavedProgress(t, s)

	// Repeating the unlock is idempotent: the key is not consumed twice and the
	// event map keeps a single entry.
	dailyCall(t, s, "POST", "/event_rewinds/Event003", nil, 200)
	if got := itemCountOf(t, s.loginBody, eventRewindKeyItemID); got != 1 {
		t.Fatalf("repeated unlock changed key count to %d", got)
	}
	if entries := gachaEntriesOf(loginModulePayload(s.loginBody, eventRewindModuleNumber)); len(entries) != 1 {
		t.Fatalf("module 38 map entries = %d, want 1", len(entries))
	}

	// A second event uses the remaining key.
	dailyCall(t, s, "POST", "/event_rewinds/Event001", nil, 200)
	if got := itemCountOf(t, s.loginBody, eventRewindKeyItemID); got != 0 {
		t.Fatalf("second unlock key count = %d, want 0", got)
	}
	if entries := gachaEntriesOf(loginModulePayload(s.loginBody, eventRewindModuleNumber)); len(entries) != 2 {
		t.Fatalf("module 38 map entries = %d, want 2", len(entries))
	}
}

func TestEventRewindUnlockRejectsWithoutKeyAndUnknownEvent(t *testing.T) {
	login := attachLoginModule(t, erosTestLogin("suit_Kart_3", "character_Kart", nil), eventRewindModuleNumber, nil)
	s := newErosTestServer(t, login)
	before := append([]byte(nil), s.loginBody...)

	// No key yet: 409 and state stays untouched.
	dailyCall(t, s, "POST", "/event_rewinds/Event003", nil, 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("failed unlock without key changed state")
	}
	// Unknown event: 404 even when keys are available.
	seedGrantItem(t, s, eventRewindKeyItemID, eventRewindKeyItemKind, 1)
	before = append([]byte(nil), s.loginBody...)
	dailyCall(t, s, "POST", "/event_rewinds/Event999", nil, 404)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("unknown event changed state")
	}
	if got := itemCountOf(t, s.loginBody, eventRewindKeyItemID); got != 1 {
		t.Fatalf("unknown event consumed key: count = %d", got)
	}
	// Unimplemented sub-path (all-clear reward / stage completion): 400, no state change.
	dailyCall(t, s, "POST", "/event_rewinds/Event003/chapters/RewindEvent3Ch1/stages/RewindEvent003StageAvg01", nil, 400)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("unimplemented sub-path changed state")
	}
}

func TestEventRewindRuleStageOrderMatchesTable(t *testing.T) {
	rules, err := loadEventRewindRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules.order) != 24 || rules.order[0] != "Event001" || rules.order[1] != "Event003" {
		t.Fatalf("unexpected event order %v", rules.order)
	}
	want := []string{
		"RewindEvent003StageAvg01", "RewindEvent003StageAvg02",
		"RewindEvent003StageBattle0101", "RewindEvent003StageAvg03",
		"RewindEvent003StageAvg04", "RewindEvent003StageAvg05",
		"RewindEvent003StageBattle0102", "RewindEvent003StageAvg06",
	}
	ev := rules.events["Event003"]
	if len(ev.chapters) != 1 {
		t.Fatalf("Event003 chapters = %d", len(ev.chapters))
	}
	got := ev.chapters[0].stages
	if len(got) != len(want) {
		t.Fatalf("Event003 stages = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stage %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func eventRewindStateOf(t *testing.T, login []byte, eventID string) ([]eventRewindChapterState, uint64) {
	t.Helper()
	module := loginModulePayload(login, eventRewindModuleNumber)
	_, eventBytes, ok := eventRewindFindEntry(module, eventID)
	if !ok {
		t.Fatalf("event rewind %s missing from module 38", eventID)
	}
	id, chapters, reward, ok := decodeEventRewindEvent(eventBytes)
	if !ok || id != eventID {
		t.Fatalf("event rewind %s malformed: id=%q ok=%v", eventID, id, ok)
	}
	return chapters, reward
}

func TestEventRewindStageClearAndAllClearReward(t *testing.T) {
	rules, err := loadEventRewindRules()
	if err != nil {
		t.Fatal(err)
	}
	rule := rules.events["Event003"]
	if rule == nil || len(rule.chapters) != 1 {
		t.Fatalf("unexpected Event003 rule: %+v", rule)
	}
	ch := rule.chapters[0]
	stagePath := func(id string) string {
		return "/event_rewinds/Event003/" + ch.id + "/" + id
	}

	s := gachaFixture(t)
	if s.stageRewards["RewindEvent003StageAvg01"] == nil {
		t.Fatal("stage reward table missing RewindEvent003StageAvg01")
	}
	if loginModuleBlock(s.loginBody, eventRewindModuleNumber) == nil {
		s.loginBody = attachLoginModule(t, s.loginBody, eventRewindModuleNumber, nil)
	}
	if eventRewindUnlocked(loginModulePayload(s.loginBody, eventRewindModuleNumber), "Event003") {
		t.Fatal("Event003 unexpectedly pre-unlocked in fixture")
	}

	// 未解锁就通关：409，状态不变。
	before := append([]byte(nil), s.loginBody...)
	dailyCall(t, s, "PATCH", stagePath(ch.stages[0]), nil, 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("stage clear before unlock changed state")
	}

	seedGrantItem(t, s, eventRewindKeyItemID, eventRewindKeyItemKind, 1)
	dailyCall(t, s, "POST", "/event_rewinds/Event003", nil, 200)
	goldBefore := itemCountOf(t, s.loginBody, "gold")

	// 首次通关：PATCH 关卡路径，Clear=1，发首通 gold×10000，delta 含模块 38/3。
	delta := dailyCall(t, s, "PATCH", stagePath(ch.stages[0]), nil, 200)
	if !bytes.Equal(mustDeltaModule(t, delta, eventRewindModuleNumber), loginModuleBlock(s.loginBody, eventRewindModuleNumber)) {
		t.Fatal("delta missing updated module 38")
	}
	if !bytes.Equal(mustDeltaModule(t, delta, 3), loginModuleBlock(s.loginBody, 3)) {
		t.Fatal("delta missing updated inventory module 3")
	}
	if got := itemCountOf(t, s.loginBody, "gold"); got != goldBefore+10000 {
		t.Fatalf("first clear gold = %d, want %d", got, goldBefore+10000)
	}
	chapters, reward := eventRewindStateOf(t, s.loginBody, "Event003")
	if len(chapters) != 1 || len(chapters[0].stages) != len(ch.stages) || !chapters[0].stages[0].clear {
		t.Fatalf("stage clear state = %+v", chapters)
	}
	if reward != eventRewindRewardLocked {
		t.Fatalf("reward enum after partial clear = %d, want 0", reward)
	}

	// 重复通关：幂等，不重复发金币。
	dailyCall(t, s, "POST", stagePath(ch.stages[0]), nil, 200)
	if got := itemCountOf(t, s.loginBody, "gold"); got != goldBefore+10000 {
		t.Fatalf("repeat clear gold = %d, want %d", got, goldBefore+10000)
	}

	// 未全清时领取全清奖励：409。
	dailyCall(t, s, "POST", "/event_rewinds/Event003/all_clear_reward", nil, 409)

	// 未知关卡：404，状态不变。
	before = append([]byte(nil), s.loginBody...)
	dailyCall(t, s, "PATCH", stagePath("NoSuchStage"), nil, 404)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("unknown stage changed state")
	}

	// 清完剩余关卡：Reward 推进到可领取（1）。
	for _, id := range ch.stages[1:] {
		dailyCall(t, s, "PATCH", stagePath(id), nil, 200)
	}
	if _, reward = eventRewindStateOf(t, s.loginBody, "Event003"); reward != eventRewindRewardClaimable {
		t.Fatalf("reward enum after all clear = %d, want 1", reward)
	}

	// 领取全清奖励（2 段路径）：置 Reward=2，发 gem×60，响应带奖励记录。
	gemBefore := itemCountOf(t, s.loginBody, "gem")
	delta = dailyCall(t, s, "POST", "/event_rewinds/Event003/all_clear_reward", nil, 200)
	if !bytes.Equal(mustDeltaModule(t, delta, eventRewindModuleNumber), loginModuleBlock(s.loginBody, eventRewindModuleNumber)) {
		t.Fatal("reward delta missing updated module 38")
	}
	if len(gainItemRecords(t, delta)) == 0 {
		t.Fatal("reward delta missing gain item records")
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != gemBefore+60 {
		t.Fatalf("reward gem = %d, want %d", got, gemBefore+60)
	}
	if _, reward = eventRewindStateOf(t, s.loginBody, "Event003"); reward != eventRewindRewardClaimed {
		t.Fatalf("reward enum after claim = %d, want 2", reward)
	}

	// 二次领取：幂等，不再发 gem。
	dailyCall(t, s, "POST", "/event_rewinds/Event003/all_clear_reward", nil, 200)
	if got := itemCountOf(t, s.loginBody, "gem"); got != gemBefore+60 {
		t.Fatalf("repeat claim gem = %d, want %d", got, gemBefore+60)
	}
	assertSavedProgress(t, s)
}
