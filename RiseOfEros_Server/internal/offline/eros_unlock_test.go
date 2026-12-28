package offline

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func erosTestFilm(filmID string, exp uint64, unlocked bool) []byte {
	state := pbwire.AppendBytes(nil, 1, []byte(filmID))
	if exp > 0 {
		state = pbwire.AppendUvarint(state, 2, exp)
	}
	if unlocked {
		state = pbwire.AppendUvarint(state, 3, 1)
	}
	state = pbwire.AppendUvarint(state, 4, 1)
	state = pbwire.AppendBytes(state, 5, nil)
	entry := pbwire.AppendBytes(nil, 1, []byte(filmID))
	return pbwire.AppendBytes(entry, 2, state)
}

func erosTestCharacter(characterID string, level uint64, films ...[]byte) []byte {
	character := pbwire.AppendBytes(nil, 1, []byte(characterID))
	for _, film := range films {
		character = pbwire.AppendBytes(character, 2, film)
	}
	character = pbwire.AppendUvarint(character, 4, level)
	entry := pbwire.AppendBytes(nil, 1, []byte(characterID))
	return pbwire.AppendBytes(entry, 2, character)
}

func erosTestLogin(suitID, characterID string, inventory map[string]uint64, films ...[]byte) []byte {
	items := make(map[string]uint64, len(inventory)+1)
	for id, count := range inventory {
		items[id] = count
	}
	if _, ok := items["gold"]; !ok {
		items["gold"] = 9000
	}
	suitState := pbwire.AppendUvarint(nil, 1, 1)
	suitState = pbwire.AppendBytes(suitState, 2, []byte(suitID))
	suitModule := pbwire.AppendBytes(nil, 1, gachaEntry("suit-uid", suitState))
	var inventoryEntries []byte
	for id, count := range items {
		entry := pbwire.AppendBytes(nil, 1, []byte(id))
		entry = pbwire.AppendBytes(entry, 2, itemMsg(id, erosTestItemType(id), count))
		inventoryEntries = pbwire.AppendBytes(inventoryEntries, 1, entry)
	}
	profile := pbwire.AppendBytes(nil, 1, []byte("account-profile-marker"))
	character := erosTestCharacter(characterID, 1, films...)
	erosModule := pbwire.AppendBytes(nil, 1, character)
	blocks := []pbwire.Field{
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 2, profile)},
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 3, inventoryEntries)},
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, 5, suitModule)},
		{Num: 2, Wire: 2, Data: pbwire.AppendBytes(nil, erosModuleNumber, erosModule)},
	}
	return pbwire.AppendBytes(nil, 2, encodeFields(blocks))
}

func erosTestItemType(id string) string {
	if id == "gold" {
		return "Gold"
	}
	switch id {
	case "gem":
		return "Gem"
	case "diamond":
		return "Diamond"
	case "ecoin":
		return "Ecoin"
	default:
		return "BattleSuitGift"
	}
}

func newErosTestServer(t *testing.T, login []byte) *Server {
	t.Helper()
	rules, err := loadErosRules()
	if err != nil {
		t.Fatal(err)
	}
	return &Server{loginBody: login, stateDir: t.TempDir(), log: slog.New(slog.NewTextHandler(io.Discard, nil)), eros: rules}
}

func erosGiftRequest(payments ...erosPayment) []byte {
	var body []byte
	for _, payment := range payments {
		p := pbwire.AppendBytes(nil, 1, []byte(payment.id))
		p = pbwire.AppendBytes(p, 2, []byte(payment.type_))
		if payment.count > 0 {
			p = pbwire.AppendUvarint(p, 3, payment.count)
		}
		p = pbwire.AppendBytes(p, 4, []byte(payment.id))
		body = pbwire.AppendBytes(body, 1, p)
	}
	return body
}

func erosTestRequest(t *testing.T, s *Server, action, characterID, filmID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	path := "/player/character/" + characterID + "/film/" + filmID + "/eros/" + action
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	return response
}

func mustDecodeEros(t *testing.T, body []byte) []pbwire.Field {
	t.Helper()
	fields, err := pbwire.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	return fields
}

func erosTestCharacterState(t *testing.T, login []byte, characterID string) (uint64, map[string][]byte) {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	_, _, module, err := loginModule(blocks, erosModuleNumber)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range gachaEntriesOf(module) {
		if protoStringField(entry.Data, 1) != characterID {
			continue
		}
		character := gachaBytes(entry.Data, 2)
		var level uint64
		films := make(map[string][]byte)
		for _, field := range mustDecodeEros(t, character) {
			switch field.Num {
			case 2:
				if filmID := protoStringField(field.Data, 1); filmID != "" {
					films[filmID] = gachaBytes(field.Data, 2)
				}
			case 4:
				level = field.Var
			}
		}
		return level, films
	}
	t.Fatalf("character %q not found", characterID)
	return 0, nil
}

