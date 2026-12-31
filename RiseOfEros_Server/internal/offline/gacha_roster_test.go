package offline

import (
	"bytes"
	"encoding/csv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

var playableSuitPrefixes = map[string]bool{
	"Amano": true, "Erin": true, "Fen": true, "Ines": true, "Kart": true,
	"Keleira": true, "Luf": true, "Lynn": true, "Miri": true, "Misa": true,
	"Rana": true, "Sera": true, "SFox": true,
}

func TestGachaRosterMatchesItemsTable(t *testing.T) {
	roster, err := loadGachaPlayableSuits()
	if err != nil {
		t.Fatal(err)
	}
	if len(roster) != 127 {
		t.Fatalf("roster size=%d, want 127", len(roster))
	}
	f, err := os.Open(filepath.Join("..", "..", "data", "tables", "items.csv"))
	if err != nil {
		t.Fatalf("open items.csv: %v", err)
	}
	defer f.Close()
	rd := csv.NewReader(f)
	rd.FieldsPerRecord = -1
	rows, err := rd.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := make(map[string]int)
	for i, h := range rows[0] {
		col[strings.TrimSpace(h)] = i
	}
	type itemInfo struct{ kind, rarity string }
	items := make(map[string]itemInfo, len(rows))
	for _, r := range rows[1:] {
		if len(r) <= col["rarity"] {
			continue
		}
		items[strings.TrimSpace(r[col["id"]])] = itemInfo{
			kind:   strings.TrimSpace(r[col["kind"]]),
			rarity: strings.TrimSpace(r[col["rarity"]]),
		}
	}
	seen := make(map[string]bool, len(roster))
	for _, s := range roster {
		if seen[s.id] {
			t.Fatalf("duplicate roster suit %s", s.id)
		}
		seen[s.id] = true
		it, ok := items[s.id]
		if !ok {
			t.Fatalf("roster suit %s not found in items.csv", s.id)
		}
		if it.kind != "suit" {
			t.Fatalf("roster item %s kind=%q, want suit", s.id, it.kind)
		}
		if strconv.Itoa(s.rarity) != it.rarity {
			t.Fatalf("roster suit %s rarity=%d, items.csv=%q", s.id, s.rarity, it.rarity)
		}
		parts := strings.Split(s.id, "_")
		if len(parts) < 3 || parts[0] != "suit" || !playableSuitPrefixes[parts[1]] {
			t.Fatalf("non-playable suit in roster: %s", s.id)
		}
	}
	playableCount := 0
	for id, it := range items {
		if it.kind != "suit" {
			continue
		}
		parts := strings.Split(id, "_")
		if len(parts) < 3 || !playableSuitPrefixes[parts[1]] {
			continue
		}
		playableCount++
		if !seen[id] {
			t.Fatalf("playable suit %s in items.csv missing from roster", id)
		}
	}
	if playableCount != len(roster) {
		t.Fatalf("items.csv playable suits=%d, roster=%d", playableCount, len(roster))
	}
}

func gachaModule6Entries(t *testing.T, login []byte) map[string][]byte {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, module, err := loginModule(blocks, 6)
	if err != nil {
		t.Fatal(err)
	}
	if idx < 0 {
		t.Fatal("login has no gacha module (#6)")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string][]byte)
	for _, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		out[protoStringField(e.Data, 1)] = gachaBytes(e.Data, 2)
	}
	return out
}

func poolWithoutDuration(t *testing.T, pool []byte) []byte {
	t.Helper()
	fs, err := pbwire.Decode(pool)
	if err != nil {
		t.Fatal(err)
	}
	kept := make([]pbwire.Field, 0, len(fs))
	for _, f := range fs {
		if f.Num == 2 && f.Wire == 2 {
			continue
		}
		kept = append(kept, f)
	}
	return encodeFields(kept)
}

// stripSelectSelections 去掉池 #15 的 #2 CurrentSelections，用于剥离默认预选归一化后比较原始字段。
func stripSelectSelections(t *testing.T, pool []byte) []byte {
	t.Helper()
	fs, err := pbwire.Decode(pool)
	if err != nil {
		t.Fatal(err)
	}
	for i := range fs {
		if fs[i].Num != 15 || fs[i].Wire != 2 {
			continue
		}
		sfs, serr := pbwire.Decode(fs[i].Data)
		if serr != nil {
			t.Fatal(serr)
		}
		kept := make([]pbwire.Field, 0, len(sfs))
		for _, sf := range sfs {
			if sf.Num == 2 && sf.Wire == 2 {
				continue
			}
			kept = append(kept, sf)
		}
		fs[i].Data = encodeFields(kept)
	}
	return encodeFields(fs)
}

