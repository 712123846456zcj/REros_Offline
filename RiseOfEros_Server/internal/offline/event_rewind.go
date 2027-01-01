package offline

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 往事回忆（Event Rewind）在登录快照里的模块号。
const eventRewindModuleNumber = 38

// 解锁往事回忆消耗的道具：回忆沙漏（ItemProperties: eventrewindunlockkey / Type UnlockKey）。
const (
	eventRewindKeyItemID   = "eventrewindunlockkey"
	eventRewindKeyItemKind = "UnlockKey"
)

//go:embed tables/event_rewind.csv
var eventRewindTableCSV []byte

// eventRewindChapterRule 一个回忆活动的章节与其关卡顺序。
type eventRewindChapterRule struct {
	id     string
	name   string
	stages []string
}

// eventRewindRule 往事回忆静态规则（SETTINGS EventRewind / EventRewindReward）。
// 表里每个活动当前只有一条章节；多章节按行顺序保留。
type eventRewindRule struct {
	eventID      string
	requiredKeys uint64
	chapters     []eventRewindChapterRule
	reward       shopItem // 完美回忆奖励（全清后领取，EventRewindReward）
}

type eventRewindRules struct {
	events map[string]*eventRewindRule
	order  []string
}

// loadEventRewindRules 读取内嵌 event_rewind.csv（由 SETTINGS_DATASET 导出），
// 维护活动 → 章节 → 关卡树与解锁消耗/全清奖励。
func loadEventRewindRules() (*eventRewindRules, error) {
	rows, err := parseCSVMap(bytes.NewReader(eventRewindTableCSV))
	if err != nil {
		return nil, err
	}
	rules := &eventRewindRules{events: make(map[string]*eventRewindRule)}
	for i, row := range rows {
		eventID := strings.TrimSpace(row["event_id"])
		chapterID := strings.TrimSpace(row["chapter_id"])
		stageID := strings.TrimSpace(row["stage_id"])
		if eventID == "" || chapterID == "" || stageID == "" {
			return nil, errors.New("event rewind table row missing ids at line " + strconv.Itoa(i+2))
		}
		ev, exists := rules.events[eventID]
		if !exists {
			need, err := strconv.ParseUint(strings.TrimSpace(row["required_keys"]), 10, 64)
			if err != nil {
				return nil, err
			}
			qty, err := strconv.ParseUint(strings.TrimSpace(row["reward_quantity"]), 10, 64)
			if err != nil {
				return nil, err
			}
			ev = &eventRewindRule{
				eventID:      eventID,
				requiredKeys: need,
				reward: shopItem{
					ID:    strings.TrimSpace(row["reward_item_id"]),
					Kind:  strings.TrimSpace(row["reward_kind"]),
					Count: qty,
				},
			}
			rules.events[eventID] = ev
			rules.order = append(rules.order, eventID)
		}
		if n := len(ev.chapters); n > 0 && ev.chapters[n-1].id == chapterID {
			ev.chapters[n-1].stages = append(ev.chapters[n-1].stages, stageID)
			continue
		}
		ev.chapters = append(ev.chapters, eventRewindChapterRule{
			id:     chapterID,
			name:   strings.TrimSpace(row["chapter_name"]),
			stages: []string{stageID},
		})
	}
	if len(rules.events) == 0 {
		return nil, errors.New("event rewind table empty")
	}
	return rules, nil
}

// eventRewindUnlocked 模块 38 中是否已有该活动条目（map<string, Event>）。
func eventRewindUnlocked(module []byte, eventID string) bool {
	if len(module) == 0 {
		return false
	}
	fields, err := pbwire.Decode(module)
	if err != nil {
		return false
	}
	for _, f := range fields {
		if f.Num == 1 && f.Wire == 2 && protoStringField(f.Data, 1) == eventID {
			return true
		}
	}
	return false
}

// eventRewindEntry 构造模块 38 的一个 map 条目：
// EventRewinds { #1 map<string, Event> Event }
// Event        { #1 Id, #2 repeated Chapter }（#3 Reward 为全清奖励领取枚举，默认 0）
// Chapter      { #1 Id, #2 repeated Stage }
// Stage        { #1 Id, #2 Clear=false }
func eventRewindEntry(eventID string, rule *eventRewindRule) []byte {
	var eventBytes []byte
	eventBytes = pbwire.AppendBytes(eventBytes, 1, []byte(eventID))
	for _, ch := range rule.chapters {
		var chBytes []byte
		chBytes = pbwire.AppendBytes(chBytes, 1, []byte(ch.id))
		for _, stageID := range ch.stages {
			stage := pbwire.AppendBytes(nil, 1, []byte(stageID))
			chBytes = pbwire.AppendBytes(chBytes, 2, stage)
		}
		eventBytes = pbwire.AppendBytes(eventBytes, 2, chBytes)
	}
	entry := pbwire.AppendBytes(nil, 1, []byte(eventID))
	entry = pbwire.AppendBytes(entry, 2, eventBytes)
	return entry
}

