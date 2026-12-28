package offline

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// Derived from the client's BattleSuitBreakThroughInfo/Consumes and BattleSuitEvolveConsumes.
//
//go:embed tables/suit_breakthrough_*.csv tables/suit_evolve_costs.csv
var suitProgressionCSV embed.FS

const (
	suitRaritySSR = 2
	suitRarityUR  = 3
)

type suitProgressionKey struct {
	id    string
	stage uint64
}

type suitBreakCap struct {
	level    uint64
	canBreak bool
}

type suitProgressionRules struct {
	caps   []suitBreakCap
	breaks map[suitProgressionKey][]gachaCost
	evolve map[suitProgressionKey][]gachaCost
}

var suitProgression = sync.OnceValues(loadSuitProgression)

func loadSuitProgression() (suitProgressionRules, error) {
	read := func(name string) ([]map[string]string, error) {
		f, err := suitProgressionCSV.Open("tables/" + name + ".csv")
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return parseCSVMap(f)
	}
	var out suitProgressionRules
	rows, err := read("suit_breakthrough_caps")
	if err != nil {
		return out, err
	}
	if len(rows) < 2 {
		return out, errors.New("battle suit breakthrough caps incomplete")
	}
	for i, row := range rows {
		stage, se := strconv.Atoi(row["stage"])
		level, le := strconv.ParseUint(row["max_level"], 10, 32)
		canBreak, be := strconv.ParseBool(row["can_break"])
		if se != nil || le != nil || be != nil || stage != i || canBreak != (i+1 < len(rows)) || level == 0 || (i > 0 && out.caps[i-1].level >= level) {
			return out, fmt.Errorf("invalid battle suit breakthrough cap: %v", row)
		}
		out.caps = append(out.caps, suitBreakCap{level: level, canBreak: canBreak})
	}
	loadCosts := func(name, kind string, stages int) (map[suitProgressionKey][]gachaCost, error) {
		rows, err := read(name)
		if err != nil {
			return nil, err
		}
		costs := make(map[suitProgressionKey][]gachaCost)
		for _, row := range rows {
			stage, se := strconv.ParseUint(row["stage"], 10, 32)
			qty, qe := strconv.ParseUint(row["quantity"], 10, 63)
			suit, id, itemKind := row["suit_id"], row["item_id"], row["item_type"]
			if se != nil || qe != nil || stage >= uint64(stages) || qty == 0 || suit == "" || id == "" || (id == "gold" && itemKind != "Gold") || (id != "gold" && itemKind != kind) {
				return nil, fmt.Errorf("invalid battle suit progression cost: %v", row)
			}
			key := suitProgressionKey{suit, stage}
			for _, prev := range costs[key] {
				if prev.id == id {
					return nil, fmt.Errorf("duplicate %s cost %s for %v", name, id, key)
				}
			}
			costs[key] = append(costs[key], gachaCost{id: id, kind: itemKind, count: qty})
		}
		if len(costs) == 0 {
			return nil, fmt.Errorf("empty progression cost table %s", name)
		}
		for key, group := range costs {
			gold := false
			for _, cost := range group {
				gold = gold || cost.id == "gold"
			}
			if !gold || len(group) < 2 {
				return nil, fmt.Errorf("incomplete %s costs for %v", name, key)
			}
		}
		return costs, nil
	}
	out.breaks, err = loadCosts("suit_breakthrough_costs", "BattleSuitBreakThrough", len(out.caps)-1)
	if err != nil {
		return out, err
	}
	out.evolve, err = loadCosts("suit_evolve_costs", "BattleSuitEvolve", suitRarityUR)
	return out, err
}

func suitProgressValue(state []byte, key string, fallback uint64) (uint64, error) {
	raw := suitCustomDataValue(state, key)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid battle suit %s: %w", key, err)
	}
	return v, nil
}

func (rules suitProgressionRules) currentBreakCap(state []byte) (uint64, suitBreakCap, error) {
	stage, err := suitProgressValue(state, "BreakThroughLevel", 0)
	if err != nil || stage >= uint64(len(rules.caps)) {
		return 0, suitBreakCap{}, errors.New("invalid battle suit breakthrough stage")
	}
	return stage, rules.caps[stage], nil
}

func parseSuitBreakSource(body []byte) (uint64, error) {
	if len(body) == 0 {
		return 0, nil
	}
	fs, err := pbwire.Decode(body)
	if err != nil || len(fs) != 1 || fs[0].Num != 1 || fs[0].Wire != 0 || fs[0].Var > 1<<31-1 {
		return 0, errors.New("battle suit breakthrough requires a valid source stage")
	}
	return fs[0].Var, nil
}

