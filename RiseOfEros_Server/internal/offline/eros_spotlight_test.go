package offline

import (
	"bytes"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func spotlightTestModule(t *testing.T, eventID, roomID string, status uint64) []byte {
	t.Helper()
	room := pbwire.AppendBytes(nil, 1, []byte(roomID))
	room = pbwire.AppendUvarint(room, 2, status)
	room = pbwire.AppendUvarint(room, 3, 1796698800)
	event := pbwire.AppendBytes(nil, 1, []byte(eventID))
	event = pbwire.AppendBytes(event, 2, room)
	duration := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, 1796698800), 2, 1799117999)
	event = pbwire.AppendBytes(event, 4, duration)
	return pbwire.AppendBytes(nil, 1, gachaEntry(eventID, event))
}

func attachLoginModule(t *testing.T, login []byte, num int, module []byte) []byte {
	t.Helper()
	top, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, _, err := loginModule(blocks, num)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err = setLoginModule(blocks, idx, num, module)
	if err != nil {
		t.Fatal(err)
	}
	return rebuildBlk2(top, blocks)
}

func spotlightRoomStatus(t *testing.T, login []byte, eventID, roomID string) uint64 {
	t.Helper()
	module := loginModulePayload(login, erosSpotlightModuleNumber)
	for _, entry := range gachaEntriesOf(module) {
		if protoStringField(entry.Data, 1) != eventID {
			continue
		}
		event := gachaBytes(entry.Data, 2)
		for _, field := range mustDecodeEros(t, event) {
			if field.Num == 2 && protoStringField(field.Data, 1) == roomID {
				return stageVar(field.Data, 2)
			}
		}
	}
	t.Fatalf("Spotlight room %s/%s not found", eventID, roomID)
	return 0
}

func TestErosSpotlightRoomUnlockConsumesKeyAndPersists(t *testing.T) {
	rules, err := loadErosRules()
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := rules.spotlightRooms["ErosSpotlightEvent002\x00Room00201"]
	if !ok || rule.keyItemID != "ErosSpotlightEvent002_Key" || rule.filmID != "suit_Lynn_memory_3_Xmas" || rule.characterID != "character_Lynn" {
		t.Fatalf("unexpected Event002 room rule: %+v", rule)
	}

	login := erosTestLogin("suit_Lynn_4", "character_Lynn", nil,
		erosTestFilm("suit_Lynn_memory_3", 0, false))
	login = attachLoginModule(t, login, erosSpotlightModuleNumber,
		spotlightTestModule(t, "ErosSpotlightEvent002", "Room00201", 1))
	s := newErosTestServer(t, login)
	seedGrantItem(t, s, "ErosSpotlightEvent002_Key", "ErosSpotlightKey", 1)

	req := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("ErosSpotlightEvent002")), 2, []byte("Room00201"))
	delta := dailyCall(t, s, "POST", "/player/eros_spotlight/rooms/unlock", req, 200)
	for _, mod := range []int{3, erosModuleNumber, erosSpotlightModuleNumber} {
		if !bytes.Equal(mustDeltaModule(t, delta, mod), loginModuleBlock(s.loginBody, mod)) {
			t.Fatalf("delta missing updated module %d", mod)
		}
	}
	if got := itemCountOf(t, s.loginBody, "ErosSpotlightEvent002_Key"); got != 0 {
		t.Fatalf("Spotlight key count = %d, want 0", got)
	}
	if got := spotlightRoomStatus(t, s.loginBody, "ErosSpotlightEvent002", "Room00201"); got != 2 {
		t.Fatalf("Spotlight room status = %d, want 2", got)
	}
	level, films := erosTestCharacterState(t, s.loginBody, "character_Lynn")
	if level < 3 {
		t.Fatalf("character_Lynn level = %d, want >= 3", level)
	}
	film, ok := films["suit_Lynn_memory_3_Xmas"]
	if !ok {
		t.Fatal("Xmas film was not added to Eros module")
	}
	exp, unlocked, canUnlock := erosFilmValues(t, film)
	if exp != 90000 || unlocked != 1 || canUnlock != 1 {
		t.Fatalf("Xmas film exp/unlocked/canUnlock = %d/%d/%d, want 90000/1/1", exp, unlocked, canUnlock)
	}
	if meta := gachaBytes(film, 5); len(meta) != 0 {
		t.Fatalf("Xmas film meta not cleared: %x", meta)
	}
	assertSavedProgress(t, s)

	// A repeated claim is idempotent: status stays unlocked and the key is not
	// consumed a second time.
	dailyCall(t, s, "POST", "/player/eros_spotlight/rooms/unlock", req, 200)
	if got := itemCountOf(t, s.loginBody, "ErosSpotlightEvent002_Key"); got != 0 {
		t.Fatalf("repeated claim changed Spotlight key count to %d", got)
	}
	if got := spotlightRoomStatus(t, s.loginBody, "ErosSpotlightEvent002", "Room00201"); got != 2 {
		t.Fatalf("repeated claim changed room status to %d", got)
	}
}

func TestErosSpotlightRoomUnlockRejectsWithoutKeyOrUnknownRoom(t *testing.T) {
	login := erosTestLogin("suit_Lynn_4", "character_Lynn", nil,
		erosTestFilm("suit_Lynn_memory_3", 0, false))
	login = attachLoginModule(t, login, erosSpotlightModuleNumber,
		spotlightTestModule(t, "ErosSpotlightEvent002", "Room00201", 1))
	s := newErosTestServer(t, login)
	before := s.loginBody

	req := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("ErosSpotlightEvent002")), 2, []byte("Room00201"))
	dailyCall(t, s, "POST", "/player/eros_spotlight/rooms/unlock", req, 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("failed Spotlight unlock changed save")
	}

	bad := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("ErosSpotlightEvent002")), 2, []byte("Room99999"))
	dailyCall(t, s, "POST", "/player/eros_spotlight/rooms/unlock", bad, 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("unknown Spotlight room changed save")
	}
	dailyCall(t, s, "POST", "/player/eros_spotlight/rooms/unlock", []byte{1, 2}, 400)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("malformed Spotlight request changed save")
	}
}
