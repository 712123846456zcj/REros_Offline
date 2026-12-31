package offline

import (
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 蜜室（Eros）模块在 login 快照里的模块号（StateUpdate ErosFieldNumber 的离线快照编号）。
// 消息体 = { #1: map<string, Character> characters }，entry = { #1: key "character_<Name>",
// #2: Character{ #1 id, #2 films, #3 unlock(bool), #4 erosLevel, #5 catalogs } }。
// 客户端「人物选择」按 #3 unlock 决定人物是否锁定（m05802 截图：已拥有角色但人物仍锁）。
const erosModuleNumber = 22

// erosCharacterKey 从战装 id 推出人物 key：suit_Ines_3 → character_Ines。
// 非人物战装（suit_mobileturrent_001 等）推出的 key 在 Eros 模块里找不到，自然跳过。
func erosCharacterKey(suitID string) string {
	if !strings.HasPrefix(suitID, "suit_") {
		return ""
	}
	rest := strings.TrimPrefix(suitID, "suit_")
	if i := strings.IndexByte(rest, '_'); i > 0 {
		return "character_" + rest[:i]
	}
	return ""
}

// suitCharacterTable 返回 eros_unlocks 表里的 suit_id → character_id 真值表。
// 静态表未加载（如精简测试夹具）时返回 nil，退回 erosCharacterKey 前缀推导。
func (s *Server) suitCharacterTable() map[string]string {
	if s == nil || s.eros == nil {
		return nil
	}
	return s.eros.suitCharacters
}

// ownedSuitCharacters 收集战装模块（5）里已拥有战装对应的人物 key 集合。
// 优先用 table 的显式映射（suit_SFox_1 → character_SweetieFox），查不到再回退前缀推导。
func ownedSuitCharacters(blocks []pbwire.Field, table map[string]string) map[string]bool {
	out := map[string]bool{}
	idx, _, suits, err := loginModule(blocks, 5)
	if err != nil || idx < 0 {
		return out
	}
	fields, err := pbwire.Decode(suits)
	if err != nil {
		return out
	}
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		state := gachaBytes(f.Data, 2)
		if len(state) == 0 {
			continue
		}
		suitID := protoStringField(state, 2)
		key := table[suitID]
		if key == "" {
			key = erosCharacterKey(suitID)
		}
		if key != "" {
			out[key] = true
		}
	}
	return out
}

// setVarintField 把消息里 #num 的 varint 字段改写为 val；缺失时按字段号升序补入。
func setVarintField(msg []byte, num int, val uint64) ([]byte, bool) {
	fields, err := pbwire.Decode(msg)
	if err != nil {
		return msg, false
	}
	for i, f := range fields {
		if f.Num == num && f.Wire == 0 {
			if f.Var == val {
				return msg, false
			}
			fields[i].Var = val
			return encodeProjectionFields(msg, fields), true
		}
	}
	out := make([]byte, 0, len(msg)+2)
	inserted := false
	for _, f := range fields {
		if !inserted && f.Num > num {
			out = pbwire.AppendUvarint(out, num, val)
			inserted = true
		}
		out = appendField(out, f)
	}
	if !inserted {
		out = pbwire.AppendUvarint(out, num, val)
	}
	return out, true
}

