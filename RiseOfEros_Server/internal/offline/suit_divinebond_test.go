package offline

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const divineBondTestPath = "/player/battle_suit/" + awakeTestSuit + "/divinebond"

func divineBondFixture(t *testing.T, raw string) *Server {
	t.Helper()
	s := awakeFixture(t, 3, 70, 30, 10000000)
	var err error
	s.divineBond, err = loadDivineBondNodes()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"DivineBond_Unlock_0", "DivineBond_Unlock_1", "DivineBond_Unlock_2", "DivineBond_Unlock_3", "DivineBond_Unlock_4", "DivineBond_Unlock_SSP", "DivineBond_Unlock_SP"} {
		s.loginBody, _, err = GiveItem(s.loginBody, id, "BattleSuitDivineBond", 10000)
		if err != nil {
			t.Fatal(err)
		}
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	index, _, module, err := loginModule(blocks, 5)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := setSuitCustomData(gachaBytes(entries[0].Data, 2), map[string]string{"DivineBond": raw})
	if err != nil {
		t.Fatal(err)
	}
	entries[0].Data, _ = pbwire.ReplaceBytes(entries[0].Data, 2, state)
	// Extra fields before and after the entry must survive transaction assembly.
	module = pbwire.AppendUvarint(nil, 99, 11)
	module = append(module, encodeFields(entries)...)
	blocks, err = setLoginModule(blocks, index, 5, module)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(s.loginBody); err != nil {
		t.Fatal(err)
	}
	return s
}

func divineBondRequest(upgrades map[int]int, layer bool) []byte {
	positions := make([]int, 0, len(upgrades))
	for position := range upgrades {
		positions = append(positions, position)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(positions)))
	var body []byte
	for _, position := range positions {
		var entry []byte
		if position != 0 {
			entry = pbwire.AppendUvarint(entry, 1, uint64(position))
		}
		entry = pbwire.AppendUvarint(entry, 2, uint64(upgrades[position]))
		body = pbwire.AppendBytes(body, 1, entry)
	}
	if layer {
		body = pbwire.AppendUvarint(body, 2, 1)
	}
	return body
}

func divineBondPost(s *Server, body []byte) *httptest.ResponseRecorder {
	result := httptest.NewRecorder()
	s.Handler().ServeHTTP(result, httptest.NewRequest(http.MethodPost, divineBondTestPath, bytes.NewReader(body)))
	return result
}

func divineBondSaved(t *testing.T, s *Server) map[int]int {
	t.Helper()
	raw := suitCustomDataValue(suitCustomOf(t, s.loginBody, awakeTestSuit), "DivineBond")
	levels, err := parseDivineBondLevels(raw, s.divineBond[awakeTestSuit])
	if err != nil {
		t.Fatal(err)
	}
	return levels
}

func TestDivineBondEmbeddedTables(t *testing.T) {
	suits, err := loadDivineBondNodes()
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[int]int)
	total := 0
	for _, nodes := range suits {
		counts[len(nodes)]++
		total += len(nodes)
		if len(nodes) == 41 {
			if _, exists := nodes[39]; exists {
				t.Fatal("41-node suit contains position 39")
			}
		}
	}
	if len(suits) != 127 || total != 5304 || counts[42] != 97 || counts[41] != 30 {
		t.Fatalf("unexpected configuration suits=%d total=%d layouts=%v", len(suits), total, counts)
	}
	nodes := suits[awakeTestSuit]
	for _, position := range []int{0, 5, 14, 23, 32, 39, 40, 41} {
		if nodes[position].maxLevel != 1 {
			t.Fatalf("position %d cap=%d", position, nodes[position].maxLevel)
		}
	}
	for index, position := range []int{1, 6, 15, 24, 33} {
		node := nodes[position]
		if node.maxLevel != 5 || node.costs[0].count != []uint64{5, 10, 15, 20, 30}[index] {
			t.Fatalf("position %d has unexpected base/cap: %+v", position, node)
		}
	}
}