func erosFilmValues(t *testing.T, film []byte) (uint64, uint64, uint64) {
	t.Helper()
	var exp, unlocked, level uint64
	for _, field := range mustDecodeEros(t, film) {
		switch field.Num {
		case 2:
			exp = field.Var
		case 3:
			unlocked = field.Var
		case 4:
			level = field.Var
		}
	}
	return exp, unlocked, level
}

func decodedDeltaModules(t *testing.T, delta []byte) map[int][]byte {
	t.Helper()
	out := make(map[int][]byte)
	for _, field := range mustDecodeEros(t, delta) {
		if field.Num != 2 || field.Wire != 2 {
			continue
		}
		inner := mustDecodeEros(t, field.Data)
		if len(inner) != 0 {
			out[inner[0].Num] = field.Data
		}
	}
	return out
}

func mustDeltaModule(t *testing.T, delta []byte, id int) []byte {
	t.Helper()
	if block := decodedDeltaModules(t, delta)[id]; len(block) > 0 {
		return block
	}
	t.Fatalf("delta missing module %d", id)
	return nil
}

func TestLoadErosRules(t *testing.T) {
	rules, err := loadErosRules()
	if err != nil {
		t.Fatal(err)
	}
	if got := rules.films["suit_Kart_statue_6"]; got.characterID != "character_Kart" || got.suitID != "suit_Kart_3" || got.expRequired != 45000 || got.erosLevel != 2 {
		t.Fatalf("unexpected Kart statue rule: %+v", got)
	}
	if got := rules.gifts["character_Kart"]["exp_eros_1"]; got.itemType != "BattleSuitGift" || got.exp != 200 {
		t.Fatalf("unexpected Kart gift rule: %+v", got)
	}
}

func TestErosUnlockDeductsPaymentsAndPersistsTarget(t *testing.T) {
	login := erosTestLogin("suit_Kart_3", "character_Kart", map[string]uint64{
		"exp_eros_1": 5, "exp_eros_3": 11, "gold": 9000, "gem": 2345, "diamond": 9876, "ecoin": 777,
	}, erosTestFilm("suit_Kart_statue_6", 0, false), erosTestFilm("suit_Kart_memory_6", 0, false))
	s := newErosTestServer(t, login)
	response := erosTestRequest(t, s, "unlock", "character_Kart", "suit_Kart_statue_6", erosGiftRequest(
		erosPayment{id: "exp_eros_1", type_: "BattleSuitGift", count: 5},
		erosPayment{id: "exp_eros_3", type_: "BattleSuitGift", count: 11},
	))
	if response.Code != http.StatusOK {
		t.Fatalf("unlock status=%d body=%s", response.Code, response.Body.String())
	}
	level, films := erosTestCharacterState(t, s.loginBody, "character_Kart")
	exp, unlocked, filmLevel := erosFilmValues(t, films["suit_Kart_statue_6"])
	if exp != 45000 || unlocked != 1 || filmLevel != 1 || level != 2 {
		t.Fatalf("wrong Eros progression: exp=%d unlocked=%d film-level=%d char-level=%d", exp, unlocked, filmLevel, level)
	}
	if otherExp, _, _ := erosFilmValues(t, films["suit_Kart_memory_6"]); otherExp != 0 {
		t.Fatalf("unrequested film changed: exp=%d", otherExp)
	}
	inventory, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]uint64{}
	for _, item := range inventory {
		counts[item.ID] = item.Count
	}
	if counts["exp_eros_1"] != 0 || counts["exp_eros_3"] != 0 || counts["gold"] != 9000 || counts["gem"] != 2345 || counts["diamond"] != 9876 || counts["ecoin"] != 777 {
		t.Fatalf("unexpected inventory after Eros gift: %+v", counts)
	}
	if !bytes.Equal(loginModuleBlock(login, 2), loginModuleBlock(s.loginBody, 2)) {
		t.Fatal("account/profile module changed")
	}
	if !bytes.Equal(loginModuleBlock(s.loginBody, 22), mustDeltaModule(t, response.Body.Bytes(), 22)) || !bytes.Equal(loginModuleBlock(s.loginBody, 3), mustDeltaModule(t, response.Body.Bytes(), 3)) {
		t.Fatal("response does not contain the persisted inventory and Eros modules")
	}
	stored, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(stored, s.loginBody) {
		t.Fatalf("persisted state mismatch: err=%v", err)
	}
}

