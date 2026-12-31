package offline

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 精选蜜室（ErosSpotlight）在登录快照里的模块号。
const erosSpotlightModuleNumber = 53

type erosSpotlightRoomRule struct {
	eventID     string
	roomID      string
	keyItemID   string
	filmID      string
	itemType    string
	characterID string
}

func defaultErosExpRequired(itemType string) uint64 {
	switch itemType {
	case "ErosStatue":
		return 45000
	case "ErosMemory":
		return 90000
	case "ErosPosture":
		return 135000
	default:
		return 0
	}
}

// parseErosSpotlightClaim 解析 ClaimErosSpotlightRoomRequest {#1 EventId, #2 RoomId}。
func parseErosSpotlightClaim(body []byte) (string, string, error) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return "", "", errors.New("invalid Spotlight room request")
	}
	var eventID, roomID string
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 2:
			if eventID != "" {
				return "", "", errors.New("duplicate Spotlight event id")
			}
			eventID = string(f.Data)
		case f.Num == 2 && f.Wire == 2:
			if roomID != "" {
				return "", "", errors.New("duplicate Spotlight room id")
			}
			roomID = string(f.Data)
		}
	}
	if eventID == "" || roomID == "" {
		return "", "", errors.New("missing Spotlight event or room id")
	}
	return eventID, roomID, nil
}

func replaceOrAppendBytes(msg []byte, num int, val []byte) []byte {
	if out, ok := pbwire.ReplaceBytes(msg, num, val); ok {
		return out
	}
	return pbwire.AppendBytes(msg, num, val)
}

// claimSpotlightRoomStatus 在模块 53 里找到 Event/Room，把 status 从 1 改为 2。
// found=false 表示事件或房间不存在；already=true 表示已经解锁（幂等）。
func claimSpotlightRoomStatus(module []byte, eventID, roomID string) (updated []byte, found, already bool, err error) {
	top, err := pbwire.Decode(module)
	if err != nil {
		return nil, false, false, err
	}
	for i := range top {
		entry := &top[i]
		if entry.Num != 1 || entry.Wire != 2 {
			continue
		}
		if protoStringField(entry.Data, 1) != eventID {
			continue
		}
		eventBytes := gachaBytes(entry.Data, 2)
		if len(eventBytes) == 0 {
			return nil, false, false, errors.New("Spotlight event payload empty")
		}
		eventFields, err := pbwire.Decode(eventBytes)
		if err != nil {
			return nil, false, false, err
		}
		eventChanged := false
		for j := range eventFields {
			room := &eventFields[j]
			if room.Num != 2 || room.Wire != 2 {
				continue
			}
			if protoStringField(room.Data, 1) != roomID {
				continue
			}
			status := stageVar(room.Data, 2)
			switch status {
			case 2:
				return module, true, true, nil
			case 1:
				room.Data, _ = setVarintField(room.Data, 2, 2)
				eventChanged = true
			default:
				return nil, false, false, fmt.Errorf("unexpected Spotlight room status %d", status)
			}
			break
		}
		if !eventChanged {
			return module, false, false, nil
		}
		entry.Data = replaceOrAppendBytes(entry.Data, 2, encodeFields(eventFields))
		return encodeFields(top), true, false, nil
	}
	return module, false, false, nil
}

func erosSpotlightFilmEntry(filmID string, expRequired uint64) []byte {
	state := pbwire.AppendBytes(nil, 1, []byte(filmID))
	state = pbwire.AppendUvarint(state, 2, expRequired)
	state = pbwire.AppendUvarint(state, 3, 1)
	state = pbwire.AppendUvarint(state, 4, 1)
	state = pbwire.AppendBytes(state, 5, nil)
	entry := pbwire.AppendBytes(nil, 1, []byte(filmID))
	return pbwire.AppendBytes(entry, 2, state)
}