func TestDivineBondCapturedRequests(t *testing.T) {
	for _, sample := range []struct {
		hex          string
		gold, stones uint64
		count        int
	}{
		{"0a021001", 1000, 0, 1},
		{"0a0210011001", 1000, 0, 1},
		{"0a04080310010a021001", 6000, 5, 2},
	} {
		t.Run(sample.hex, func(t *testing.T) {
			s := divineBondFixture(t, "")
			body, err := hex.DecodeString(sample.hex)
			if err != nil {
				t.Fatal(err)
			}
			result := divineBondPost(s, body)
			if result.Code != http.StatusOK {
				t.Fatalf("status=%d body=%q", result.Code, result.Body.String())
			}
			if invCount(t, s.loginBody, "gold") != 10000000-sample.gold || invCount(t, s.loginBody, "DivineBond_Unlock_0") != 10000-sample.stones {
				t.Fatal("unexpected captured-request payment")
			}
			if len(divineBondSaved(t, s)) != sample.count {
				t.Fatal("unexpected saved node count")
			}
			mods := deltaMods(t, result.Body.Bytes())
			if len(mods) != 2 || mods[3] == nil || mods[5] == nil || protoVarintField(result.Body.Bytes(), 4) != 101 || protoVarintField(result.Body.Bytes(), 5) != 1 {
				t.Fatalf("invalid delta modules=%v", deltaModuleNums(mods))
			}
			persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
			if err != nil || !bytes.Equal(persisted, s.loginBody) {
				t.Fatalf("persistence differs: %v", err)
			}
			for _, number := range []int{3, 5} {
				if !bytes.Equal(mods[number], loginModuleBlock(persisted, number)) {
					t.Fatalf("module %d differs", number)
				}
			}
			state := suitCustomOf(t, s.loginBody, awakeTestSuit)
			if suitCustomDataValue(state, "Rank") != "3" || suitCustomDataValue(state, "Skill0") != "1" {
				t.Fatal("unrelated custom data changed")
			}
			module := gachaBytes(mods[5], 5)
			if protoVarintField(module, 99) != 11 || protoVarintField(module, 9) != 7 || protoVarintField(gachaEntriesOf(module)[0].Data, 7) != 42 {
				t.Fatal("module or entry metadata lost")
			}
		})
	}
}

