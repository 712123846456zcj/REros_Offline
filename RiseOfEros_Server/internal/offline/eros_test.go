package offline

import (
	"bytes"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// erosLogin 构造只含战装模块（5）与蜜室模块（22）的最小 login 快照。
func erosLogin(suitIDs []string, chars map[string][]byte) []byte {
	var suits []byte
	for i, id := range suitIDs {
		state := pbwire.AppendUvarint(nil, 1, uint64(i+1))
		state = pbwire.AppendBytes(state, 2, []byte(id))
		suits = pbwire.AppendBytes(suits, 1, gachaEntry(id, state))
	}
	var eros []byte
	// 固定 key 顺序，便于断言。
	for _, key := range []string{"character_Rana", "character_Ines", "character_Misa"} {
		ch, ok := chars[key]
		if !ok {
			continue
		}
		entry := pbwire.AppendBytes(nil, 1, []byte(key))
		entry = pbwire.AppendBytes(entry, 2, ch)
		eros = pbwire.AppendBytes(eros, 1, entry)
	}
	blk2 := []pbwire.Field{
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 5, suits)},
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 22, eros)},
	}
	return pbwire.AppendBytes(nil, 2, encodeFields(blk2))
}

func erosChar(id string, unlock uint64) []byte {
	ch := pbwire.AppendBytes(nil, 1, []byte(id))
	if unlock > 0 {
		ch = pbwire.AppendUvarint(ch, 3, unlock)
	}
	return ch
}

func TestErosCharacterKey(t *testing.T) {
	cases := map[string]string{
		"suit_Ines_3":            "character_Ines",
		"suit_mobileturrent_001": "character_mobileturrent",
		"gem":                    "",
		"suit_":                  "",
	}
	for in, want := range cases {
		if got := erosCharacterKey(in); got != want {
			t.Errorf("erosCharacterKey(%q)=%q want %q", in, got, want)
		}
	}
}

func TestSyncErosUnlocksByOwnedSuits(t *testing.T) {
	s := &Server{}
	login := erosLogin(
		[]string{"suit_Rana_3", "suit_Ines_2", "suit_mobileturrent_001"},
		map[string][]byte{
			"character_Rana": erosChar("character_Rana", 0),
			"character_Ines": erosChar("character_Ines", 1),
			"character_Misa": erosChar("character_Misa", 0),
		},
	)
	synced, changed, err := s.syncErosUnlocks(login)
	if err != nil || !changed {
		t.Fatalf("syncErosUnlocks changed=%v err=%v", changed, err)
	}
	if _, blocks, _ := splitBlk2(synced); blocks == nil {
		t.Fatal("synced login lost blk2")
	}
	// character_Rana 被置 unlock=1（从无 #3 到有 #3）。
	if got := charUnlock(t, synced, "character_Rana"); !got {
		t.Fatalf("character_Rana still locked")
	}
	// 幂等：第二次无变化。
	if _, again, err := s.syncErosUnlocks(synced); err != nil || again {
		t.Fatalf("second sync changed=%v err=%v", again, err)
	}
	// 未拥有战装的 character_Misa 保持锁定。
	if got := charUnlock(t, synced, "character_Misa"); got {
		t.Fatalf("character_Misa should stay locked")
	}
	// 原 login 未被就地修改（不污染快照）。
	if got := charUnlock(t, login, "character_Rana"); got {
		t.Fatalf("input login mutated")
	}
	// 已解锁的 character_Ines 保持 unlock=1。
	if got := charUnlock(t, synced, "character_Ines"); !got {
		t.Fatalf("character_Ines lost unlock")
	}
}

// charUnlock 读蜜室模块里某人物 key 的 #3 unlock 是否为 1。
func charUnlock(t *testing.T, login []byte, key string) bool {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	_, _, eros, err := loginModule(blocks, erosModuleNumber)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := pbwire.Decode(eros)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range entries {
		if f.Num != 1 || f.Wire != 2 || protoStringField(f.Data, 1) != key {
			continue
		}
		ch := gachaBytes(f.Data, 2)
		fs, err := pbwire.Decode(ch)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range fs {
			if c.Num == 3 && c.Wire == 0 {
				return c.Var == 1
			}
		}
		return false
	}
	return false
}

func TestSyncErosUnlocksMissingModule(t *testing.T) {
	s := &Server{}
	login := pbwire.AppendBytes(nil, 2, encodeFields([]pbwire.Field{
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 5, []byte{0x0a, 0x00})},
	}))
	synced, changed, err := s.syncErosUnlocks(login)
	if err != nil || changed || !bytes.Equal(synced, login) {
		t.Fatalf("missing eros module should be no-op: changed=%v err=%v", changed, err)
	}
}

func TestAppendModuleDeltaIncludesEros(t *testing.T) {
	login := erosLogin([]string{"suit_Rana_3"}, map[string][]byte{
		"character_Rana": erosChar("character_Rana", 0),
	})
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	delta := appendModuleDelta(nil, blocks, erosModuleNumber)
	inner := gachaBytes(gachaBytes(delta, 2), erosModuleNumber)
	if len(inner) == 0 {
		t.Fatalf("delta missing eros module 22: %x", delta)
	}
}