// unlockEventRewindLocked 处理 POST /event_rewinds/{eventId}（UnlockEventRewind）：
// 校验活动存在、模块 38 尚未解锁，扣 RequiredKeys 个回忆沙漏，
// 把该活动的章节/关卡（Clear 全 false）写入模块 38。
func (s *Server) unlockEventRewindLocked(tx *itemGrant, _ string, eventID string) (int, error) {
	if s == nil || s.eventRewinds == nil {
		return http.StatusInternalServerError, errors.New("event rewind rules unavailable")
	}
	rule, ok := s.eventRewinds.events[eventID]
	if !ok {
		return http.StatusNotFound, errors.New("event rewind unavailable")
	}
	if loginModuleBlock(tx.login, eventRewindModuleNumber) == nil {
		return http.StatusConflict, errors.New("event rewind module unavailable")
	}
	module := loginModulePayload(tx.login, eventRewindModuleNumber)
	if eventRewindUnlocked(module, eventID) {
		return http.StatusOK, nil
	}
	need := rule.requiredKeys
	if need == 0 {
		need = 1
	}
	if !tx.canSpend(eventRewindKeyItemID, eventRewindKeyItemKind, need) {
		return http.StatusConflict, errors.New("insufficient event rewind key")
	}
	if err := tx.changeStack(eventRewindKeyItemID, eventRewindKeyItemKind, -int64(need)); err != nil {
		return http.StatusConflict, err
	}
	tx.modules[eventRewindModuleNumber] = pbwire.AppendBytes(module, 1, eventRewindEntry(eventID, rule))
	return http.StatusOK, nil
}

// 全清奖励领取枚举（Event.#3 Reward）：
// 0 = 不可领取（未全清），1 = 可领取（全清），2 = 已领取。
// 客户端 _SyncEventRewindStatus 把 0/1/2 映射为界面状态 1/2/3。
const (
	eventRewindRewardLocked    = 0
	eventRewindRewardClaimable = 1
	eventRewindRewardClaimed   = 2
)

// eventRewindStageState 是模块 38 里一个关卡的可写状态。
type eventRewindStageState struct {
	id    string
	clear bool
}

// eventRewindChapterState 是模块 38 里一个章节的可写状态。
type eventRewindChapterState struct {
	id     string
	stages []eventRewindStageState
}

// decodeEventRewindEvent 解析模块 38 map 值 Event{#1 Id,#2 Chapter,#3 Reward}。
func decodeEventRewindEvent(eventBytes []byte) (id string, chapters []eventRewindChapterState, reward uint64, ok bool) {
	fields, err := pbwire.Decode(eventBytes)
	if err != nil {
		return "", nil, 0, false
	}
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 2:
			id = string(f.Data)
		case f.Num == 2 && f.Wire == 2:
			ch := eventRewindChapterState{}
			chFields, cerr := pbwire.Decode(f.Data)
			if cerr != nil {
				return "", nil, 0, false
			}
			for _, cf := range chFields {
				switch {
				case cf.Num == 1 && cf.Wire == 2:
					ch.id = string(cf.Data)
				case cf.Num == 2 && cf.Wire == 2:
					st := eventRewindStageState{}
					stFields, serr := pbwire.Decode(cf.Data)
					if serr != nil {
						return "", nil, 0, false
					}
					for _, sf := range stFields {
						if sf.Num == 1 && sf.Wire == 2 {
							st.id = string(sf.Data)
						} else if sf.Num == 2 && sf.Wire == 0 {
							st.clear = sf.Var != 0
						}
					}
					ch.stages = append(ch.stages, st)
				}
			}
			chapters = append(chapters, ch)
		case f.Num == 3 && f.Wire == 0:
			reward = f.Var
		}
	}
	return id, chapters, reward, true
}

// encodeEventRewindEvent 按 decodeEventRewindEvent 的结构回写 Event 消息。
func encodeEventRewindEvent(id string, chapters []eventRewindChapterState, reward uint64) []byte {
	out := pbwire.AppendBytes(nil, 1, []byte(id))
	for _, ch := range chapters {
		chBytes := pbwire.AppendBytes(nil, 1, []byte(ch.id))
		for _, st := range ch.stages {
			stage := pbwire.AppendBytes(nil, 1, []byte(st.id))
			if st.clear {
				stage = pbwire.AppendUvarint(stage, 2, 1)
			}
			chBytes = pbwire.AppendBytes(chBytes, 2, stage)
		}
		out = pbwire.AppendBytes(out, 2, chBytes)
	}
	if reward != 0 {
		out = pbwire.AppendUvarint(out, 3, reward)
	}
	return out
}

