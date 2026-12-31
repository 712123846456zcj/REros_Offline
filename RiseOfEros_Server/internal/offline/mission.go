package offline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	missionModule      = 9
	dailyMissionGroup  = 11
	weeklyMissionGroup = 12
	guidedEventKey     = "GuidedEvent_240702"
	guidedEventTrack   = "GuidedEvent_240702/Mission"
)

type missionRewardSelection struct {
	ids        map[uint64]int // zero = unscoped; 12 = explicit weekly
	batchGroup int            // daily or weekly tasks and activity chests; zero for single claims
	eventKey   string         // activity key for #2/#4 event-mission selectors
	eventTrack string         // track key inside the activity
	eventID    uint64         // single explicit claim in the selected event track
	eventPage  bool           // #4: claim every eligible task in the selected event track
}

func parseMissionRewardSelection(body []byte) (missionRewardSelection, error) {
	fields, err := pbwire.Decode(body)
	if err != nil || len(fields) == 0 || len(fields) > 100 {
		return missionRewardSelection{}, errors.New("invalid mission reward request")
	}
	if len(fields) == 1 && fields[0].Num == 9 && fields[0].Wire == 2 {
		category, err := pbwire.Decode(fields[0].Data)
		if err == nil {
			if len(category) == 0 {
				return missionRewardSelection{batchGroup: dailyMissionGroup}, nil
			}
			if len(category) == 1 && category[0].Num == 1 && category[0].Wire == 0 && category[0].Var <= 1 {
				return missionRewardSelection{batchGroup: dailyMissionGroup + int(category[0].Var)}, nil
			}
		}
		return missionRewardSelection{}, errors.New("invalid recurring mission batch category")
	}
	if len(fields) == 1 && fields[0].Num == 2 && fields[0].Wire == 2 {
		key, track, id, err := parseEventMissionSelector(fields[0].Data)
		if err != nil {
			return missionRewardSelection{}, err
		}
		if err := validateEventMissionSelector(key, track); err != nil {
			return missionRewardSelection{}, err
		}
		return missionRewardSelection{eventKey: key, eventTrack: track, eventID: id}, nil
	}
	if len(fields) == 1 && fields[0].Num == 4 && fields[0].Wire == 2 {
		key, track, err := parseEventMissionPageSelector(fields[0].Data)
		if err != nil {
			return missionRewardSelection{}, err
		}
		if err := validateEventMissionSelector(key, track); err != nil {
			return missionRewardSelection{}, err
		}
		return missionRewardSelection{eventKey: key, eventTrack: track, eventPage: true}, nil
	}
	ids := make(map[uint64]int, len(fields))
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			return missionRewardSelection{}, errors.New("unsupported mission reward selector")
		}
		selector, err := pbwire.Decode(f.Data)
		if err != nil || len(selector) < 1 || len(selector) > 2 {
			return missionRewardSelection{}, errors.New("unsupported mission reward selector")
		}
		var id uint64
		var group int
		for _, field := range selector {
			switch {
			case field.Num == 1 && field.Wire == 0 && field.Var == 1 && group == 0:
				group = weeklyMissionGroup // explicit weekly selector, observed on mission 11017
			case field.Num == 2 && field.Wire == 0 && field.Var > 0 && field.Var <= math.MaxInt32 && id == 0:
				id = field.Var
			default:
				return missionRewardSelection{}, errors.New("unsupported mission reward selector")
			}
		}
		if old, exists := ids[id]; id == 0 || (exists && old != group) {
			return missionRewardSelection{}, errors.New("invalid or conflicting mission reward selector")
		}
		ids[id] = group
	}
	return missionRewardSelection{ids: ids}, nil
}