func TestFullCharacterPoolsAddWholeRoster(t *testing.T) {
	s := gachaFixture(t)
	roster, err := loadGachaPlayableSuits()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	rawPools, err := parseGachaPools(raw)
	if err != nil {
		t.Fatalf("parse raw pools: %v", err)
	}
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		t.Fatalf("parse prepared pools: %v", err)
	}

	for id := range fullCharacterPoolIDs {
		oldPool, ok := rawPools[id]
		if !ok {
			t.Fatalf("raw pool %s missing", id)
		}
		p, ok := pools[id]
		if !ok {
			t.Fatalf("prepared pool %s missing", id)
		}
		suits := make(map[string]float64)
		var suitTotal, artifactTotal float64
		artifactCount := 0
		for _, r := range p.rewards {
			switch r.kind {
			case "BattleSuit":
				if _, dup := suits[r.id]; dup {
					t.Fatalf("pool %s duplicate BattleSuit %s", id, r.id)
				}
				if r.weight <= 0 {
					t.Fatalf("pool %s BattleSuit %s non-positive weight %g", id, r.id, r.weight)
				}
				suits[r.id] = r.weight
				suitTotal += r.weight
			case "Artifact":
				artifactCount++
				artifactTotal += r.weight
			}
		}
		for _, rs := range roster {
			if _, ok := suits[rs.id]; !ok {
				t.Fatalf("pool %s missing roster suit %s", id, rs.id)
			}
		}
		var oldSuitTotal, oldArtifactTotal float64
		oldArtifactCount := 0
		for _, r := range oldPool.rewards {
			switch r.kind {
			case "BattleSuit":
				oldSuitTotal += r.weight
			case "Artifact":
				oldArtifactCount++
				oldArtifactTotal += r.weight
			}
		}
		if diff := suitTotal - oldSuitTotal; diff > 1e-6 || diff < -1e-6 {
			t.Fatalf("pool %s suit weight total=%g, want %g", id, suitTotal, oldSuitTotal)
		}
		if artifactCount != oldArtifactCount || artifactTotal != oldArtifactTotal {
			t.Fatalf("pool %s artifact rows changed: count %d→%d total %g→%g", id, oldArtifactCount, artifactCount, oldArtifactTotal, artifactTotal)
		}
		if len(p.placeholders) != len(oldPool.placeholders) {
			t.Fatalf("pool %s placeholders=%d, want %d", id, len(p.placeholders), len(oldPool.placeholders))
		}
	}

	// 其它卡池（神器/配件）字节必须原样。
	rawEntries := gachaModule6Entries(t, raw)
	newEntries := gachaModule6Entries(t, s.loginBody)
	if len(rawEntries) != len(newEntries) {
		t.Fatalf("pool entry count=%d, want %d", len(newEntries), len(rawEntries))
	}
	for id, rawPool := range rawEntries {
		if fullCharacterPoolIDs[id] {
			if bytes.Equal(rawPool, newEntries[id]) {
				t.Fatalf("character pool %s was not expanded", id)
			}
			continue
		}
		// 开放时间统一改为常驻、带 #15 的池默认补 WISH 选择属于独立归一化，比较时剔除。
		rawNorm := stripSelectSelections(t, poolWithoutDuration(t, rawPool))
		newNorm := stripSelectSelections(t, poolWithoutDuration(t, newEntries[id]))
		if !bytes.Equal(rawNorm, newNorm) {
			t.Fatalf("non-character pool %s changed", id)
		}
	}

	// 补齐结果幂等：再跑一遍字节不变、changed=false。
	again, changed, err := applyFullCharacterPools(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	if changed || !bytes.Equal(again, s.loginBody) {
		t.Fatal("applyFullCharacterPools is not idempotent")
	}

	// 游客回退快照也带完整角色池。
	guestPools, err := parseGachaPools(s.guestLoginBody)
	if err != nil {
		t.Fatalf("parse guest pools: %v", err)
	}
	gp := guestPools["GachaResident"]
	if gp == nil {
		t.Fatal("guest resident pool missing")
	}
	guestSuits := make(map[string]bool)
	for _, r := range gp.rewards {
		if r.kind == "BattleSuit" {
			guestSuits[r.id] = true
		}
	}
	for _, rs := range roster {
		if !guestSuits[rs.id] {
			t.Fatalf("guest resident pool missing roster suit %s", rs.id)
		}
	}
}

func TestFullCharacterPoolsFromRawReplay(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if err != nil {
		t.Fatal(err)
	}
	out, changed, err := applyFullCharacterPools(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("raw replay should need pool expansion")
	}
	before, err := parseGachaPools(raw)
	if err != nil {
		t.Fatal(err)
	}
	after, err := parseGachaPools(out)
	if err != nil {
		t.Fatalf("expanded pools fail validation: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("pool count=%d, want %d", len(after), len(before))
	}
	roster, err := loadGachaPlayableSuits()
	if err != nil {
		t.Fatal(err)
	}
	for id := range fullCharacterPoolIDs {
		p := after[id]
		if p == nil {
			t.Fatalf("pool %s missing", id)
		}
		have := 0
		for _, r := range p.rewards {
			if r.kind == "BattleSuit" {
				have++
			}
		}
		for _, rs := range roster {
			found := false
			for _, r := range p.rewards {
				if r.kind == "BattleSuit" && r.id == rs.id {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("pool %s missing %s", id, rs.id)
			}
		}
		if have < len(roster) {
			t.Fatalf("pool %s BattleSuit rows=%d, want >= %d", id, have, len(roster))
		}
	}
}