// unlockSpotlightFilm 在模块 22 对应角色下补齐并解锁精选蜜室胶片。
func unlockSpotlightFilm(module []byte, rule erosSpotlightRoomRule, expRequired, level uint64) ([]byte, error) {
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, err
	}
	characterIndex := -1
	var character []byte
	for i, entry := range entries {
		if entry.Num != 1 || entry.Wire != 2 {
			continue
		}
		if protoStringField(entry.Data, 1) != rule.characterID {
			continue
		}
		if characterIndex >= 0 {
			return nil, errors.New("duplicate Eros character entry")
		}
		characterIndex = i
		character = gachaBytes(entry.Data, 2)
	}
	if characterIndex < 0 || len(character) == 0 {
		return nil, errors.New("Eros character state not found")
	}
	charFields, err := pbwire.Decode(character)
	if err != nil {
		return nil, err
	}
	filmIndex := -1
	for i, field := range charFields {
		if field.Num != 2 || field.Wire != 2 || protoStringField(field.Data, 1) != rule.filmID {
			continue
		}
		if filmIndex >= 0 {
			return nil, errors.New("duplicate Eros film entry")
		}
		filmIndex = i
	}
	if filmIndex < 0 {
		charFields = append(charFields, pbwire.Field{Num: 2, Wire: 2, Data: erosSpotlightFilmEntry(rule.filmID, expRequired)})
	} else {
		film := gachaBytes(charFields[filmIndex].Data, 2)
		if len(film) == 0 {
			film = erosSpotlightFilmEntry(rule.filmID, expRequired)
		} else {
			if stageVar(film, 2) < expRequired {
				film, _ = setVarintField(film, 2, expRequired)
			}
			film, _ = setVarintField(film, 3, 1)
			film, _ = setVarintField(film, 4, 1)
			film, _, err = clearErosFilmMeta(film)
			if err != nil {
				return nil, err
			}
		}
		charFields[filmIndex].Data = replaceOrAppendBytes(charFields[filmIndex].Data, 2, film)
	}
	updatedCharacter := encodeFields(charFields)
	updatedCharacter, _ = setVarintField(updatedCharacter, 3, 1)
	if level > 0 && stageVar(updatedCharacter, 4) < level {
		updatedCharacter, _ = setVarintField(updatedCharacter, 4, level)
	}
	entries[characterIndex].Data = replaceOrAppendBytes(entries[characterIndex].Data, 2, updatedCharacter)
	return encodeFields(entries), nil
}

// loginModulePayload 取登录快照里某模块消息本体（不含 {模块号: 消息} 包装）。
func loginModulePayload(login []byte, num int) []byte {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return nil
	}
	_, _, payload, err := loginModule(blocks, num)
	if err != nil {
		return nil
	}
	return payload
}

// unlockErosSpotlightRoomLocked 处理 POST /player/eros_spotlight/rooms/unlock。
// 事务内校验并扣除一把活动钥匙，更新模块 53 房间状态与模块 22 蜜室胶片。
func (s *Server) unlockErosSpotlightRoomLocked(tx *itemGrant, _ string, body []byte) (int, error) {
	eventID, roomID, err := parseErosSpotlightClaim(body)
	if err != nil {
		return http.StatusBadRequest, err
	}
	if s == nil || s.eros == nil {
		return http.StatusInternalServerError, errors.New("Eros rules unavailable")
	}
	rule, ok := s.eros.spotlightRooms[eventID+"\x00"+roomID]
	if !ok {
		return http.StatusConflict, errors.New("Spotlight room unavailable")
	}
	mod53 := loginModulePayload(tx.login, erosSpotlightModuleNumber)
	if len(mod53) == 0 {
		return http.StatusConflict, errors.New("Spotlight event unavailable")
	}
	updated53, found, already, err := claimSpotlightRoomStatus(mod53, eventID, roomID)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if !found {
		return http.StatusConflict, errors.New("Spotlight room unavailable")
	}
	if already {
		return http.StatusOK, nil
	}

	expRequired, level := uint64(0), defaultErosLevel(rule.itemType)
	if filmRule, exists := s.eros.films[rule.filmID]; exists {
		expRequired, level = filmRule.expRequired, filmRule.erosLevel
	}
	if expRequired == 0 {
		expRequired = defaultErosExpRequired(rule.itemType)
	}
	if expRequired == 0 || level == 0 {
		return http.StatusInternalServerError, errors.New("invalid Spotlight Eros film rule")
	}
	mod22 := loginModulePayload(tx.login, erosModuleNumber)
	if len(mod22) == 0 {
		return http.StatusConflict, errors.New("Eros module unavailable")
	}
	updated22, err := unlockSpotlightFilm(mod22, rule, expRequired, level)
	if err != nil {
		return http.StatusConflict, err
	}
	if !tx.canSpend(rule.keyItemID, "ErosSpotlightKey", 1) {
		return http.StatusConflict, errors.New("insufficient Spotlight key")
	}
	if err := tx.changeStack(rule.keyItemID, "ErosSpotlightKey", -1); err != nil {
		return http.StatusConflict, err
	}
	tx.modules[erosSpotlightModuleNumber] = updated53
	tx.modules[erosModuleNumber] = updated22
	return http.StatusOK, nil
}
