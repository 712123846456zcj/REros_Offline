package offline

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// BattleSuitAwaken 的 SourceRank 0..5 使用同一组消耗。
const (
	suitAwakeEnergyCost = 100
	suitAwakeGoldCost   = 5000
)

// battleSuitAwakeSourceRank reads #1, which protobuf omits at the default rank 0.
func battleSuitAwakeSourceRank(body []byte) (uint64, error) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return 0, fmt.Errorf("invalid battle suit awake request: %w", err)
	}
	if len(fields) == 0 {
		return 0, nil
	}
	if len(fields) != 1 || fields[0].Num != 1 || fields[0].Wire != 0 || fields[0].Var > suitMaxAwakenRank {
		return 0, errors.New("battle suit awake requires a valid source rank")
	}
	return fields[0].Var, nil
}

// commitBattleSuitAwakeLocked validates the client's expected rank before spending materials.
func (s *Server) commitBattleSuitAwakeLocked(suitID string, reqBody []byte) ([]byte, int, error) {
	if suitID == "" {
		return nil, http.StatusBadRequest, errors.New("battle suit awake requires a suit id")
	}
	srcRank, err := battleSuitAwakeSourceRank(reqBody)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, module, err := loginModule(blocks, 5)
	if err != nil || suitIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing or invalid")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entryIdx := -1
	var state []byte
	for i, entry := range entries {
		if entry.Num == 1 && entry.Wire == 2 && protoStringField(entry.Data, 1) == suitID {
			entryIdx, state = i, gachaBytes(entry.Data, 2)
			break
		}
	}
	if entryIdx < 0 {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	if len(state) == 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit instance missing")
	}
	rank := uint64(0)
	if raw := suitCustomDataValue(state, "Rank"); raw != "" {
		rank, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("battle suit %q has invalid rank: %w", suitID, err)
		}
	}
	if rank >= suitMaxAwakenRank {
		return nil, http.StatusConflict, fmt.Errorf("battle suit %q is already at max rank", suitID)
	}

	if srcRank != rank {
		return nil, http.StatusConflict, fmt.Errorf("battle suit %q rank changed: client %d, current %d", suitID, srcRank, rank)
	}

	// 物品 ID 从战装静态 ID 得出，路径参数用来找实例，不直接作为素材 ID。
	suitTypeID := protoStringField(state, 2)
	if suitTypeID == "" {
		return nil, http.StatusInternalServerError, errors.New("battle suit item id missing")
	}
	suitEnergy, charEnergy := suitEnergyID(suitTypeID), suitCharacterEnergyID(suitTypeID)
	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64, len(inv))
	for _, item := range inv {
		have[item.ID] = item.Count
	}
	suitCost := min(have[suitEnergy], suitAwakeEnergyCost)
	charCost := suitAwakeEnergyCost - suitCost
	if have[charEnergy] < charCost || have["gold"] < suitAwakeGoldCost {
		return nil, http.StatusConflict, errors.New("not enough inscriptions or gold to awake battle suit")
	}

	newState, _, err := setSuitCustomData(state, map[string]string{"Rank": strconv.FormatUint(rank+1, 10)})
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	newEntry, ok := pbwire.ReplaceBytes(entries[entryIdx].Data, 2, newState)
	if !ok {
		return nil, http.StatusInternalServerError, errors.New("battle suit instance update failed")
	}
	entries[entryIdx].Data = newEntry
	newModule := encodeFields(entries)

	login := s.loginBody
	for _, cost := range []gachaCost{{suitEnergy, suitEnergyKind, suitCost}, {charEnergy, suitEnergyKind, charCost}, {"gold", "Gold", suitAwakeGoldCost}} {
		if cost.count == 0 {
			continue
		}
		if login, _, err = GiveItem(login, cost.id, cost.kind, -int64(cost.count)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	blocks, err = setLoginModule(blocks, suitIdx, 5, newModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx, _, _, err := loginModule(blocks, 3)
	if err != nil || invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing or invalid")
	}
	if err := s.writeLoginStateLocked(rebuildBlk2(top, blocks)); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	delta := pbwire.AppendBytes(nil, 2, blocks[invIdx].Data)
	delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 5, newModule))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}