// eventRewindFindEntry 在模块 38（repeated #1 map entry）中找活动条目，返回字段下标与 Event 字节。
func eventRewindFindEntry(module []byte, eventID string) (int, []byte, bool) {
	fields, err := pbwire.Decode(module)
	if err != nil {
		return -1, nil, false
	}
	for i, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		if protoStringField(f.Data, 1) == eventID {
			return i, gachaBytes(f.Data, 2), true
		}
	}
	return -1, nil, false
}

// eventRewindModuleReplace 用新的 Event 字节替换模块 38 里第 idx 个 map 条目，其余条目原样保留。
func eventRewindModuleReplace(module []byte, idx int, eventID string, eventBytes []byte) []byte {
	fields, err := pbwire.Decode(module)
	if err != nil {
		return module
	}
	entry := pbwire.AppendBytes(nil, 1, []byte(eventID))
	entry = pbwire.AppendBytes(entry, 2, eventBytes)
	out := []byte(nil)
	for i, f := range fields {
		if i == idx {
			out = pbwire.AppendBytes(out, 1, entry)
			continue
		}
		out = appendField(out, f)
	}
	return out
}

// eventRewindAllClear 判断活动是否所有章节的关卡都已通关（至少有一关）。
func eventRewindAllClear(chapters []eventRewindChapterState) bool {
	total := 0
	for _, ch := range chapters {
		for _, st := range ch.stages {
			total++
			if !st.clear {
				return false
			}
		}
	}
	return total > 0
}

// completeEventRewindStageLocked 处理关卡完成
// PATCH /event_rewinds/{eventId}/{chapterId}/{stageId}（CompleteEventRewindStage）：
// 关卡置为已通关；首次通关发该关首通奖励（stageRewards 首通组，RewindEvent* 关卡为 gold×10000）；
// 全部关卡清完后把全清奖励枚举推进到可领取（Reward=1）。重复通关幂等、不重复发奖。
func (s *Server) completeEventRewindStageLocked(tx *itemGrant, eventID, chapterID, stageID string) (int, error) {
	if s == nil || s.eventRewinds == nil {
		return http.StatusInternalServerError, errors.New("event rewind rules unavailable")
	}
	rule, ok := s.eventRewinds.events[eventID]
	if !ok {
		return http.StatusNotFound, errors.New("event rewind unavailable")
	}
	chapterOK, stageOK := false, false
	for _, ch := range rule.chapters {
		if ch.id != chapterID {
			continue
		}
		chapterOK = true
		for _, id := range ch.stages {
			if id == stageID {
				stageOK = true
				break
			}
		}
	}
	if !chapterOK || !stageOK {
		return http.StatusNotFound, errors.New("event rewind stage unavailable")
	}
	if loginModuleBlock(tx.login, eventRewindModuleNumber) == nil {
		return http.StatusConflict, errors.New("event rewind module unavailable")
	}
	module := loginModulePayload(tx.login, eventRewindModuleNumber)
	idx, eventBytes, found := eventRewindFindEntry(module, eventID)
	if !found {
		return http.StatusConflict, errors.New("event rewind not unlocked")
	}
	id, chapters, reward, ok := decodeEventRewindEvent(eventBytes)
	if !ok {
		return http.StatusInternalServerError, errors.New("event rewind state malformed")
	}
	if id != eventID {
		id = eventID
	}
	newlyCleared, targetFound := false, false
	for ci := range chapters {
		if chapters[ci].id != chapterID {
			continue
		}
		for si := range chapters[ci].stages {
			if chapters[ci].stages[si].id != stageID {
				continue
			}
			targetFound = true
			if !chapters[ci].stages[si].clear {
				chapters[ci].stages[si].clear = true
				newlyCleared = true
			}
		}
	}
	if !targetFound {
		return http.StatusNotFound, errors.New("event rewind stage unavailable")
	}
	if eventRewindAllClear(chapters) && reward == eventRewindRewardLocked {
		reward = eventRewindRewardClaimable
	}
	tx.modules[eventRewindModuleNumber] = eventRewindModuleReplace(module, idx, eventID, encodeEventRewindEvent(id, chapters, reward))
	if newlyCleared {
		if rw := s.stageRewards[stageID]; rw != nil {
			for _, it := range rw.First {
				if it.Count == 0 {
					continue
				}
				if err := tx.grant(shopItem{ID: it.ID, Kind: it.Kind, Count: it.Count}); err != nil {
					return http.StatusConflict, err
				}
			}
		}
	}
	return http.StatusOK, nil
}

