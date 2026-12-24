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

// ownedSuitCharacters 收集战装模块（5）里已拥有战装对应的人物 key 集合。
func ownedSuitCharacters(blocks []pbwire.Field) map[string]bool {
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
		if key := erosCharacterKey(protoStringField(state, 2)); key != "" {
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

// syncErosUnlocks 按已拥有的战装把蜜室人物（模块 22 的 #3 unlock）置 1。
// 返回改后的 login 与「蜜室模块是否变化」。
func (s *Server) syncErosUnlocks(login []byte) ([]byte, bool, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	erosIdx, _, eros, err := loginModule(blocks, erosModuleNumber)
	if err != nil || erosIdx < 0 || len(eros) == 0 {
		return login, false, nil // 快照里没有蜜室模块：保持原样
	}
	owned := ownedSuitCharacters(blocks)
	if len(owned) == 0 {
		return login, false, nil
	}
	entries, err := pbwire.Decode(eros)
	if err != nil {
		return login, false, err
	}
	changed := false
	for i, f := range entries {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		key := protoStringField(f.Data, 1)
		if !owned[key] {
			continue
		}
		char := gachaBytes(f.Data, 2)
		if len(char) == 0 {
			continue
		}
		out, ok := setVarintField(char, 3, 1)
		if !ok {
			continue
		}
		entries[i].Data = pbwire.AppendBytes(nil, 1, []byte(key))
		entries[i].Data = pbwire.AppendBytes(entries[i].Data, 2, out)
		changed = true
	}
	if !changed {
		return login, false, nil
	}
	if blocks, err = setLoginModule(blocks, erosIdx, erosModuleNumber, encodeProjectionFields(eros, entries)); err != nil {
		return login, false, err
	}
	return rebuildBlk2(top, blocks), true, nil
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
