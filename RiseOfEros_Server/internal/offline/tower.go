package offline

import (
	"encoding/hex"
	"errors"
	"io"
	mathrand "math/rand"
	"net/http"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	towerTeamsModule     = 23
	towerCampaignModule  = 37
	towerFloorClearScore = 1500
)

// handleTowerTeamSet 处理断空塔配队保存 POST /tower_team/set。
// 请求 SetTowerTeamRequest {#1 Idx, #2 TowerTeam{#1 Name, #2 repeated Team}}；
// 用请求中的 TowerTeam 替换登录快照模块 23（TowerTeams）中的目标队伍并落盘，
// 返回携带模块 23 的 PlayerUniversalResponse 增量。
func (s *Server) handleTowerTeamSet(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 128<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitTowerTeamSetLocked(reqBody)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("tower team set rejected", "status", status, "err", err, "req_hex", hex.EncodeToString(reqBody))
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("tower team set", "req_bytes", len(reqBody), "resp_bytes", len(delta), "req_hex", hex.EncodeToString(reqBody))
	writeProto(w, delta)
}

func (s *Server) commitTowerTeamSetLocked(reqBody []byte) ([]byte, int, error) {
	req, err := pbwire.Decode(reqBody)
	if err != nil || len(req) == 0 {
		return nil, http.StatusBadRequest, errors.New("tower team set: bad request")
	}
	var idx uint64
	hasIdx := false
	var teamRaw []byte
	for _, f := range req {
		switch {
		case f.Num == 1 && f.Wire == 0:
			idx = f.Var
			hasIdx = true
		case f.Num == 2 && f.Wire == 2:
			teamRaw = f.Data
		}
	}
	if len(teamRaw) == 0 {
		return nil, http.StatusBadRequest, errors.New("tower team set: team missing")
	}
	teamFields, err := pbwire.Decode(teamRaw)
	if err != nil || len(teamFields) == 0 {
		return nil, http.StatusBadRequest, errors.New("tower team set: bad team")
	}

	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	modIdx, _, mod23, err := loginModule(blocks, towerTeamsModule)
	if err != nil || modIdx < 0 || len(mod23) == 0 {
		return nil, http.StatusInternalServerError, errors.New("tower team module missing")
	}
	modFields, err := pbwire.Decode(mod23)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var teams [][]byte
	for _, f := range modFields {
		if f.Num == 1 && f.Wire == 2 {
			teams = append(teams, f.Data)
		}
	}
	if len(teams) == 0 {
		return nil, http.StatusInternalServerError, errors.New("tower team module empty")
	}

	wantName := protoStringField(teamRaw, 1)
	target := -1
	if wantName != "" {
		for i, t := range teams {
			if protoStringField(t, 1) == wantName {
				target = i
				break
			}
		}
	}
	if target < 0 && hasIdx && idx < uint64(len(teams)) {
		target = int(idx)
	}
	if target < 0 {
		target = 0
	}
	// 请求未带队名时沿用原队伍名，避免把「第N队」清空。
	if wantName == "" {
		if existing := protoStringField(teams[target], 1); existing != "" {
			hasName := false
			for _, f := range teamFields {
				if f.Num == 1 && f.Wire == 2 {
					hasName = true
					break
				}
			}
			if !hasName {
				teamRaw = pbwire.AppendBytes(teamRaw, 1, []byte(existing))
			}
		}
	}
	teams[target] = teamRaw

	teamIdx := 0
	outFields := make([]pbwire.Field, 0, len(modFields))
	for _, f := range modFields {
		if f.Num == 1 && f.Wire == 2 {
			f.Data = teams[teamIdx]
			teamIdx++
		}
		outFields = append(outFields, f)
	}
	newMod23 := encodeFields(outFields)
	if blocks, err = setLoginModule(blocks, modIdx, towerTeamsModule, newMod23); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, towerTeamsModule, newMod23))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleTowerLeaderboard 处理 GET /tower/leaderboard。