// syncErosUnlocks 按已拥有的战装把蜜室人物和其胶片前置条件同步。
//
// 模块 22 中人物 #3 是蜜室入口解锁位。已拥有关联战装的胶片设置
// #4 CanUnlock=1，并清空 #5 Meta 的限制类型与原因文案。
func (s *Server) syncErosUnlocks(login []byte) ([]byte, bool, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	erosIdx, _, eros, err := loginModule(blocks, erosModuleNumber)
	if err != nil || erosIdx < 0 || len(eros) == 0 {
		return login, false, nil // 快照里没有蜜室模块：保持原样
	}
	ownedSuits := ownedBattleSuitIDs(blocks)
	ownedCharacters := ownedSuitCharacters(blocks, s.suitCharacterTable())
	if len(ownedSuits) == 0 {
		return login, false, nil
	}
	entries, err := pbwire.Decode(eros)
	if err != nil {
		return login, false, err
	}
	changed := false
	erosChanged := false
	var maxLevel uint64
	for i, f := range entries {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		key := protoStringField(f.Data, 1)
		char := gachaBytes(f.Data, 2)
		if key == "" || len(char) == 0 {
			continue
		}
		level := stageVar(char, 4)
		if level > maxLevel {
			maxLevel = level
		}
		charFields, err := pbwire.Decode(char)
		if err != nil {
			return login, false, err
		}
		charChanged := false
		if ownedCharacters[key] {
			var ok bool
			char, ok = setVarintField(char, 3, 1)
			if ok {
				charFields, err = pbwire.Decode(char)
				if err != nil {
					return login, false, err
				}
				charChanged = true
			}
		}

		// 只有本服加载了蜜室静态表时才清理胶片前置条件。测试夹具和
		// 缺表的兼容路径仍只同步人物解锁位。
		if s.eros != nil {
			var unlockedFilmLevel uint64
			for j, filmEntry := range charFields {
				if filmEntry.Num != 2 || filmEntry.Wire != 2 {
					continue
				}
				filmID := protoStringField(filmEntry.Data, 1)
				rule, exists := s.eros.films[filmID]
				if !exists || rule.characterID != key || !ownedSuits[rule.suitID] {
					continue
				}
				film := gachaBytes(filmEntry.Data, 2)
				if stageVar(film, 3) == 1 && rule.erosLevel > unlockedFilmLevel {
					unlockedFilmLevel = rule.erosLevel
				}
				film, available := setVarintField(film, 4, 1)
				updatedFilm, cleared, err := clearErosFilmMeta(film)
				if err != nil {
					return login, false, err
				}
				if !available && !cleared {
					continue
				}
				charFields[j].Data, _ = pbwire.ReplaceBytes(filmEntry.Data, 2, updatedFilm)
				charChanged = true
			}
			// 旧档或缺失等级表行的战装（如 suit_SFox_1）已经解锁了胶片，
			// 但人物 #4 等级停在初始 1：登录时按已解锁胶片补到最高目标等级。
			// 只补 level==1 的档，避免把按低阶胶片设置的 2/3 级再次抬高。
			if unlockedFilmLevel > 0 && level <= 1 {
				updatedCharacter := encodeFields(charFields)
				if unlockedFilmLevel > level {
					if updatedCharacter, ok := setVarintField(updatedCharacter, 4, unlockedFilmLevel); ok {
						charFields, err = pbwire.Decode(updatedCharacter)
						if err != nil {
							return login, false, err
						}
						charChanged = true
						if unlockedFilmLevel > maxLevel {
							maxLevel = unlockedFilmLevel
						}
					}
				}
			}
		}
		if !charChanged {
			continue
		}
		updatedCharacter := encodeFields(charFields)
		entries[i].Data = pbwire.AppendBytes(nil, 1, []byte(key))
		entries[i].Data = pbwire.AppendBytes(entries[i].Data, 2, updatedCharacter)
		erosChanged = true
	}
	if erosChanged {
		if blocks, err = setLoginModule(blocks, erosIdx, erosModuleNumber, encodeProjectionFields(eros, entries)); err != nil {
			return login, false, err
		}
		changed = true
	}
	// 旧存档可能已经在 /eros/unlock 里把人物等级升到 2+，但当时模块 20 的
	// LevelUpEros 成就还没被推进；登录时按现有最高蜜室等级补写，避免退出
	// 蜜室后仍被 SendGiftTutorial 指引拉回去。
	if maxLevel > 1 {
		achIdx, _, achievements, achErr := loginModule(blocks, achievementModule)
		if achErr != nil {
			return login, false, achErr
		}
		if achIdx >= 0 {
			updatedAchievements, achChanged, achErr := ensureErosLevelAchievement(achievements, maxLevel)
			if achErr != nil {
				return login, false, achErr
			}
			if achChanged {
				if blocks, err = setLoginModule(blocks, achIdx, achievementModule, updatedAchievements); err != nil {
					return login, false, err
				}
				changed = true
			}
		}
	}
	if !changed {
		return login, false, nil
	}
	return rebuildBlk2(top, blocks), true, nil
}

// clearErosFilmMeta 将已拥有关联战装的胶片限制信息清空，保留 #5 Meta 字段。
// 同时迁移完整限制信息与早期版本只删类型名后遗留的原因 JSON。
func clearErosFilmMeta(film []byte) ([]byte, bool, error) {
	fields, err := pbwire.Decode(film)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := range fields {
		if fields[i].Num == 5 && fields[i].Wire == 2 && len(fields[i].Data) > 0 {
			fields[i].Data = nil
			changed = true
		}
	}
	if !changed {
		return film, false, nil
	}
	return encodeFields(fields), true, nil
}

// syncErosAfterGrantLocked 在发奖后调用：同步蜜室人物解锁，返回新的 login / blocks 与是否变化。
func (s *Server) syncErosAfterGrantLocked(login []byte) ([]byte, []pbwire.Field, bool) {
	synced, changed, err := s.syncErosUnlocks(login)
	if err != nil || !changed {
		return login, nil, false
	}
	_, blocks, err := splitBlk2(synced)
	if err != nil {
		return login, nil, false
	}
	return synced, blocks, true
}

// appendModuleDelta 把 blocks 里编号为 mod 的模块追加进 delta 的 #2 模块区。
func appendModuleDelta(delta []byte, blocks []pbwire.Field, mod int) []byte {
	if idx, _, _, err := loginModule(blocks, mod); err == nil && idx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, mod, mustModule(blocks, idx, mod)))
	}
	return delta
}
