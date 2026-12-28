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
	out := &erosRules{films: make(map[string]erosFilmRule), gifts: make(map[string]map[string]erosGiftRule)}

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
		rule := erosFilmRule{
			filmID: filmID, itemType: itemType, characterID: characterID,
			suitID: suitID, expRequired: threshold, erosLevel: levelBySuitFilm[suitID+"\x00"+filmID],
		}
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

func updateErosFilm(module []byte, characterID string, rule erosFilmRule, gainedExp uint64) ([]byte, error) {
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
		if protoStringField(entry.Data, 1) != characterID {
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
	var film []byte
	for i, field := range charFields {
		if field.Num != 2 || field.Wire != 2 || protoStringField(field.Data, 1) != rule.filmID {
			continue
		}
		if filmIndex >= 0 {
			return nil, errors.New("duplicate Eros film entry")
		}
		filmIndex = i
		film = gachaBytes(field.Data, 2)
	}
	if filmIndex < 0 || len(film) == 0 {
		return nil, errors.New("Eros film state not found")
	}
	filmFields, err := pbwire.Decode(film)
	if err != nil {
		return nil, err
	}
	var currentExp uint64
	for _, field := range filmFields {
		if field.Num == 2 && field.Wire == 0 {
			currentExp = field.Var
			break
		}
	}
	if math.MaxUint64-currentExp < gainedExp {
		return nil, errors.New("Eros experience overflow")
	}
	newExp := currentExp + gainedExp
	updatedFilm, _ := setVarintField(film, 2, newExp)
	if newExp >= rule.expRequired {
		updatedFilm, _ = setVarintField(updatedFilm, 3, 1)
	}
	charFields[filmIndex].Data, _ = pbwire.ReplaceBytes(charFields[filmIndex].Data, 2, updatedFilm)
	updatedCharacter := encodeFields(charFields)
	if rule.erosLevel > 0 && newExp >= rule.expRequired {
		var currentLevel uint64
		for _, field := range charFields {
			if field.Num == 4 && field.Wire == 0 {
				currentLevel = field.Var
				break
			}
		}
		if rule.erosLevel > currentLevel {
			updatedCharacter, _ = setVarintField(updatedCharacter, 4, rule.erosLevel)
		}
	}
	entries[characterIndex].Data, _ = pbwire.ReplaceBytes(entries[characterIndex].Data, 2, updatedCharacter)
	return encodeFields(entries), nil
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
	filmRule, exists := s.eros.films[filmID]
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
	if !ownedBattleSuitIDs(blocks)[filmRule.suitID] {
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
	updatedEros, err := updateErosFilm(erosModule, characterID, filmRule, gainedExp)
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
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	s.log.Info("character eros gift applied", "character", characterID, "film", filmID, "exp", gainedExp)
	writeProto(w, delta)
}

func (s *Server) erosPlayDelta(path string) ([]byte, error) {
	characterID, filmID, ok := erosPathIDs(path, "play")
	if !ok {
		return nil, errors.New("invalid Eros play path")
	}
	if _, exists := s.eros.films[filmID]; !exists || s.eros.films[filmID].characterID != characterID {
		return nil, errors.New("Eros film does not belong to the requested character")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, err
	}
	var delta []byte
	delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, nil
}