// 原版断空塔为常驻玩法；返回 TowerLeaderboards 骨架，按登录模块 37 里的活动 key
// 生成当前榜单条目（无排名数据时留空，避免空响应触发客户端空引用）。
func (s *Server) handleTowerLeaderboard(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	body := s.towerLeaderboardsLocked()
	s.mu.Unlock()
	s.log.Info("tower leaderboard", "resp_bytes", len(body))
	writeProto(w, body)
}

func (s *Server) towerLeaderboardsLocked() []byte {
	eventIDs := towerEventKeys(s.loginBody)
	if len(eventIDs) == 0 {
		eventIDs = []string{"TowerRealm32", "TowerDefinitive"}
	}
	now := uint64(time.Now().Unix())
	var out []byte
	for _, id := range eventIDs {
		var lb []byte
		lb = pbwire.AppendBytes(lb, 1, []byte(id))
		lb = pbwire.AppendUvarint(lb, 2, now)
		lb = pbwire.AppendUvarint(lb, 7, 100)
		var entry []byte
		entry = pbwire.AppendBytes(entry, 1, []byte(id))
		entry = pbwire.AppendBytes(entry, 2, lb)
		out = pbwire.AppendBytes(out, 1, entry)
	}
	out = pbwire.AppendUvarint(out, 3, shopPermanentEnd)
	return out
}

func towerEventKeys(login []byte) []string {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return nil
	}
	_, _, mod, err := loginModule(blocks, 37)
	if err != nil || len(mod) == 0 {
		return nil
	}
	fields, err := pbwire.Decode(mod)
	if err != nil {
		return nil
	}
	var keys []string
	seen := map[string]bool{}
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		key := protoStringField(f.Data, 1)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	return keys
}

