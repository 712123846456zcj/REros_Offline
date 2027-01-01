package offline

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// Eros gameplay tables are exported from the client's SETTINGS_DATASET.
//
//go:embed tables/eros_*.csv tables/battle_suit_eros_unlocks.csv tables/character_gifts.csv
var erosTableFiles embed.FS

//go:embed assets/character_eros_play.proto.gz
var embeddedErosPlayGZIP []byte

type erosFilmRule struct {
	filmID      string
	itemType    string
	characterID string
	suitID      string
	expRequired uint64
	erosLevel   uint64
}

type erosGiftRule struct {
	itemType string
	exp      uint64
}

type erosRules struct {
	films map[string]erosFilmRule
	gifts map[string]map[string]erosGiftRule
	// suitCharacters 是战装 id → 蜜室人物 key 的真值表（来自 eros_unlocks 表）。
	// 不能靠 suit_ 前缀推导：suit_SFox_1 → character_SweetieFox 与前缀得到的
	// character_SFox 不一致，导致 Sweetie Fox 蜜室人物永远不解锁。
	suitCharacters map[string]string
	// spotlightRooms 是精选蜜室 event_id+"\x00"+room_id → 解锁规则（来自
	// eros_spotlight_rooms 表，由客户端 SETTINGS_DATASET 导出）。
	spotlightRooms map[string]erosSpotlightRoomRule
}

// defaultErosLevel 按胶片类型给出蜜室人物目标等级。BattleSuitErosUnlock
// 表只覆盖部分战装（127 个蜜室战装里仅 42 个有跳级行），缺失时按全表
// 一致的对应关系：雕像→2、回忆→3、姿势→4。
func defaultErosLevel(itemType string) uint64 {
	switch itemType {
	case "ErosStatue":
		return 2
	case "ErosMemory":
		return 3
	case "ErosPosture":
		return 4
	default:
		return 0
	}
}