func TestDivineBondLevelsAndFullMap(t *testing.T) {
	t.Run("successive increments", func(t *testing.T) {
		s := divineBondFixture(t, `[{"Position":0,"Level":1}]`)
		body := divineBondRequest(map[int]int{3: 1}, false)
		for level := 1; level <= 5; level++ {
			result := divineBondPost(s, body)
			if result.Code != http.StatusOK {
				t.Fatalf("level %d status=%d %s", level, result.Code, result.Body.String())
			}
			if divineBondSaved(t, s)[3] != level || invCount(t, s.loginBody, "DivineBond_Unlock_0") != uint64(10000-5*level) {
				t.Fatal("incremental level or cost mismatch")
			}
		}
		before := append([]byte(nil), s.loginBody...)
		if divineBondPost(s, body).Code != http.StatusConflict || !bytes.Equal(before, s.loginBody) {
			t.Fatal("capped node accepted another increment")
		}
	})
	t.Run("current to target difference", func(t *testing.T) {
		s := divineBondFixture(t, `[{"Position":0,"Level":1},{"Position":3,"Level":2}]`)
		result := divineBondPost(s, divineBondRequest(map[int]int{3: 3}, false))
		if result.Code != http.StatusOK || divineBondSaved(t, s)[3] != 5 || invCount(t, s.loginBody, "gold") != 9985000 || invCount(t, s.loginBody, "DivineBond_Unlock_0") != 9985 {
			t.Fatalf("difference payment failed status=%d %s", result.Code, result.Body.String())
		}
	})
	t.Run("all layers and SP in reverse order", func(t *testing.T) {
		s := divineBondFixture(t, "[]")
		upgrades := make(map[int]int)
		for position, node := range s.divineBond[awakeTestSuit] {
			upgrades[position] = node.maxLevel
		}
		result := divineBondPost(s, divineBondRequest(upgrades, true))
		if result.Code != http.StatusOK {
			t.Fatalf("full map status=%d %s", result.Code, result.Body.String())
		}
		if len(divineBondSaved(t, s)) != 42 {
			t.Fatal("full map missing nodes")
		}
		for id, consumed := range map[string]uint64{"gold": 6795000, "DivineBond_Unlock_0": 100, "DivineBond_Unlock_1": 410, "DivineBond_Unlock_2": 615, "DivineBond_Unlock_3": 820, "DivineBond_Unlock_4": 900, "DivineBond_Unlock_SSP": 3, "DivineBond_Unlock_SP": 8} {
			initial := uint64(10000)
			if id == "gold" {
				initial = 10000000
			}
			if got := invCount(t, s.loginBody, id); got != initial-consumed {
				t.Errorf("%s=%d want %d", id, got, initial-consumed)
			}
		}
		var saved []divineBondLevel
		raw := suitCustomDataValue(suitCustomOf(t, s.loginBody, awakeTestSuit), "DivineBond")
		if err := json.Unmarshal([]byte(raw), &saved); err != nil {
			t.Fatal(err)
		}
		if !sort.SliceIsSorted(saved, func(i, j int) bool { return saved[i].Position < saved[j].Position }) {
			t.Fatal("saved nodes are unordered")
		}
	})
}

func TestDivineBondRejectedTransaction(t *testing.T) {
	duplicate := append(divineBondRequest(map[int]int{0: 1}, false), divineBondRequest(map[int]int{0: 1}, false)...)
	for _, sample := range []struct {
		name, raw   string
		body        []byte
		status      int
		remove      string
		diskFailure bool
	}{
		{name: "empty", status: 400},
		{name: "bad protobuf", body: []byte{0x0a, 0x7f}, status: 400},
		{name: "empty map entry", body: []byte{0x0a, 0}, status: 400},
		{name: "unknown field", body: []byte{0x18, 1}, status: 400},
		{name: "bad flag", body: []byte{0x10, 2}, status: 400},
		{name: "duplicate node", body: duplicate, status: 400},
		{name: "negative position", body: divineBondRequest(map[int]int{-1: 1}, false), status: 400},
		{name: "negative increment", body: divineBondRequest(map[int]int{0: -1}, false), status: 400},
		{name: "zero increment", body: divineBondRequest(map[int]int{0: 0}, false), status: 400},
		{name: "unknown node", body: divineBondRequest(map[int]int{42: 1}, false), status: 400},
		{name: "entrance cap", body: divineBondRequest(map[int]int{0: 2}, false), status: 409},
		{name: "ordinary cap", raw: `[{"Position":0,"Level":1}]`, body: divineBondRequest(map[int]int{1: 6}, false), status: 409},
		{name: "prerequisite", body: divineBondRequest(map[int]int{1: 1}, false), status: 409},
		{name: "layer total", raw: `[{"Position":0,"Level":1},{"Position":1,"Level":5},{"Position":2,"Level":5},{"Position":3,"Level":5},{"Position":4,"Level":4}]`, body: divineBondRequest(map[int]int{5: 1}, true), status: 409},
		{name: "missing stones", body: divineBondRequest(map[int]int{0: 1, 3: 1}, false), status: 409, remove: "DivineBond_Unlock_0"},
		{name: "missing gold", body: divineBondRequest(map[int]int{0: 1, 3: 1}, false), status: 409, remove: "gold"},
		{name: "invalid save", raw: "broken", body: divineBondRequest(map[int]int{0: 1}, false), status: 500},
		{name: "duplicate saved node", raw: `[{"Position":0,"Level":1},{"Position":0,"Level":1}]`, body: divineBondRequest(map[int]int{3: 1}, false), status: 500},
		{name: "failed disk write", body: divineBondRequest(map[int]int{0: 1, 3: 1}, false), status: 500, diskFailure: true},
		{name: "oversize", body: append(bytes.Repeat([]byte{0x10, 0}, 32768), 0x10, 0), status: 413},
	} {
		t.Run(sample.name, func(t *testing.T) {
			s := divineBondFixture(t, sample.raw)
			if sample.remove != "" {
				var err error
				s.loginBody, _, err = GiveItem(s.loginBody, sample.remove, "", -int64(invCount(t, s.loginBody, sample.remove)))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.writeLoginStateLocked(s.loginBody); err != nil {
					t.Fatal(err)
				}
			}
			statePath := filepath.Join(s.stateDir, "login.proto")
			before := append([]byte(nil), s.loginBody...)
			if sample.diskFailure {
				s.stateDir = statePath
			}
			result := divineBondPost(s, sample.body)
			if result.Code != sample.status {
				t.Fatalf("status=%d want %d body=%s", result.Code, sample.status, result.Body.String())
			}
			persisted, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(before, persisted) || !bytes.Equal(before, s.loginBody) || s.rev != 0 {
				t.Fatalf("rejection changed state/revision: %v", err)
			}
		})
	}
}