// parseEventMissionSelector parses the #2 EventMission selector emitted by
// RestContext.ReceiveEventMissionReward: {#1 event key, #2 track key, #3 mission id}.
// The guided event and the newbie tutorial (tutorial_251223/tutorial/dayN) share
// this exact shape, so accept any non-empty key/track pair and match it strictly
// against saved module 9 data when claiming.
func parseEventMissionSelector(body []byte) (string, string, uint64, error) {
	invalid := errors.New("unsupported event mission selector")
	fields, err := pbwire.Decode(body)
	if err != nil || len(fields) != 3 {
		return "", "", 0, invalid
	}
	var event, track string
	var id uint64
	for _, field := range fields {
		switch {
		case field.Num == 1 && field.Wire == 2 && len(field.Data) > 0 && event == "":
			event = string(field.Data)
		case field.Num == 2 && field.Wire == 2 && len(field.Data) > 0 && track == "":
			track = string(field.Data)
		case field.Num == 3 && field.Wire == 0 && field.Var > 0 && field.Var <= math.MaxInt32 && id == 0:
			id = field.Var
		default:
			return "", "", 0, invalid
		}
	}
	if event == "" || track == "" || id == 0 {
		return "", "", 0, invalid
	}
	return event, track, id, nil
}

// parseEventMissionPageSelector parses the #4 EventMissionPage selector emitted
// by RestContext.ReceiveEventMissionsReward: {#1 event key, #2 track/page key}.
func parseEventMissionPageSelector(body []byte) (string, string, error) {
	invalid := errors.New("unsupported event mission page selector")
	fields, err := pbwire.Decode(body)
	if err != nil || len(fields) != 2 {
		return "", "", invalid
	}
	var event, track string
	for _, field := range fields {
		switch {
		case field.Num == 1 && field.Wire == 2 && len(field.Data) > 0 && event == "":
			event = string(field.Data)
		case field.Num == 2 && field.Wire == 2 && len(field.Data) > 0 && track == "":
			track = string(field.Data)
		default:
			return "", "", invalid
		}
	}
	if event == "" || track == "" {
		return "", "", invalid
	}
	return event, track, nil
}

func validateEventMissionSelector(event, track string) error {
	if event == guidedEventKey {
		if track != guidedEventTrack {
			return errors.New("unsupported event mission selector")
		}
		return nil
	}
	if !strings.HasPrefix(event, "tutorial_") {
		return errors.New("unsupported event mission selector")
	}
	return nil
}