func TestErosUnlockThresholdAndObservedInesSample(t *testing.T) {
	t.Run("threshold not yet reached", func(t *testing.T) {
		login := erosTestLogin("suit_Kart_3", "character_Kart", map[string]uint64{"exp_eros_3": 11}, erosTestFilm("suit_Kart_statue_6", 0, false))
		s := newErosTestServer(t, login)
		response := erosTestRequest(t, s, "unlock", "character_Kart", "suit_Kart_statue_6", erosGiftRequest(erosPayment{id: "exp_eros_3", type_: "BattleSuitGift", count: 11}))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		level, films := erosTestCharacterState(t, s.loginBody, "character_Kart")
		exp, unlocked, _ := erosFilmValues(t, films["suit_Kart_statue_6"])
		if exp != 44000 || unlocked != 0 || level != 1 {
			t.Fatalf("threshold crossed early: exp=%d unlocked=%d level=%d", exp, unlocked, level)
		}
	})

	t.Run("observed Ines memory request", func(t *testing.T) {
		login := erosTestLogin("suit_Ines_3", "character_Ines", map[string]uint64{"exp_eros_3": 23}, erosTestFilm("suit_Ines_memory_6", 0, false))
		s := newErosTestServer(t, login)
		response := erosTestRequest(t, s, "unlock", "character_Ines", "suit_Ines_memory_6", erosGiftRequest(erosPayment{id: "exp_eros_3", type_: "BattleSuitGift", count: 23}))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		level, films := erosTestCharacterState(t, s.loginBody, "character_Ines")
		exp, unlocked, _ := erosFilmValues(t, films["suit_Ines_memory_6"])
		if exp != 92000 || unlocked != 1 || level != 3 {
			t.Fatalf("observed sample mismatch: exp=%d unlocked=%d level=%d", exp, unlocked, level)
		}
	})
}

func TestErosUnlockRejectsWithoutChangingState(t *testing.T) {
	cases := []struct {
		name, suitID, character, film string
		inventory                     map[string]uint64
		payments                      []erosPayment
		status                        int
	}{
		{"insufficient gift", "suit_Kart_3", "character_Kart", "suit_Kart_statue_6", map[string]uint64{"exp_eros_3": 10}, []erosPayment{{id: "exp_eros_3", type_: "BattleSuitGift", count: 11}}, http.StatusConflict},
		{"unowned matching suit", "suit_Kart_1", "character_Kart", "suit_Kart_statue_6", map[string]uint64{"exp_eros_3": 12}, []erosPayment{{id: "exp_eros_3", type_: "BattleSuitGift", count: 12}}, http.StatusConflict},
		{"character mismatch", "suit_Kart_3", "character_Kart", "suit_Ines_statue_6", map[string]uint64{"exp_eros_3": 12}, []erosPayment{{id: "exp_eros_3", type_: "BattleSuitGift", count: 12}}, http.StatusBadRequest},
		{"wrong gift type", "suit_Kart_3", "character_Kart", "suit_Kart_statue_6", map[string]uint64{"exp_eros_3": 12}, []erosPayment{{id: "exp_eros_3", type_: "Other", count: 12}}, http.StatusBadRequest},
		{"empty payment", "suit_Kart_3", "character_Kart", "suit_Kart_statue_6", map[string]uint64{"exp_eros_3": 12}, []erosPayment{{id: "exp_eros_3", type_: "BattleSuitGift"}}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			login := erosTestLogin(tc.suitID, tc.character, tc.inventory, erosTestFilm(tc.film, 0, false))
			s := newErosTestServer(t, login)
			response := erosTestRequest(t, s, "unlock", tc.character, tc.film, erosGiftRequest(tc.payments...))
			if response.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", response.Code, tc.status, response.Body.String())
			}
			if !bytes.Equal(login, s.loginBody) {
				t.Fatal("failed request modified in-memory state")
			}
			if _, err := os.Stat(filepath.Join(s.stateDir, "login.proto")); !os.IsNotExist(err) {
				t.Fatalf("failed request unexpectedly wrote state: %v", err)
			}
		})
	}
}

func TestErosPlayDoesNotReplayStaleModules(t *testing.T) {
	login := erosTestLogin("suit_Kart_3", "character_Kart", map[string]uint64{"gold": 9000}, erosTestFilm("suit_Kart_statue_6", 45000, true))
	s := newErosTestServer(t, login)
	response := erosTestRequest(t, s, "play", "character_Kart", "suit_Kart_statue_6", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if !bytes.Equal(login, s.loginBody) {
		t.Fatal("Eros play changed saved state")
	}
	if !bytes.Equal(loginModuleBlock(login, 22), mustDeltaModule(t, response.Body.Bytes(), 22)) {
		t.Fatal("Eros play response does not reflect the current Eros state")
	}
	modules := decodedDeltaModules(t, response.Body.Bytes())
	if len(modules) != 1 || len(modules[22]) == 0 {
		t.Fatalf("Eros play replayed unrelated modules: %v", modules)
	}
}
