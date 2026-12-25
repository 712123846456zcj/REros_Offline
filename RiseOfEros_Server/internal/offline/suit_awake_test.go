package offline

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	awakeTestSuit       = "suit_Lynn_8"
	awakeTestPath       = "/player/battle_suit/" + awakeTestSuit + "/awake"
	awakeTestSuitEnergy = "energy_suit_Lynn_8"
	awakeTestCharEnergy = "energy_character_Lynn"
)

func awakeFixture(t *testing.T, rank int, suit, char, gold uint64) *Server {
	t.Helper()
	state := pbwire.AppendBytes(nil, 2, []byte(awakeTestSuit))
	for _, v := range [][2]string{{"Rank", strconv.Itoa(rank)}, {"Rarity", "2"}, {"Level", "23"}, {"Skill0", "1"}} {
		state = pbwire.AppendBytes(state, 5, gachaEntry(v[0], []byte(v[1])))
	}
	entry := gachaEntry(awakeTestSuit, state)
	entry = pbwire.AppendUvarint(entry, 7, 42) // 改 Rank 不丢掉实例包装的其它字段。
	module := pbwire.AppendBytes(nil, 1, entry)
	module = pbwire.AppendUvarint(module, 9, 7)
	inv := pbwire.AppendBytes(nil, 1, gachaEntry("gem", itemMsg("gem", "Gem", 1)))
	for _, item := range []gachaCost{{awakeTestSuitEnergy, suitEnergyKind, suit}, {awakeTestCharEnergy, suitEnergyKind, char}, {"gold", "Gold", gold}} {
		if item.count > 0 {
			inv = pbwire.AppendBytes(inv, 1, gachaEntry(item.id, itemMsg(item.id, item.kind, item.count)))
		}
	}
	blocks := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 3, inv))
	blocks = pbwire.AppendBytes(blocks, 2, pbwire.AppendBytes(nil, 5, module))
	return &Server{stateDir: t.TempDir(), loginBody: pbwire.AppendBytes(nil, 2, blocks), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestBattleSuitAwakeRoute(t *testing.T) {
	s := awakeFixture(t, 0, 270, 7, 9192885)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, awakeTestPath, nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-protobuf" {
		t.Fatalf("awake status=%d body=%q", w.Code, w.Body.String())
	}
	mods := deltaMods(t, w.Body.Bytes())
	if len(mods) != 2 || mods[3] == nil || mods[5] == nil || protoVarintField(w.Body.Bytes(), 4) != 101 || protoVarintField(w.Body.Bytes(), 5) != 1 {
		t.Fatalf("unexpected awake delta: modules=%v", deltaModuleNums(mods))
	}
	if len(gachaBytes(w.Body.Bytes(), 1)) != 0 {
		t.Fatal("awake sent an unexpected gain event")
	}
	persisted, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(persisted, s.loginBody) {
		t.Fatalf("awake snapshot not persisted: %v", err)
	}
	for _, n := range []int{3, 5} {
		if !bytes.Equal(mods[n], loginModuleBlock(persisted, n)) {
			t.Fatalf("response module %d differs from saved state", n)
		}
	}
	state := suitCustomOf(t, persisted, awakeTestSuit)
	for k, want := range map[string]string{"Rank": "1", "Rarity": "2", "Level": "23", "Skill0": "1"} {
		if got := suitCustomDataValue(state, k); got != want {
			t.Errorf("saved %s = %q, want %q", k, got, want)
		}
	}
	if protoVarintField(gachaBytes(mods[5], 5), 9) != 7 || protoVarintField(gachaBytes(gachaBytes(mods[5], 5), 1), 7) != 42 {
		t.Fatal("awake dropped unrelated fields")
	}
	for id, want := range map[string]uint64{awakeTestSuitEnergy: 170, awakeTestCharEnergy: 7, "gold": 9187885} {
		if got := invCount(t, persisted, id); got != want {
			t.Errorf("saved count %s = %d, want %d", id, got, want)
		}
	}
}