func loadErosRules() (*erosRules, error) {
	read := func(name string) ([]map[string]string, error) {
		file, err := erosTableFiles.Open("tables/" + name + ".csv")
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return parseCSVMap(file)
	}
	out := &erosRules{
		films:          make(map[string]erosFilmRule),
		gifts:          make(map[string]map[string]erosGiftRule),
		suitCharacters: make(map[string]string),
		spotlightRooms: make(map[string]erosSpotlightRoomRule),
	}

	levelBySuitFilm := make(map[string]uint64)
	levelRows, err := read("battle_suit_eros_unlocks")
	if err != nil {
		return nil, err
	}
	for _, row := range levelRows {
		level, err := strconv.ParseUint(row["eros_level"], 10, 64)
		qty, qtyErr := strconv.ParseUint(row["quantity"], 10, 64)
		filmID, itemType, suitID := row["film_id"], row["item_type"], row["suit_id"]
		key := suitID + "\x00" + filmID
		if err != nil || qtyErr != nil || level == 0 || qty == 0 || filmID == "" || itemType == "" || suitID == "" {
			return nil, fmt.Errorf("invalid battle suit Eros unlock row: %v", row)
		}
		if _, exists := levelBySuitFilm[key]; exists {
			return nil, fmt.Errorf("duplicate Eros level mapping for %q/%q", suitID, filmID)
		}
		levelBySuitFilm[key] = level
	}

	filmRows, err := read("eros_unlocks")
	if err != nil {
		return nil, err
	}
	for _, row := range filmRows {
		threshold, err := strconv.ParseUint(row["exp_required"], 10, 64)
		filmID, itemType := row["film_id"], row["item_type"]
		characterID, suitID := row["character_id"], row["suit_id"]
		if err != nil || threshold == 0 || filmID == "" || itemType == "" || characterID == "" || suitID == "" {
			return nil, fmt.Errorf("invalid Eros unlock row: %v", row)
		}
		if _, exists := out.films[filmID]; exists {
			return nil, fmt.Errorf("duplicate Eros film %q", filmID)
		}
		level := levelBySuitFilm[suitID+"\x00"+filmID]
		if level == 0 {
			level = defaultErosLevel(itemType)
		}
		if level == 0 {
			return nil, fmt.Errorf("invalid Eros item type %q for film %q", itemType, filmID)
		}
		rule := erosFilmRule{
			filmID: filmID, itemType: itemType, characterID: characterID,
			suitID: suitID, expRequired: threshold, erosLevel: level,
		}
		if existing, ok := out.suitCharacters[suitID]; ok && existing != characterID {
			return nil, fmt.Errorf("conflicting Eros character for suit %q: %q vs %q", suitID, existing, characterID)
		}
		out.suitCharacters[suitID] = characterID
		out.films[filmID] = rule
	}

	exps := make(map[string]uint64)
	expRows, err := read("eros_exp_items")
	if err != nil {
		return nil, err
	}
	for _, row := range expRows {
		exp, err := strconv.ParseUint(row["exp"], 10, 64)
		id, itemType := row["item_id"], row["item_type"]
		if err != nil || exp == 0 || id == "" || itemType != "BattleSuitGift" {
			return nil, fmt.Errorf("invalid Eros gift item row: %v", row)
		}
		if _, exists := exps[id]; exists {
			return nil, fmt.Errorf("duplicate Eros gift item %q", id)
		}
		exps[id] = exp
	}

	giftRows, err := read("character_gifts")
	if err != nil {
		return nil, err
	}
	for _, row := range giftRows {
		id, itemType, characterID := row["item_id"], row["item_type"], row["character_id"]
		exp, ok := exps[id]
		if !ok || itemType != "BattleSuitGift" || characterID == "" {
			return nil, fmt.Errorf("invalid Eros character gift row: %v", row)
		}
		if out.gifts[characterID] == nil {
			out.gifts[characterID] = make(map[string]erosGiftRule)
		}
		if _, exists := out.gifts[characterID][id]; exists {
			return nil, fmt.Errorf("duplicate Eros gift %q for %q", id, characterID)
		}
		out.gifts[characterID][id] = erosGiftRule{itemType: itemType, exp: exp}
	}
	roomRows, err := read("eros_spotlight_rooms")
	if err != nil {
		return nil, err
	}
	for _, row := range roomRows {
		eventID, roomID := row["event_id"], row["room_id"]
		keyID, filmID := row["unlock_key_id"], row["eros_item_id"]
		itemType, characterID := row["eros_type"], row["character_id"]
		if eventID == "" || roomID == "" || keyID == "" || filmID == "" || itemType == "" || characterID == "" {
			return nil, fmt.Errorf("invalid Eros Spotlight room row: %v", row)
		}
		key := eventID + "\x00" + roomID
		if _, exists := out.spotlightRooms[key]; exists {
			return nil, fmt.Errorf("duplicate Eros Spotlight room %q/%q", eventID, roomID)
		}
		out.spotlightRooms[key] = erosSpotlightRoomRule{
			eventID: eventID, roomID: roomID, keyItemID: keyID,
			filmID: filmID, itemType: itemType, characterID: characterID,
		}
	}
	if len(out.films) == 0 || len(out.gifts) == 0 {
		return nil, errors.New("Eros tables are empty")
	}
	return out, nil
}

type erosPayment struct {
	id    string
	type_ string
	count uint64
}

func parseErosPayments(body []byte) ([]erosPayment, error) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("decode Eros payment request: %w", err)
	}
	payments := make([]erosPayment, 0, len(fields))
	index := make(map[string]int)
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		pf, err := pbwire.Decode(f.Data)
		if err != nil {
			return nil, errors.New("malformed Eros payment")
		}
		payment := erosPayment{}
		seen := make(map[int]bool)
		var echoID string
		for _, field := range pf {
			if seen[field.Num] && field.Num != 3 {
				return nil, errors.New("duplicate Eros payment field")
			}
			seen[field.Num] = true
			switch field.Num {
			case 1:
				if field.Wire != 2 {
					return nil, errors.New("invalid Eros payment item id")
				}
				payment.id = string(field.Data)
			case 2:
				if field.Wire != 2 {
					return nil, errors.New("invalid Eros payment item type")
				}
				payment.type_ = string(field.Data)
			case 3:
				if field.Wire != 0 {
					return nil, errors.New("invalid Eros payment quantity")
				}
				if math.MaxUint64-payment.count < field.Var {
					return nil, errors.New("Eros payment quantity overflow")
				}
				payment.count += field.Var
			case 4:
				if field.Wire != 2 {
					return nil, errors.New("invalid Eros payment item id echo")
				}
				echoID = string(field.Data)
			}
		}
		if payment.id == "" || payment.type_ == "" || (echoID != "" && echoID != payment.id) {
			return nil, errors.New("incomplete or inconsistent Eros payment")
		}
		if i, ok := index[payment.id]; ok {
			if payments[i].type_ != payment.type_ || math.MaxUint64-payments[i].count < payment.count {
				return nil, errors.New("inconsistent or overflowing Eros payment")
			}
			payments[i].count += payment.count
			continue
		}
		index[payment.id] = len(payments)
		payments = append(payments, payment)
	}
	if len(payments) == 0 {
		return nil, errors.New("Eros payment is empty")
	}
	return payments, nil
}