// commitBattleSuitProgressionLocked settles one breakthrough or evolution without trusting request prices.
func (s *Server) commitBattleSuitProgressionLocked(suitID, action string, body []byte) ([]byte, int, error) {
	var src uint64
	var err error
	switch action {
	case "break_through":
		src, err = parseSuitBreakSource(body)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
	case "evolve":
		if len(body) != 0 {
			return nil, http.StatusBadRequest, errors.New("battle suit evolve requires an empty request")
		}
	default:
		return nil, http.StatusBadRequest, errors.New("invalid battle suit progression action")
	}
	if suitID == "" {
		return nil, http.StatusBadRequest, errors.New("battle suit id required")
	}
	rules, err := suitProgression()
	if err != nil {
		return nil, http.StatusServiceUnavailable, err
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	i, _, module, err := loginModule(blocks, 5)
	if err != nil || i < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing or invalid")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	idx := -1
	var state []byte
	for j, e := range entries {
		if e.Num == 1 && e.Wire == 2 && protoStringField(e.Data, 1) == suitID {
			idx, state = j, gachaBytes(e.Data, 2)
			break
		}
	}
	if idx < 0 {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	id := protoStringField(state, 2)
	if id == "" {
		return nil, http.StatusInternalServerError, errors.New("battle suit instance id missing")
	}
	var key string
	var current uint64
	var costs []gachaCost
	if action == "break_through" {
		stage, cap, err := rules.currentBreakCap(state)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if !cap.canBreak || src != stage {
			return nil, http.StatusConflict, errors.New("battle suit breakthrough stage changed or already maxed")
		}
		level, err := suitProgressValue(state, "Level", 1)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if level < cap.level {
			return nil, http.StatusConflict, fmt.Errorf("battle suit must reach level %d before breakthrough", cap.level)
		}
		key, current, costs = "BreakThroughLevel", stage, rules.breaks[suitProgressionKey{id, stage}]
	} else {
		current, err = suitProgressValue(state, "Rarity", suitRarityUR+1)
		if err != nil || current > suitRarityUR {
			return nil, http.StatusInternalServerError, errors.New("invalid battle suit rarity")
		}
		if current == suitRarityUR {
			return nil, http.StatusConflict, errors.New("battle suit is already UR")
		}
		rank, err := suitProgressValue(state, "Rank", 0)
		if err != nil || rank > suitMaxAwakenRank {
			return nil, http.StatusInternalServerError, errors.New("invalid battle suit rank")
		}
		if current == suitRaritySSR && rank < suitMaxAwakenRank {
			return nil, http.StatusConflict, errors.New("SSR battle suit must reach six stars before evolving to UR")
		}
		key, costs = "Rarity", rules.evolve[suitProgressionKey{id, current}]
	}
	if len(costs) == 0 {
		return nil, http.StatusServiceUnavailable, fmt.Errorf("no %s cost for battle suit %q stage %d", action, id, current)
	}
	inventory, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]InvItem, len(inventory))
	for _, it := range inventory {
		have[it.ID] = it
	}
	for _, cost := range costs {
		it := have[cost.id]
		if it.Count < cost.count {
			return nil, http.StatusConflict, fmt.Errorf("not enough %s (have %d, need %d)", cost.id, it.Count, cost.count)
		}
		if it.Type != cost.kind {
			return nil, http.StatusConflict, fmt.Errorf("unexpected inventory type for %s", cost.id)
		}
	}
	updated, _, err := setSuitCustomData(state, map[string]string{key: strconv.FormatUint(current+1, 10)})
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entry, ok := pbwire.ReplaceBytes(entries[idx].Data, 2, updated)
	if !ok {
		return nil, http.StatusInternalServerError, errors.New("battle suit instance update failed")
	}
	entries[idx].Data = entry
	login := s.loginBody
	for _, cost := range costs {
		login, _, err = GiveItem(login, cost.id, cost.kind, -int64(cost.count))
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	i, _, _, err = loginModule(blocks, 5)
	if err != nil || i < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing after inventory update")
	}
	blocks, err = setLoginModule(blocks, i, 5, encodeFields(entries))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	login = rebuildBlk2(top, blocks)
	poolChanged := false
	if next, refreshErr := syncAllPoolBalances(login); refreshErr == nil {
		poolChanged = !bytes.Equal(login, next)
		login = next
	}
	if next, refreshErr := s.refreshGachaAffordable(login); refreshErr == nil {
		poolChanged = poolChanged || !bytes.Equal(login, next)
		login = next
	}
	_, blocks, err = splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	if err := s.writeLoginStateLocked(login); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	delta := pbwire.AppendBytes(nil, 2, blocks[invIdx].Data)
	delta = appendModuleDelta(delta, blocks, 5)
	if poolChanged {
		delta = appendModuleDelta(delta, blocks, 6)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}