// commitTowerStageClearLocked 结算断空塔楼层通关（PATCH /stage/Tower*）。
// 返回 (nil, 0, nil) 表示该关卡没有塔奖励表，交回通用流程。
func (s *Server) commitTowerStageClearLocked(stageID string, reqBody []byte) ([]byte, int, error) {
	if !strings.HasPrefix(stageID, "Tower") {
		return nil, 0, nil
	}
	rw := s.stageRewards[stageID]
	if rw == nil {
		return nil, 0, nil
	}
	_ = reqBody
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	campIdx, _, camp, err := loginModule(blocks, towerCampaignModule)
	if err != nil || campIdx < 0 || len(camp) == 0 {
		return nil, http.StatusInternalServerError, errors.New("tower campaign module missing")
	}
	newCamp, wasCleared, changed, err := markTowerFloorCleared(camp, stageID, towerFloorClearScore)
	if err != nil {
		return nil, http.StatusNotFound, err
	}
	if !changed {
		newCamp = camp
	}

	// 首通发奖；重复通关不重复发首通奖励，仅更新最高分/楼层通关状态。
	first := !wasCleared
	var items []stageRewardItem
	if first {
		items = append(items, rw.First...)
		items = append(items, rollStageDrops(rw, mathrand.Float64)...)
	}

	login := s.loginBody
	instMods := map[int]bool{}
	if len(items) > 0 {
		granted, touched, _, gerr := s.grantStageItemsLocked(s.loginBody, items, uint64(time.Now().Unix()))
		if gerr != nil {
			return nil, http.StatusInternalServerError, gerr
		}
		login = granted
		instMods = touched
	}
	top, blocks, err = splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if campIdx, _, _, err = loginModule(blocks, towerCampaignModule); err != nil || campIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("tower campaign module missing")
	}
	if blocks, err = setLoginModule(blocks, campIdx, towerCampaignModule, newCamp); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	erosChanged := false
	if synced, b2, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated = synced
		blocks = b2
		erosChanged = true
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	s.cleared = true

	delta := []byte(nil)
	if first {
		if shown := stackableRewards(items); len(shown) > 0 {
			delta = pbwire.AppendBytes(delta, 1, stageRewardGroup(shown, "first_time"))
		}
	}
	if invIdx, _, _, err = loginModule(blocks, 3); err == nil && invIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	}
	if campIdx, _, _, err = loginModule(blocks, towerCampaignModule); err == nil && campIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, towerCampaignModule, mustModule(blocks, campIdx, towerCampaignModule)))
	}
	delta = appendInstanceModules(delta, blocks, instMods)
	if erosChanged {
		delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// markTowerFloorCleared 定位模块 37 的楼层并更新 Floor{#1 Cleared, #2 HighestScore}。
func markTowerFloorCleared(mod []byte, stageID string, score uint64) ([]byte, bool, bool, error) {
	fields, err := pbwire.Decode(mod)
	if err != nil {
		return nil, false, false, err
	}
	for i := range fields {
		if fields[i].Num != 1 || fields[i].Wire != 2 {
			continue
		}
		eventEntry, err := pbwire.Decode(fields[i].Data)
		if err != nil {
			continue
		}
		for j := range eventEntry {
			if eventEntry[j].Num != 2 || eventEntry[j].Wire != 2 {
				continue
			}
			towerFields, err := pbwire.Decode(eventEntry[j].Data)
			if err != nil {
				continue
			}
			for k := range towerFields {
				if towerFields[k].Num != 1 || towerFields[k].Wire != 2 {
					continue
				}
				chapterEntry, err := pbwire.Decode(towerFields[k].Data)
				if err != nil {
					continue
				}
				for l := range chapterEntry {
					if chapterEntry[l].Num != 2 || chapterEntry[l].Wire != 2 {
						continue
					}
					newChapter, found, wasCleared, changed, err := towerFloorInChapter(chapterEntry[l].Data, stageID, score)
					if err != nil {
						return nil, false, false, err
					}
					if !found {
						continue
					}
					if changed {
						chapterEntry[l].Data = newChapter
						towerFields[k].Data = encodeFields(chapterEntry)
						eventEntry[j].Data = encodeFields(towerFields)
						fields[i].Data = encodeFields(eventEntry)
						return encodeFields(fields), wasCleared, true, nil
					}
					return mod, wasCleared, false, nil
				}
			}
		}
	}
	return nil, false, false, errors.New("tower floor not found")
}

func towerFloorInChapter(chapter []byte, stageID string, score uint64) ([]byte, bool, bool, bool, error) {
	fields, err := pbwire.Decode(chapter)
	if err != nil {
		return nil, false, false, false, err
	}
	for i := range fields {
		if fields[i].Num != 1 || fields[i].Wire != 2 {
			continue
		}
		entry, err := pbwire.Decode(fields[i].Data)
		if err != nil {
			continue
		}
		if protoStringField(fields[i].Data, 1) != stageID {
			continue
		}
		valIdx := -1
		var floorBody []byte
		for j := range entry {
			if entry[j].Num == 2 && entry[j].Wire == 2 {
				valIdx = j
				floorBody = entry[j].Data
				break
			}
		}
		newFloor, wasCleared, changed := updateTowerFloor(floorBody, score)
		if changed {
			if valIdx >= 0 {
				entry[valIdx].Data = newFloor
			} else {
				entry = append(entry, pbwire.Field{Num: 2, Wire: 2, Data: newFloor})
			}
			fields[i].Data = encodeFields(entry)
			return encodeFields(fields), true, wasCleared, true, nil
		}
		return chapter, true, wasCleared, false, nil
	}
	return chapter, false, false, false, nil
}

func updateTowerFloor(floor []byte, score uint64) ([]byte, bool, bool) {
	fields, err := pbwire.Decode(floor)
	if err != nil {
		fields = nil
	}
	var oldScore uint64
	wasCleared := false
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 0 && f.Var != 0:
			wasCleared = true
		case f.Num == 2 && f.Wire == 0:
			oldScore = f.Var
		}
	}
	newScore := oldScore
	if score > newScore {
		newScore = score
	}
	if wasCleared && newScore == oldScore {
		return floor, wasCleared, false
	}
	out := []byte(nil)
	for _, f := range fields {
		if (f.Num == 1 && f.Wire == 0) || (f.Num == 2 && f.Wire == 0) {
			continue
		}
		out = appendField(out, f)
	}
	out = pbwire.AppendUvarint(out, 1, 1)
	if newScore > 0 {
		out = pbwire.AppendUvarint(out, 2, newScore)
	}
	return out, wasCleared, true
}