func erosPathIDs(path string, action string) (characterID, filmID string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 7 || parts[0] != "player" || parts[1] != "character" || parts[3] != "film" || parts[5] != "eros" || parts[6] != action {
		return "", "", false
	}
	return parts[2], parts[4], parts[2] != "" && parts[4] != ""
}

func ownedBattleSuitIDs(blocks []pbwire.Field) map[string]bool {
	out := make(map[string]bool)
	idx, _, module, err := loginModule(blocks, 5)
	if err != nil || idx < 0 {
		return out
	}
	for _, entry := range gachaEntriesOf(module) {
		state := gachaBytes(entry.Data, 2)
		if suitID := protoStringField(state, 2); suitID != "" {
			out[suitID] = true
		}
	}
	return out
}

func updateErosFilm(module []byte, characterID string, rule erosFilmRule, gainedExp uint64) ([]byte, uint64, error) {
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, 0, err
	}
	characterIndex := -1
	var character []byte
	for i, entry := range entries {
		if entry.Num != 1 || entry.Wire != 2 {
			continue
		}
		if protoStringField(entry.Data, 1) != characterID {
			continue
		}
		if characterIndex >= 0 {
			return nil, 0, errors.New("duplicate Eros character entry")
		}
		characterIndex = i
		character = gachaBytes(entry.Data, 2)
	}
	if characterIndex < 0 || len(character) == 0 {
		return nil, 0, errors.New("Eros character state not found")
	}

	charFields, err := pbwire.Decode(character)
	if err != nil {
		return nil, 0, err
	}
	var currentLevel uint64
	for _, field := range charFields {
		if field.Num == 4 && field.Wire == 0 {
			currentLevel = field.Var
			break
		}
	}
	filmIndex := -1
	var film []byte
	for i, field := range charFields {
		if field.Num != 2 || field.Wire != 2 || protoStringField(field.Data, 1) != rule.filmID {
			continue
		}
		if filmIndex >= 0 {
			return nil, 0, errors.New("duplicate Eros film entry")
		}
		filmIndex = i
		film = gachaBytes(field.Data, 2)
	}
	if filmIndex < 0 || len(film) == 0 {
		return nil, 0, errors.New("Eros film state not found")
	}
	filmFields, err := pbwire.Decode(film)
	if err != nil {
		return nil, 0, err
	}
	var currentExp uint64
	for _, field := range filmFields {
		if field.Num == 2 && field.Wire == 0 {
			currentExp = field.Var
			break
		}
	}
	if math.MaxUint64-currentExp < gainedExp {
		return nil, 0, errors.New("Eros experience overflow")
	}
	newExp := currentExp + gainedExp
	updatedFilm, _ := setVarintField(film, 2, newExp)
	if newExp >= rule.expRequired {
		updatedFilm, _ = setVarintField(updatedFilm, 3, 1)
	}
	charFields[filmIndex].Data, _ = pbwire.ReplaceBytes(charFields[filmIndex].Data, 2, updatedFilm)
	updatedCharacter := encodeFields(charFields)
	newLevel := currentLevel
	if rule.erosLevel > 0 && newExp >= rule.expRequired {
		updatedCharacter, _ = setVarintField(updatedCharacter, 4, rule.erosLevel)
		newLevel = rule.erosLevel
	}
	entries[characterIndex].Data, _ = pbwire.ReplaceBytes(entries[characterIndex].Data, 2, updatedCharacter)
	return encodeFields(entries), newLevel, nil
}