func TestBattleSuitAwakeCostsAndLimits(t *testing.T) {
	for _, tt := range []struct {
		name               string
		rank               int
		suit, char, gold   uint64
		wantSuit, wantChar uint64
		wantStatus         int
		body               []byte
		missing            bool
	}{
		{name: "mixed", rank: 4, suit: 70, char: 35, gold: 5000, wantChar: 5, body: []byte{8, 4}, wantStatus: 200},
		{name: "character only", rank: 0, char: 100, gold: 5000, body: []byte{8, 0}, wantStatus: 200},
		{name: "final rank leaves remainder", rank: 5, suit: 170, char: 8, gold: 5000, wantSuit: 70, wantChar: 8, body: []byte{8, 5}, wantStatus: 200},
		{name: "already max", rank: 6, suit: 170, char: 101, gold: 20000, body: []byte{8, 6}, wantStatus: 409},
		{name: "not enough inscription", suit: 80, char: 19, gold: 5000, wantStatus: 409},
		{name: "not enough gold", suit: 100, gold: 4999, wantStatus: 409},
		{name: "client ahead", suit: 100, gold: 5000, body: []byte{8, 1}, wantStatus: 409},
		{name: "old default rank", rank: 1, suit: 100, gold: 5000, wantStatus: 409},
		{name: "out of range", suit: 100, gold: 5000, body: []byte{8, 7}, wantStatus: 400},
		{name: "repeated rank", suit: 100, gold: 5000, body: []byte{8, 0, 8, 0}, wantStatus: 400},
		{name: "invalid wire", suit: 100, gold: 5000, body: []byte{10, 1, 0}, wantStatus: 400},
		{name: "truncated wire", suit: 100, gold: 5000, body: []byte{8}, wantStatus: 400},
		{name: "not owned", suit: 100, gold: 5000, missing: true, wantStatus: 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := awakeFixture(t, tt.rank, tt.suit, tt.char, tt.gold)
			before := bytes.Clone(s.loginBody)
			uid := awakeTestSuit
			if tt.missing {
				uid = "suit_missing"
			}
			delta, code, err := s.commitBattleSuitAwakeLocked(uid, tt.body)
			if code != tt.wantStatus || (err == nil) != (tt.wantStatus == http.StatusOK) {
				t.Fatalf("status=%d error=%v, want status=%d", code, err, tt.wantStatus)
			}
			if err != nil {
				if len(delta) != 0 || !bytes.Equal(before, s.loginBody) || s.rev != 0 {
					t.Fatal("rejected awake modified state or revision")
				}
				if _, err := os.Stat(filepath.Join(s.stateDir, "login.proto")); !os.IsNotExist(err) {
					t.Fatalf("rejected awake wrote a snapshot: %v", err)
				}
				return
			}
			if rank := suitCustomDataValue(suitCustomOf(t, s.loginBody, uid), "Rank"); rank != strconv.Itoa(tt.rank+1) {
				t.Fatalf("Rank=%s, want %d", rank, tt.rank+1)
			}
			for id, want := range map[string]uint64{awakeTestSuitEnergy: tt.wantSuit, awakeTestCharEnergy: tt.wantChar, "gold": 0} {
				if got := invCount(t, s.loginBody, id); got != want {
					t.Errorf("count %s = %d, want %d", id, got, want)
				}
			}
		})
	}
}

func TestBattleSuitAwakeConsecutiveRequests(t *testing.T) {
	s := awakeFixture(t, 0, 400, 0, 20000)
	for _, step := range []struct {
		body       []byte
		wantRank   uint64
		wantStatus int
	}{
		{nil, 1, http.StatusOK},
		{[]byte{8, 1}, 2, http.StatusOK},       // 真实 1→2 请求。
		{[]byte{8, 1}, 2, http.StatusConflict}, // 资源仍足够，但旧 Rank 不能重复扣。
		{[]byte{8, 2}, 3, http.StatusOK},
	} {
		oldRev := s.rev
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, awakeTestPath, bytes.NewReader(step.body)))
		if w.Code != step.wantStatus {
			t.Fatalf("request %x: status=%d, want %d (%s)", step.body, w.Code, step.wantStatus, w.Body.String())
		}
		if step.wantStatus != http.StatusOK && s.rev != oldRev {
			t.Fatal("stale request advanced revision")
		}
		if got := suitCustomDataValue(suitCustomOf(t, s.loginBody, awakeTestSuit), "Rank"); got != strconv.FormatUint(step.wantRank, 10) {
			t.Fatalf("request %x: rank=%q, want %d", step.body, got, step.wantRank)
		}
		for id, want := range map[string]uint64{awakeTestSuitEnergy: 400 - 100*step.wantRank, "gold": 20000 - 5000*step.wantRank} {
			if got := invCount(t, s.loginBody, id); got != want {
				t.Errorf("request %x: %s=%d, want %d", step.body, id, got, want)
			}
		}
	}
}