func missionValue(fields []pbwire.Field, num int) uint64 {
	for _, f := range fields {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	return 0
}

// claimRecurringMissions settles explicit tasks or a group of tasks and its activity chests.
// It leaves reset timers and non-selected groups untouched.
func claimRecurringMissions(module []byte, selection missionRewardSelection) ([]byte, []stageRewardItem, error) {
	groups, err := pbwire.Decode(module)
	if err != nil {
		return nil, nil, err
	}
	seen := map[uint64]bool{}
	var rewards []stageRewardItem
	batch := selection.batchGroup != 0
	batchFound := false
	for g := range groups {
		group := &groups[g]
		if group.Wire != 2 || (group.Num != dailyMissionGroup && group.Num != weeklyMissionGroup) || (batch && group.Num != selection.batchGroup) {
			continue
		}
		if batch {
			if batchFound {
				return nil, nil, errors.New("ambiguous recurring mission group")
			}
			batchFound = true
		}
		groupFields, err := pbwire.Decode(group.Data)
		if err != nil {
			return nil, nil, err
		}
		var points uint64
		changed := false
		for i := range groupFields {
			entry := &groupFields[i]
			if entry.Num != 1 || entry.Wire != 2 {
				continue
			}
			mission, err := pbwire.Decode(entry.Data)
			if err != nil {
				return nil, nil, err
			}
			id := missionValue(mission, 1)
			selectedGroup, selected := selection.ids[id]
			if id == 0 || (!batch && (!selected || (selectedGroup != 0 && selectedGroup != group.Num))) {
				continue
			}
			if seen[id] {
				return nil, nil, fmt.Errorf("ambiguous recurring mission %d", id)
			}
			seen[id] = true
			eligible, err := missionEligible(mission, id)
			if err != nil {
				return nil, nil, err
			}
			if !eligible {
				continue
			}
			items, err := missionItems(mission, id)
			if err != nil {
				return nil, nil, err
			}
			rewards = append(rewards, items...)
			n := missionValue(mission, 13)
			if n > math.MaxInt32 || (n == 0 && len(items) == 0) {
				return nil, nil, fmt.Errorf("malformed reward for mission %d", id)
			}
			if n > 0 {
				pointID := "daily"
				if group.Num == weeklyMissionGroup {
					pointID = "weekly"
				}
				rewards = append(rewards, stageRewardItem{ID: pointID, Kind: "MissionPoint", Count: n})
				points += n
			}
			entry.Data, _ = setVarintField(entry.Data, 11, 1)
			changed = true
		}
		if points > 0 || batch {
			metaIndex := -1
			for i, field := range groupFields {
				if field.Num == 3 && field.Wire == 2 {
					if metaIndex >= 0 {
						return nil, nil, errors.New("ambiguous mission point state")
					}
					metaIndex = i
				}
			}
			if metaIndex < 0 {
				return nil, nil, errors.New("mission point state missing")
			}
			meta := &groupFields[metaIndex]
			updated, chests, err := settleMissionPoints(meta.Data, points, batch)
			if err != nil {
				return nil, nil, err
			}
			meta.Data = updated
			rewards = append(rewards, chests...)
			changed = changed || len(chests) > 0
		}
		if changed {
			group.Data = encodeFields(groupFields)
		}
	}
	if (batch && !batchFound) || (!batch && len(seen) != len(selection.ids)) {
		return nil, nil, errors.New("mission selector not found in daily/weekly groups")
	}
	return encodeFields(groups), rewards, nil
}

// settleMissionPoints uses the saved definitions, not client-supplied items.
// A combined claim includes milestones reached by the tasks in the same request.
func settleMissionPoints(meta []byte, gained uint64, claimChests bool) ([]byte, []stageRewardItem, error) {
	fields, err := pbwire.Decode(meta)
	if err != nil || len(fields) == 0 {
		return nil, nil, errors.New("invalid mission point state")
	}
	points := missionValue(fields, 1)
	if points > math.MaxInt32 || gained > math.MaxInt32-points {
		return nil, nil, errors.New("invalid mission point state")
	}
	points += gained
	var rewards []stageRewardItem
	if claimChests {
		seen := map[uint64]bool{}
		for i := range fields {
			chest := &fields[i]
			if chest.Num != 2 || chest.Wire != 2 {
				continue
			}
			def, err := pbwire.Decode(chest.Data)
			if err != nil {
				return nil, nil, err
			}
			target, rewarded := missionValue(def, 2), missionValue(def, 3)
			if target == 0 || target > math.MaxInt32 || seen[target] || rewarded > 1 {
				return nil, nil, errors.New("invalid or ambiguous activity chest")
			}
			seen[target] = true
			if rewarded != 0 || points < target {
				continue
			}
			items, err := missionRewardItems(def, 1, false)
			if err != nil || len(items) == 0 {
				return nil, nil, fmt.Errorf("missing or unsupported reward for activity chest at %d points", target)
			}
			rewards = append(rewards, items...)
			chest.Data, _ = setVarintField(chest.Data, 3, 1)
		}
		if len(seen) == 0 {
			return nil, nil, errors.New("activity chest definitions missing")
		}
	}
	if len(rewards) > 0 {
		meta = encodeFields(fields)
	}
	if gained > 0 {
		meta, _ = setVarintField(meta, 1, points)
	}
	return meta, rewards, nil
}

func missionEligible(mission []pbwire.Field, id uint64) (bool, error) {
	if missionValue(mission, 11) != 0 || missionValue(mission, 15) != 1 {
		return false, nil
	}
	var threshold uint64
	for _, f := range mission {
		if f.Num == 2 && f.Wire == 2 {
			cond, err := pbwire.Decode(f.Data)
			if err != nil || threshold != 0 || missionValue(cond, 2) == 0 {
				return false, fmt.Errorf("unsupported condition for mission %d", id)
			}
			threshold = missionValue(cond, 2)
		}
	}
	return threshold > 0 && missionValue(mission, 4) >= threshold, nil
}

func missionItems(mission []pbwire.Field, id uint64) ([]stageRewardItem, error) {
	return missionItemsMode(mission, id, false)
}

func missionItemsMode(mission []pbwire.Field, id uint64, allowStamina bool) ([]stageRewardItem, error) {
	items, err := missionRewardItemsMode(mission, 8, true, allowStamina)
	if err != nil {
		return nil, fmt.Errorf("%w for mission %d", err, id)
	}
	return items, nil
}

func missionRewardItems(fields []pbwire.Field, number int, allowExp bool) ([]stageRewardItem, error) {
	return missionRewardItemsMode(fields, number, allowExp, false)
}

func missionRewardItemsMode(fields []pbwire.Field, number int, allowExp, allowStamina bool) ([]stageRewardItem, error) {
	var rewards []stageRewardItem
	for _, f := range fields {
		if f.Num != number || f.Wire != 2 {
			continue
		}
		it, ok := parseStageRewardItem(f.Data)
		if !ok || it.Count == 0 || it.Count > math.MaxInt32 || isInstanceKind(it.Kind) || it.Kind == "MissionPoint" || it.Kind == "ProductNode" || (it.Kind == "Stamina" && !allowStamina) || (it.Kind == "Exp" && (!allowExp || it.ID != "exp")) {
			return nil, errors.New("unsupported reward")
		}
		rewards = append(rewards, it)
	}
	return rewards, nil
}

// Find a unique child by its leading key field, without treating IDs as global
// across activities or even across tracks in one activity.
func findMissionChild(parent []pbwire.Field, number int, key pbwire.Field) (int, []pbwire.Field, error) {
	index := -1
	var child []pbwire.Field
	for i, f := range parent {
		if f.Num != number || f.Wire != 2 {
			continue
		}
		fields, err := pbwire.Decode(f.Data)
		if err != nil {
			return -1, nil, err
		}
		matched := false
		keyCount := 0
		for _, field := range fields {
			if field.Num == 1 && field.Wire == key.Wire {
				keyCount++
				matched = matched || (field.Var == key.Var && bytes.Equal(field.Data, key.Data))
			}
		}
		if matched {
			if index >= 0 || keyCount != 1 {
				return -1, nil, errors.New("ambiguous event mission selector")
			}
			index, child = i, fields
		}
	}
	if index < 0 {
		return -1, nil, errors.New("event mission selector not found")
	}
	return index, child, nil
}

// claimGuidedMission and the newbie tutorial track share one event mission
// layout: module 9.#13 activity key -> #3 track key -> #3 mission entry.
// Newbie missions also carry #13 activity points and an activity-level #5
// point state; points are accumulated in the same transaction as the claim.
func claimEventMission(module []byte, eventKey, trackKey string, id uint64) ([]byte, []stageRewardItem, error) {
	groups, err := pbwire.Decode(module)
	if err != nil {
		return nil, nil, err
	}
	g, event, err := findMissionChild(groups, 13, pbwire.Field{Wire: 2, Data: []byte(eventKey)})
	if err != nil {
		return nil, nil, err
	}
	t, track, err := findMissionChild(event, 3, pbwire.Field{Wire: 2, Data: []byte(trackKey)})
	if err != nil {
		return nil, nil, err
	}
	m, mission, err := findMissionChild(track, 3, pbwire.Field{Wire: 0, Var: id})
	if err != nil {
		return nil, nil, err
	}
	eligible, err := missionEligible(mission, id)
	if err != nil {
		return nil, nil, err
	}
	if !eligible {
		if missionValue(mission, 11) != 0 {
			return module, nil, nil
		}
		return module, nil, nil
	}
	rewards, err := missionItemsMode(mission, id, eventKey != guidedEventKey)
	if err != nil {
		return nil, nil, err
	}
	if len(rewards) == 0 {
		return nil, nil, fmt.Errorf("missing rewards for event mission %d", id)
	}
	if points := missionValue(mission, 13); points > 0 {
		if eventKey == guidedEventKey {
			return nil, nil, fmt.Errorf("unsupported event mission points for mission %d", id)
		}
		if points > math.MaxInt32 {
			return nil, nil, fmt.Errorf("invalid event mission points for mission %d", id)
		}
		pointIdx := -1
		for i, f := range event {
			if f.Num == 5 && f.Wire == 2 {
				if pointIdx >= 0 {
					return nil, nil, fmt.Errorf("ambiguous event mission point state for %s", eventKey)
				}
				pointIdx = i
			}
		}
		if pointIdx < 0 {
			return nil, nil, fmt.Errorf("unsupported event mission points for mission %d", id)
		}
		updated, _, perr := settleMissionPoints(event[pointIdx].Data, points, false)
		if perr != nil {
			return nil, nil, perr
		}
		event[pointIdx].Data = updated
	}
	track[m].Data, _ = setVarintField(track[m].Data, 11, 1)
	event[t].Data = encodeFields(track)
	groups[g].Data = encodeFields(event)
	return encodeFields(groups), rewards, nil
}

// claimEventMissionsAll settles every eligible, unclaimed task on one event
// track, mirroring the single-task rules for rewards, points and idempotency.
func claimEventMissionsAll(module []byte, eventKey, trackKey string) ([]byte, []stageRewardItem, error) {
	groups, err := pbwire.Decode(module)
	if err != nil {
		return nil, nil, err
	}
	g, event, err := findMissionChild(groups, 13, pbwire.Field{Wire: 2, Data: []byte(eventKey)})
	if err != nil {
		return nil, nil, err
	}
	t, track, err := findMissionChild(event, 3, pbwire.Field{Wire: 2, Data: []byte(trackKey)})
	if err != nil {
		return nil, nil, err
	}
	allowStamina := eventKey != guidedEventKey
	seen := map[uint64]bool{}
	var rewards []stageRewardItem
	var totalPoints uint64
	for i := range track {
		entry := &track[i]
		if entry.Num != 3 || entry.Wire != 2 {
			continue
		}
		mission, err := pbwire.Decode(entry.Data)
		if err != nil {
			return nil, nil, err
		}
		id := missionValue(mission, 1)
		if id == 0 {
			return nil, nil, errors.New("invalid event mission id")
		}
		if seen[id] {
			return nil, nil, fmt.Errorf("ambiguous event mission %d", id)
		}
		seen[id] = true
		eligible, err := missionEligible(mission, id)
		if err != nil {
			return nil, nil, err
		}
		if !eligible {
			continue
		}
		items, err := missionItemsMode(mission, id, allowStamina)
		if err != nil {
			return nil, nil, err
		}
		if len(items) == 0 {
			return nil, nil, fmt.Errorf("missing rewards for event mission %d", id)
		}
		points := missionValue(mission, 13)
		if points > 0 {
			if eventKey == guidedEventKey {
				return nil, nil, fmt.Errorf("unsupported event mission points for mission %d", id)
			}
			if points > math.MaxInt32 {
				return nil, nil, fmt.Errorf("invalid event mission points for mission %d", id)
			}
			if totalPoints > math.MaxInt32-points {
				return nil, nil, errors.New("invalid event mission point total")
			}
			totalPoints += points
		}
		rewards = append(rewards, items...)
		entry.Data, _ = setVarintField(entry.Data, 11, 1)
	}
	if len(rewards) == 0 {
		return module, nil, nil
	}
	if totalPoints > 0 {
		pointIdx := -1
		for i, f := range event {
			if f.Num == 5 && f.Wire == 2 {
				if pointIdx >= 0 {
					return nil, nil, fmt.Errorf("ambiguous event mission point state for %s", eventKey)
				}
				pointIdx = i
			}
		}
		if pointIdx < 0 {
			return nil, nil, fmt.Errorf("unsupported event mission points for %s", eventKey)
		}
		updated, _, perr := settleMissionPoints(event[pointIdx].Data, totalPoints, false)
		if perr != nil {
			return nil, nil, perr
		}
		event[pointIdx].Data = updated
	}
	event[t].Data = encodeFields(track)
	groups[g].Data = encodeFields(event)
	return encodeFields(groups), rewards, nil
}

func (s *Server) commitMissionRewardLocked(selection missionRewardSelection) ([]byte, int, error) {
	login := s.loginBody
	originalLogin := login
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	idx, _, module, err := loginModule(blocks, missionModule)
	if err != nil || idx < 0 {
		return nil, http.StatusInternalServerError, errors.New("mission module missing")
	}
	var updatedModule []byte
	var rewards []stageRewardItem
	if selection.eventPage {
		updatedModule, rewards, err = claimEventMissionsAll(module, selection.eventKey, selection.eventTrack)
	} else if selection.eventID != 0 {
		updatedModule, rewards, err = claimEventMission(module, selection.eventKey, selection.eventTrack, selection.eventID)
	} else {
		updatedModule, rewards, err = claimRecurringMissions(module, selection)
	}
	if err != nil {
		return nil, http.StatusUnprocessableEntity, err
	}
	var group, delta []byte
	var xp uint64
	var invChanged bool
	for _, it := range rewards {
		group = pbwire.AppendBytes(group, 1, stageRewardRecord(it))
		switch it.Kind {
		case "MissionPoint":
		case "Exp":
			xp += it.Count
		default:
			login, _, err = GiveItem(login, it.ID, it.Kind, int64(it.Count))
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
			invChanged = true
		}
	}
	if len(rewards) > 0 {
		if invChanged && len(loginModuleBlock(login, 6)) != 0 {
			if login, err = syncAllPoolBalances(login); err == nil {
				login, err = s.refreshGachaAffordable(login)
			}
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
		}
		top, blocks, err = splitBlk2(login)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if blocks, err = setLoginModule(blocks, idx, missionModule, updatedModule); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if xp > 0 {
			pidx, _, profile, err := loginModule(blocks, 2)
			if err != nil || pidx < 0 || len(s.playerLevels) == 0 {
				return nil, http.StatusInternalServerError, errors.New("player experience unavailable")
			}
			updated, _, ok := s.applyProfileExp(profile, xp)
			if !ok {
				return nil, http.StatusInternalServerError, errors.New("invalid player experience state")
			}
			if blocks, err = setLoginModule(blocks, pidx, 2, updated); err != nil {
				return nil, http.StatusInternalServerError, err
			}
		}
		if err := s.writeLoginStateLocked(rebuildBlk2(top, blocks)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		delta = pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
		if invChanged {
			delta = appendModuleDelta(delta, blocks, 3)
		}
		if xp > 0 {
			delta = appendModuleDelta(delta, blocks, 2)
		}
		if pool := loginModuleBlock(login, 6); !bytes.Equal(pool, loginModuleBlock(originalLogin, 6)) {
			delta = appendModuleDelta(delta, blocks, 6)
		}
	}
	delta = appendModuleDelta(delta, blocks, missionModule)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	return pbwire.AppendUvarint(delta, 5, 1), http.StatusOK, nil
}

func (s *Server) handleMissionReward(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		http.Error(w, "invalid mission reward body", http.StatusBadRequest)
		return
	}
	selection, err := parseMissionRewardSelection(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitMissionRewardLocked(selection)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("mission reward rejected", "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("mission reward processed", "batch_group", selection.batchGroup, "missions", len(selection.ids), "event_key", selection.eventKey, "event_track", selection.eventTrack, "event_mission", selection.eventID, "event_all", selection.eventPage, "resp_bytes", len(delta))
	writeProto(w, delta)
}