// ensureErosLevelAchievement 在新号蜜室人物等级首次从 1 提升后，把模块 20 的
// 教学成就 3（NewbieTutorial / LevelUpEros，目标 1）推进到进度 1、完成 1。
// 客户端 SendGiftTutorial 以 ErosLevelUp<1 判定蜜室引导是否结束；缺少这条
// 更新会让退出蜜室后仍被指引拉回蜜室。只改这一条成就，保留领取位。
func ensureErosLevelAchievement(module []byte, level uint64) ([]byte, bool, error) {
	if level <= 1 {
		return module, false, nil
	}
	fields, err := pbwire.Decode(module)
	if err != nil {
		return module, false, err
	}
	idx := -1
	for i, field := range fields {
		if field.Num != 1 || field.Wire != 2 || protoStringField(field.Data, 1) != "3" {
			continue
		}
		if idx >= 0 {
			return module, false, nil
		}
		idx = i
	}
	if idx < 0 {
		return module, false, nil
	}
	entry := fields[idx].Data
	condition := gachaBytes(entry, 7)
	if protoStringField(entry, 2) != "NewbieTutorial" || protoStringField(condition, 1) != "LevelUpEros" || stageVar(condition, 2) != 1 {
		return module, false, nil
	}
	if stageVar(entry, 9) >= 1 && stageVar(entry, 14) != 0 {
		return module, false, nil
	}
	var ok bool
	if stageVar(entry, 9) < 1 {
		entry, ok = setVarintField(entry, 9, 1)
		if !ok {
			return module, false, errors.New("invalid Eros achievement progress")
		}
	}
	if stageVar(entry, 14) == 0 {
		entry, ok = setVarintField(entry, 14, 1)
		if !ok {
			return module, false, errors.New("invalid Eros achievement completion")
		}
	}
	fields[idx].Data = entry
	return encodeFields(fields), true, nil
}