// claimEventRewindRewardLocked 处理全清奖励领取
// POST /event_rewinds/{eventId}/<后缀>（ReceiveEventRewindAllClearReward）：
// 要求活动已解锁且全部关卡已通关；置 Reward=2 并发放 EventRewindReward（gem×60）。
// 已领取时幂等返回当前状态，不重复发奖。
func (s *Server) claimEventRewindRewardLocked(tx *itemGrant, eventID string) (int, error) {
	if s == nil || s.eventRewinds == nil {
		return http.StatusInternalServerError, errors.New("event rewind rules unavailable")
	}
	rule, ok := s.eventRewinds.events[eventID]
	if !ok {
		return http.StatusNotFound, errors.New("event rewind unavailable")
	}
	if loginModuleBlock(tx.login, eventRewindModuleNumber) == nil {
		return http.StatusConflict, errors.New("event rewind module unavailable")
	}
	module := loginModulePayload(tx.login, eventRewindModuleNumber)
	idx, eventBytes, found := eventRewindFindEntry(module, eventID)
	if !found {
		return http.StatusConflict, errors.New("event rewind not unlocked")
	}
	id, chapters, reward, ok := decodeEventRewindEvent(eventBytes)
	if !ok {
		return http.StatusInternalServerError, errors.New("event rewind state malformed")
	}
	if id != eventID {
		id = eventID
	}
	if !eventRewindAllClear(chapters) {
		return http.StatusConflict, errors.New("event rewind not all clear")
	}
	if reward == eventRewindRewardClaimed {
		tx.modules[eventRewindModuleNumber] = eventRewindModuleReplace(module, idx, eventID, encodeEventRewindEvent(id, chapters, reward))
		return http.StatusOK, nil
	}
	reward = eventRewindRewardClaimed
	tx.modules[eventRewindModuleNumber] = eventRewindModuleReplace(module, idx, eventID, encodeEventRewindEvent(id, chapters, reward))
	if rule.reward.Count > 0 && rule.reward.ID != "" {
		if err := tx.grant(shopItem{ID: rule.reward.ID, Kind: rule.reward.Kind, Count: rule.reward.Count}); err != nil {
			return http.StatusConflict, err
		}
	}
	return http.StatusOK, nil
}

// handleEventRewind 分派 /event_rewinds/ 下的请求：
//   - POST   /event_rewinds/{eventId}                              解锁（UnlockEventRewind）
//   - PATCH  /event_rewinds/{eventId}/{chapterId}/{stageId}        关卡完成（CompleteEventRewindStage，也接受 POST）
//   - POST   /event_rewinds/{eventId}/<后缀>                       全清奖励领取（ReceiveEventRewindAllClearReward，也接受 PATCH）
//
// 其余形态记 warn event rewind route not implemented 并回 400。
func (s *Server) handleEventRewind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPatch {
		w.Header().Set("Allow", "POST, PATCH")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		http.Error(w, "invalid event rewind request", http.StatusBadRequest)
		return
	}
	nonce, err := purchaseNonce(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/event_rewinds/"), "/")
	parts := strings.Split(rest, "/")
	if rest == "" || len(parts) > 3 {
		s.log.Warn("event rewind route not implemented", "method", r.Method, "path", r.URL.Path, "body", hex.EncodeToString(body))
		http.Error(w, "event rewind route not implemented", http.StatusBadRequest)
		return
	}
	action := "unlock"
	eventID := parts[0]
	var chapterID, stageID string
	switch len(parts) {
	case 2:
		action = "reward"
		if s.eventRewinds != nil {
			if _, ok := s.eventRewinds.events[eventID]; !ok {
				if _, ok := s.eventRewinds.events[parts[1]]; ok {
					eventID = parts[1]
				}
			}
		}
	case 3:
		action = "complete"
		chapterID, stageID = parts[1], parts[2]
	}
	s.mu.Lock()
	var delta []byte
	status := http.StatusInternalServerError
	if max(s.rev, nonce) >= math.MaxInt32 {
		status, err = http.StatusConflict, errors.New("revision exhausted")
	} else {
		var tx *itemGrant
		tx, err = newItemGrant(s, s.loginBody, uint64(time.Now().Unix()))
		if err == nil {
			switch action {
			case "complete":
				status, err = s.completeEventRewindStageLocked(tx, eventID, chapterID, stageID)
			case "reward":
				status, err = s.claimEventRewindRewardLocked(tx, eventID)
			default:
				status, err = s.unlockEventRewindLocked(tx, "", eventID)
			}
		}
		if err == nil {
			delta, status, err = tx.commit(nonce)
		}
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("event rewind rejected", "action", action, "event", eventID, "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("event rewind handled", "action", action, "event", eventID, "chapter", chapterID, "stage", stageID, "resp_bytes", len(delta))
	writeProto(w, delta)
}