func TestDivineBondConcurrentIncrements(t *testing.T) {
	s := divineBondFixture(t, `[{"Position":0,"Level":1}]`)
	body := divineBondRequest(map[int]int{3: 1}, false)
	var workers sync.WaitGroup
	statuses := make(chan int, 8)
	for range 8 {
		workers.Go(func() { statuses <- divineBondPost(s, body).Code })
	}
	workers.Wait()
	close(statuses)
	counts := make(map[int]int)
	for status := range statuses {
		counts[status]++
	}
	if counts[http.StatusOK] != 5 || counts[http.StatusConflict] != 3 || divineBondSaved(t, s)[3] != 5 || invCount(t, s.loginBody, "gold") != 9975000 || invCount(t, s.loginBody, "DivineBond_Unlock_0") != 9975 {
		t.Fatalf("concurrent settlement mismatch %v", counts)
	}
}

func TestDivineBondLayerThresholdAndEmptyBalance(t *testing.T) {
	s := divineBondFixture(t, `[{"Position":0,"Level":1},{"Position":1,"Level":5},{"Position":2,"Level":5},{"Position":3,"Level":5},{"Position":4,"Level":5},{"Position":5,"Level":1},{"Position":6,"Level":5},{"Position":7,"Level":5},{"Position":8,"Level":5},{"Position":9,"Level":5}]`)
	result := divineBondPost(s, divineBondRequest(map[int]int{14: 1}, true))
	if result.Code != http.StatusOK || divineBondSaved(t, s)[14] != 1 {
		t.Fatalf("layer III entrance rejected after 20 total levels: %d %s", result.Code, result.Body.String())
	}
	for _, item := range []struct {
		id        string
		remaining uint64
	}{{"gold", 10000}, {"DivineBond_Unlock_1", 10}} {
		current := invCount(t, s.loginBody, item.id)
		var err error
		s.loginBody, _, err = GiveItem(s.loginBody, item.id, "", -int64(current-item.remaining))
		if err != nil {
			t.Fatal(err)
		}
	}
	result = divineBondPost(s, divineBondRequest(map[int]int{10: 1}, false))
	if result.Code != http.StatusOK || invCount(t, s.loginBody, "gold") != 0 || invCount(t, s.loginBody, "DivineBond_Unlock_1") != 0 || divineBondSaved(t, s)[10] != 1 {
		t.Fatalf("exact-balance payment failed: %d %s", result.Code, result.Body.String())
	}
}
