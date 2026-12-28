package offline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const missionModule = 9

type missionRewardSelection struct {
	ids      map[uint64]int // zero = unscoped; 12 = explicit weekly
	allDaily bool
}

func parseMissionRewardSelection(body []byte) (missionRewardSelection, error) {
	fields, err := pbwire.Decode(body)
	if err != nil || len(fields) == 0 || len(fields) > 100 {
		return missionRewardSelection{}, errors.New("invalid mission reward request")
	}
	if len(fields) == 1 && fields[0].Num == 9 && fields[0].Wire == 2 && len(fields[0].Data) == 0 {
		return missionRewardSelection{allDaily: true}, nil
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
				group = 12 // explicit weekly selector, observed on mission 11017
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

func missionValue(fields []pbwire.Field, num int) uint64 {
	for _, f := range fields {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	return 0
}

// claimRecurringMissions handles daily/weekly IDs or a daily batch in the current
// snapshot. It leaves reset timers, milestones and other mission groups untouched.
func claimRecurringMissions(module []byte, selection missionRewardSelection) ([]byte, []stageRewardItem, error) {
	groups, err := pbwire.Decode(module)
	if err != nil {
		return nil, nil, err
	}
	seen := map[uint64]bool{}
	var rewards []stageRewardItem
	for g := range groups {
		group := &groups[g]
		if group.Wire != 2 || (group.Num != 11 && (selection.allDaily || group.Num != 12)) {
			continue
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
			if id == 0 || (!selection.allDaily && (!selected || (selectedGroup != 0 && selectedGroup != group.Num))) {
				continue
			}
			if seen[id] {
				return nil, nil, fmt.Errorf("ambiguous recurring mission %d", id)
			}
			seen[id] = true
			if missionValue(mission, 11) != 0 || missionValue(mission, 15) != 1 {
				continue
			}
			var threshold uint64
			for _, f := range mission {
				if f.Num == 2 && f.Wire == 2 {
					cond, err := pbwire.Decode(f.Data)
					if err != nil || threshold != 0 || missionValue(cond, 2) == 0 {
						return nil, nil, fmt.Errorf("unsupported condition for mission %d", id)
					}
					threshold = missionValue(cond, 2)
				}
			}
			if threshold == 0 || missionValue(mission, 4) < threshold {
				continue
			}
			start := len(rewards)
			for _, f := range mission {
				if f.Num != 8 || f.Wire != 2 {
					continue
				}
				it, ok := parseStageRewardItem(f.Data)
				if !ok || it.Count == 0 || it.Count > math.MaxInt32 || isInstanceKind(it.Kind) || it.Kind == "MissionPoint" || it.Kind == "Stamina" || it.Kind == "ProductNode" || (it.Kind == "Exp" && it.ID != "exp") {
					return nil, nil, fmt.Errorf("unsupported reward for mission %d", id)
				}
				rewards = append(rewards, it)
			}
			n := missionValue(mission, 13)
			if n > math.MaxInt32 || (n == 0 && len(rewards) == start) {
				return nil, nil, fmt.Errorf("malformed reward for mission %d", id)
			}
			if n > 0 {
				pointID := "daily"
				if group.Num == 12 {
					pointID = "weekly"
				}
				rewards = append(rewards, stageRewardItem{ID: pointID, Kind: "MissionPoint", Count: n})
				points += n
			}
			entry.Data, _ = setVarintField(entry.Data, 11, 1)
			changed = true
		}
		if points > 0 {
			meta := gachaBytes(group.Data, 3)
			fields, err := pbwire.Decode(meta)
			if err != nil || len(fields) == 0 || missionValue(fields, 1) > math.MaxInt32 || points+missionValue(fields, 1) > math.MaxInt32 {
				return nil, nil, errors.New("invalid mission point state")
			}
			meta, _ = setVarintField(meta, 1, missionValue(fields, 1)+points)
			for i := range groupFields {
				if groupFields[i].Num == 3 && groupFields[i].Wire == 2 {
					groupFields[i].Data = meta
					break
				}
			}
		}
		if changed {
			group.Data = encodeFields(groupFields)
		}
	}
	if !selection.allDaily && len(seen) != len(selection.ids) {
		return nil, nil, errors.New("mission selector not found in daily/weekly groups")
	}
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
	updatedModule, rewards, err := claimRecurringMissions(module, selection)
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
	s.log.Info("mission reward processed", "all_daily", selection.allDaily, "missions", len(selection.ids), "resp_bytes", len(delta))
	writeProto(w, delta)
}