func (s *Server) handleErosUnlock(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	characterID, filmID, ok := erosPathIDs(path, "unlock")
	if !ok {
		http.NotFound(w, r)
		return
	}
	request, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(request) > 1<<20 {
		writeErr(w, errors.New("invalid or oversized Eros request"))
		return
	}
	payments, err := parseErosPayments(request)
	if err != nil {
		writeErr(w, err)
		return
	}
	filmRule, exists := s.erosFilmRuleFor(filmID)
	if !exists || filmRule.characterID != characterID {
		writeErr(w, errors.New("Eros film does not belong to the requested character"))
		return
	}
	giftRules := s.eros.gifts[characterID]
	var gainedExp uint64
	for _, payment := range payments {
		gift, exists := giftRules[payment.id]
		if !exists || payment.type_ != gift.itemType {
			writeErr(w, fmt.Errorf("gift %q is not valid for %q", payment.id, characterID))
			return
		}
		if payment.count > math.MaxInt64 || (payment.count != 0 && gift.exp > (math.MaxUint64-gainedExp)/payment.count) {
			writeErr(w, errors.New("Eros experience overflow"))
			return
		}
		gainedExp += gift.exp * payment.count
	}
	if gainedExp == 0 {
		writeErr(w, errors.New("Eros payment has no positive quantity"))
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !ownedSuitCharacters(blocks, s.suitCharacterTable())[characterID] {
		w.WriteHeader(http.StatusConflict)
		writeJSONObj(w, map[string]any{"ok": false, "error": "required battle suit is not owned"})
		return
	}
	inventory, err := Inventory(s.loginBody)
	if err != nil {
		writeErr(w, err)
		return
	}
	counts := make(map[string]uint64, len(inventory))
	for _, item := range inventory {
		counts[item.ID] = item.Count
	}
	for _, payment := range payments {
		if counts[payment.id] < payment.count {
			w.WriteHeader(http.StatusConflict)
			writeJSONObj(w, map[string]any{"ok": false, "error": fmt.Sprintf("not enough %s", payment.id)})
			return
		}
	}

	updated := s.loginBody
	for _, payment := range payments {
		if payment.count == 0 {
			continue
		}
		updated, _, err = GiveItem(updated, payment.id, "BattleSuitGift", -int64(payment.count))
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	erosIdx, _, erosModule, err := loginModule(blocks, erosModuleNumber)
	if err != nil || erosIdx < 0 {
		writeErr(w, errors.New("Eros module not found"))
		return
	}
	updatedEros, newLevel, err := updateErosFilm(erosModule, characterID, filmRule, gainedExp)
	if err != nil {
		writeErr(w, err)
		return
	}
	_, updatedBlocks, err := splitBlk2(updated)
	if err != nil {
		writeErr(w, err)
		return
	}
	updatedErosIdx, _, _, err := loginModule(updatedBlocks, erosModuleNumber)
	if err != nil || updatedErosIdx < 0 {
		writeErr(w, errors.New("Eros module missing after payment"))
		return
	}
	updatedBlocks, err = setLoginModule(updatedBlocks, updatedErosIdx, erosModuleNumber, updatedEros)
	if err != nil {
		writeErr(w, err)
		return
	}
	achievementChanged := false
	if newLevel > 1 {
		achIdx, _, achievements, achErr := loginModule(updatedBlocks, achievementModule)
		if achErr != nil {
			writeErr(w, achErr)
			return
		}
		if achIdx >= 0 {
			updatedAchievements, changed, achErr := ensureErosLevelAchievement(achievements, newLevel)
			if achErr != nil {
				writeErr(w, achErr)
				return
			}
			if changed {
				updatedBlocks, err = setLoginModule(updatedBlocks, achIdx, achievementModule, updatedAchievements)
				if err != nil {
					writeErr(w, err)
					return
				}
				achievementChanged = true
			}
		}
	}
	updated = rebuildBlk2(top, updatedBlocks)
	// 同一事务内归一化人物解锁和关联胶片前置条件，避免下一次蜜室
	// 请求从旧 loginBody 重新生成模块 22 后发生回退。
	if synced, changed, syncErr := s.syncErosUnlocks(updated); syncErr != nil {
		writeErr(w, syncErr)
		return
	} else if changed {
		updated = synced
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		writeErr(w, err)
		return
	}

	_, finalBlocks, err := splitBlk2(updated)
	if err != nil {
		writeErr(w, err)
		return
	}
	var delta []byte
	delta = appendModuleDelta(delta, finalBlocks, 3)
	delta = appendModuleDelta(delta, finalBlocks, erosModuleNumber)
	if achievementChanged {
		delta = appendModuleDelta(delta, finalBlocks, achievementModule)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	s.log.Info("character eros gift applied", "character", characterID, "film", filmID, "exp", gainedExp)
	writeProto(w, delta)
}

// erosFilmRuleFor resolves a film rule by its exact table id or by the
// "_lite" alias the client uses when it switches scenes directly inside the
// Eros room (e.g. suit_Kart_posture_2_lite → suit_Kart_posture_2). The static
// tables only carry the base ids, so both lookup sites share this helper.
func (s *Server) erosFilmRuleFor(filmID string) (erosFilmRule, bool) {
	if rule, exists := s.eros.films[filmID]; exists {
		return rule, true
	}
	base, trimmed := strings.CutSuffix(filmID, "_lite")
	if !trimmed || base == "" {
		return erosFilmRule{}, false
	}
	rule, exists := s.eros.films[base]
	return rule, exists
}

func (s *Server) erosPlayDelta(path string) ([]byte, error) {
	characterID, filmID, ok := erosPathIDs(path, "play")
	if !ok {
		return nil, errors.New("invalid Eros play path")
	}
	if filmRule, exists := s.erosFilmRuleFor(filmID); !exists || filmRule.characterID != characterID {
		return nil, errors.New("Eros film does not belong to the requested character")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.erosPlayBody) == 0 {
		return nil, errors.New("Eros play replay template is missing")
	}
	delta, err := s.currentErosPlayDeltaLocked()
	if err != nil {
		return nil, err
	}
	return delta, nil
}

// currentErosPlayDeltaLocked keeps the full module set observed in seq28 while
// replacing every module also present in the current login snapshot.
func (s *Server) currentErosPlayDeltaLocked() ([]byte, error) {
	fields, err := pbwire.Decode(s.erosPlayBody)
	if err != nil {
		return nil, fmt.Errorf("decode Eros play replay: %w", err)
	}
	out := make([]pbwire.Field, 0, len(fields)+2)
	var hasRev, hasOK bool
	for _, f := range fields {
		switch f.Num {
		case 2:
			if f.Wire != 2 {
				return nil, errors.New("invalid Eros play module block")
			}
			inner, decodeErr := pbwire.Decode(f.Data)
			if decodeErr != nil || len(inner) == 0 {
				return nil, errors.New("invalid Eros play module payload")
			}
			if current := loginModuleBlock(s.loginBody, inner[0].Num); len(current) != 0 {
				f.Data = current
			}
		case 4:
			if f.Wire != 0 {
				return nil, errors.New("invalid Eros play revision field")
			}
			f.Var = s.nextRevLocked()
			hasRev = true
		case 5:
			if f.Wire != 0 {
				return nil, errors.New("invalid Eros play status field")
			}
			f.Var = 1
			hasOK = true
		}
		out = append(out, f)
	}
	if !hasRev {
		out = append(out, pbwire.Field{Num: 4, Wire: 0, Var: s.nextRevLocked()})
	}
	if !hasOK {
		out = append(out, pbwire.Field{Num: 5, Wire: 0, Var: 1})
	}
	return encodeFields(out), nil
}
