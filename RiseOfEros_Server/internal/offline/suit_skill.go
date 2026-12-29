package offline

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// parseBattleSuitSkillUpgradeRequest parses {1: sourceLevel, 2: targetLevel}.
func parseBattleSuitSkillUpgradeRequest(body []byte) (source, target uint64, err error) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid battle suit skill upgrade request: %w", err)
	}
	seen := [3]bool{}
	for _, f := range fields {
		if f.Wire != 0 || (f.Num != 1 && f.Num != 2) || seen[f.Num] {
			return 0, 0, errors.New("battle suit skill upgrade requires unique source and target levels")
		}
		seen[f.Num] = true
		if f.Num == 1 {
			source = f.Var
		} else {
			target = f.Var
		}
	}
	if !seen[1] || !seen[2] || source == 0 || target <= source {
		return 0, 0, errors.New("battle suit skill upgrade requires increasing source and target levels")
	}
	return source, target, nil
}

// battleSuitSkillUpgradeCost is BattleSuitSkillUpgradeConsumes represented by
// the static table: rarity R/SR/SSR = 1/8/10, slot bases = 1000/2500/6000,
// and level factors = 1/2/3/3.6/4.32/5.184/5.184.
func battleSuitSkillUpgradeCost(rarity, index int, source uint64) (uint64, bool) {
	scale := map[int]uint64{0: 1, 1: 8, 2: 10}[rarity]
	slotBase := map[int]uint64{0: 1000, 1: 2500, 2: 6000, 3: 6000}[index]
	factor := map[uint64]uint64{1: 1000, 2: 2000, 3: 3000, 4: 3600, 5: 4320, 6: 5184, 7: 5184}[source]
	if scale == 0 || slotBase == 0 || factor == 0 {
		return 0, false
	}
	return slotBase * scale * factor / 1000, true
}

// commitBattleSuitSkillUpgradeLocked settles the entire requested range or leaves the save unchanged.
func (s *Server) commitBattleSuitSkillUpgradeLocked(suitID string, index int, reqBody []byte, nonce uint64) ([]byte, int, error) {
	if suitID == "" || index < 0 || index > 3 {
		return nil, http.StatusBadRequest, errors.New("invalid battle suit skill path")
	}
	source, target, err := parseBattleSuitSkillUpgradeRequest(reqBody)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, module, err := loginModule(blocks, 5)
	if err != nil || suitIdx < 0 || len(module) == 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	entryIdx, state, ok := lookupSuitEntry(module, suitID)
	if !ok || entryIdx < 0 {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	key := "Skill" + strconv.Itoa(index)
	current := uint64(1)
	if raw := suitCustomDataValue(state, key); raw != "" {
		current, err = strconv.ParseUint(raw, 10, 64)
		if err != nil || current == 0 {
			return nil, http.StatusInternalServerError, fmt.Errorf("battle suit %q has invalid %s", suitID, key)
		}
	}
	if source != current {
		return nil, http.StatusConflict, fmt.Errorf("battle suit %q %s changed: client %d, current %d", suitID, key, source, current)
	}
	rank := uint64(0)
	if raw := suitCustomDataValue(state, "Rank"); raw != "" {
		rank, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("battle suit %q has invalid rank: %w", suitID, err)
		}
	}
	if rank > suitMaxAwakenRank {
		return nil, http.StatusInternalServerError, fmt.Errorf("battle suit %q has invalid rank %d", suitID, rank)
	}
	maxLevel := rank + 1
	if current >= maxLevel || target > maxLevel {
		return nil, http.StatusConflict, fmt.Errorf("battle suit %q %s exceeds rank cap %d", suitID, key, maxLevel)
	}
	suitTypeID := protoStringField(state, 2)
	rarity := s.rewardLevel(suitTypeID, "BattleSuit")
	var cost uint64
	for level := source; level < target; level++ {
		step, ok := battleSuitSkillUpgradeCost(rarity, index, level)
		if !ok {
			return nil, http.StatusServiceUnavailable, fmt.Errorf("skill cost unavailable for %q rarity=%d index=%d level=%d", suitTypeID, rarity, index, level)
		}
		cost += step
	}
	if max(s.rev, nonce) >= math.MaxInt32 {
		return nil, http.StatusConflict, errors.New("skill upgrade revision exhausted")
	}
	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var gold uint64
	for _, item := range inv {
		if item.ID == "gold" {
			gold = item.Count
			break
		}
	}
	if gold < cost {
		return nil, http.StatusConflict, fmt.Errorf("not enough gold (have %d, need %d)", gold, cost)
	}
	newState, _, err := setSuitCustomData(state, map[string]string{key: strconv.FormatUint(target, 10)})
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entryData, ok := pbwire.ReplaceBytes(entries[entryIdx].Data, 2, newState)
	if !ok {
		return nil, http.StatusInternalServerError, errors.New("battle suit skill update failed")
	}
	entries[entryIdx].Data = entryData
	newModule := encodeFields(entries)

	login, _, err := GiveItem(s.loginBody, "gold", "Gold", -int64(cost))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	top, blocks, err = splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, _, err = loginModule(blocks, 5)
	if err != nil || suitIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing after payment")
	}
	blocks, err = setLoginModule(blocks, suitIdx, 5, newModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	// Preserve a newer client revision when the local service has just restarted.
	s.rev = max(s.rev, nonce)
	var delta []byte
	delta = appendModuleDelta(delta, blocks, 3)
	delta = appendModuleDelta(delta, blocks, 5)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}
