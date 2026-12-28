package offline

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// Joined from the client's BattleSuitDivineBond SETTINGS tables.
//
//go:embed tables/divinebond_*.csv
var divineBondTables embed.FS

type divineBondRequirement struct {
	positions  []int
	totalLevel int
}

type divineBondNode struct {
	maxLevel    int
	costs       []gachaCost
	requirement divineBondRequirement
}

type divineBondLevel struct {
	Position int `json:"Position"`
	Level    int `json:"Level"`
}

func loadDivineBondNodes() (map[string]map[int]divineBondNode, error) {
	read := func(name string) ([]map[string]string, error) {
		file, err := divineBondTables.Open("tables/divinebond_" + name + ".csv")
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return parseCSVMap(file)
	}
	costRows, err := read("costs")
	if err != nil {
		return nil, err
	}
	costGroups := make(map[string][]gachaCost)
	itemTypes := make(map[string]string)
	for _, row := range costRows {
		quantity, err := strconv.ParseUint(row["quantity"], 10, 63)
		id, kind, group := row["item_id"], row["item_type"], row["cost_id"]
		if err != nil || quantity == 0 || id == "" || kind == "" || group == "" {
			return nil, fmt.Errorf("invalid divine bond cost: %v", row)
		}
		if previous := itemTypes[id]; previous != "" && previous != kind {
			return nil, fmt.Errorf("inconsistent divine bond item type for %q", id)
		}
		for _, cost := range costGroups[group] {
			if cost.id == id {
				return nil, fmt.Errorf("duplicate divine bond cost %q/%q", group, id)
			}
		}
		itemTypes[id] = kind
		costGroups[group] = append(costGroups[group], gachaCost{id: id, kind: kind, count: quantity})
	}
	requireRows, err := read("requires")
	if err != nil {
		return nil, err
	}
	requirements := make(map[string]divineBondRequirement)
	for _, row := range requireRows {
		position, positionErr := strconv.ParseUint(row["position"], 10, 31)
		total, totalErr := strconv.ParseUint(row["total_level"], 10, 31)
		group := row["require_id"]
		if positionErr != nil || totalErr != nil || total == 0 || group == "" {
			return nil, fmt.Errorf("invalid divine bond requirement: %v", row)
		}
		requirement := requirements[group]
		if requirement.totalLevel != 0 && requirement.totalLevel != int(total) {
			return nil, fmt.Errorf("inconsistent divine bond requirement %q", group)
		}
		if slices.Contains(requirement.positions, int(position)) {
			return nil, fmt.Errorf("duplicate divine bond requirement %q/%d", group, position)
		}
		requirement.totalLevel = int(total)
		requirement.positions = append(requirement.positions, int(position))
		requirements[group] = requirement
	}
	nodeRows, err := read("nodes")
	if err != nil {
		return nil, err
	}
	suits := make(map[string]map[int]divineBondNode)
	for _, row := range nodeRows {
		position, positionErr := strconv.ParseUint(row["position"], 10, 31)
		maxLevel, levelErr := strconv.ParseUint(row["max_level"], 10, 31)
		suitID := row["suit_id"]
		if positionErr != nil || levelErr != nil || maxLevel == 0 || suitID == "" {
			return nil, fmt.Errorf("invalid divine bond node: %v", row)
		}
		costs := costGroups[row["cost_id"]]
		if len(costs) == 0 {
			return nil, fmt.Errorf("divine bond node references unknown cost %q", row["cost_id"])
		}
		requirement := requirements[row["require_id"]]
		if row["require_id"] != "" && requirement.totalLevel == 0 {
			return nil, fmt.Errorf("divine bond node references unknown requirement %q", row["require_id"])
		}
		if suits[suitID] == nil {
			suits[suitID] = make(map[int]divineBondNode)
		}
		if _, exists := suits[suitID][int(position)]; exists {
			return nil, fmt.Errorf("duplicate divine bond node %q/%d", suitID, position)
		}
		suits[suitID][int(position)] = divineBondNode{maxLevel: int(maxLevel), costs: costs, requirement: requirement}
	}
	if len(suits) == 0 {
		return nil, errors.New("divine bond nodes are empty")
	}
	for suitID, nodes := range suits {
		for position, node := range nodes {
			maximum := 0
			for _, required := range node.requirement.positions {
				parent, exists := nodes[required]
				if !exists || required == position {
					return nil, fmt.Errorf("invalid divine bond prerequisite %q/%d -> %d", suitID, position, required)
				}
				maximum += parent.maxLevel
			}
			if maximum < node.requirement.totalLevel {
				return nil, fmt.Errorf("unreachable divine bond prerequisite %q/%d", suitID, position)
			}
		}
	}
	return suits, nil
}

// The map carries increments. IsLayerUpgrade describes quick-upgrade intent,
// while every entry follows the same dependency and payment validation.
func parseDivineBondUpgradeRequest(body []byte) (map[int]int, error) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("invalid divine bond upgrade request: %w", err)
	}
	upgrades := make(map[int]int)
	seenLayerFlag := false
	for _, field := range fields {
		if field.Num == 2 && field.Wire == 0 && field.Var <= 1 && !seenLayerFlag {
			seenLayerFlag = true
			continue
		}
		if field.Num != 1 || field.Wire != 2 {
			return nil, errors.New("invalid divine bond upgrade field")
		}
		entry, err := pbwire.Decode(field.Data)
		if err != nil {
			return nil, fmt.Errorf("invalid divine bond map entry: %w", err)
		}
		values := [3]uint64{}
		seen := [3]bool{}
		for _, part := range entry {
			if part.Wire != 0 || (part.Num != 1 && part.Num != 2) || seen[part.Num] || part.Var > math.MaxInt32 {
				return nil, errors.New("invalid divine bond node or level increment")
			}
			seen[part.Num] = true
			values[part.Num] = part.Var
		}
		position, increment := int(values[1]), int(values[2])
		if increment == 0 {
			return nil, errors.New("divine bond level increment must be positive")
		}
		if _, exists := upgrades[position]; exists {
			return nil, errors.New("duplicate divine bond node")
		}
		upgrades[position] = increment
	}
	if len(upgrades) == 0 {
		return nil, errors.New("divine bond upgrade map is empty")
	}
	return upgrades, nil
}

func parseDivineBondLevels(raw string, nodes map[int]divineBondNode) (map[int]int, error) {
	levels := make(map[int]int)
	if raw == "" {
		return levels, nil
	}
	var saved []divineBondLevel
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return nil, fmt.Errorf("invalid DivineBond save: %w", err)
	}
	for _, level := range saved {
		node, exists := nodes[level.Position]
		if !exists || level.Level < 0 || level.Level > node.maxLevel {
			return nil, fmt.Errorf("invalid saved divine bond node %d level %d", level.Position, level.Level)
		}
		if _, duplicate := levels[level.Position]; duplicate {
			return nil, fmt.Errorf("duplicate saved divine bond node %d", level.Position)
		}
		levels[level.Position] = level.Level
	}
	return levels, nil
}

func (s *Server) commitBattleSuitDivineBondLocked(suitID string, body []byte) ([]byte, int, error) {
	if suitID == "" {
		return nil, http.StatusBadRequest, errors.New("empty battle suit id")
	}
	upgrades, err := parseDivineBondUpgradeRequest(body)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	suitIdx, _, module, err := loginModule(blocks, 5)
	if err != nil || suitIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("battle suit module missing")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entryIdx := -1
	var state []byte
	for index, entry := range entries {
		if entry.Num == 1 && entry.Wire == 2 && protoStringField(entry.Data, 1) == suitID {
			entryIdx = index
			state = gachaBytes(entry.Data, 2)
			break
		}
	}
	if entryIdx < 0 {
		return nil, http.StatusNotFound, fmt.Errorf("battle suit %q not owned", suitID)
	}
	nodes := s.divineBond[protoStringField(state, 2)]
	if len(nodes) == 0 {
		return nil, http.StatusServiceUnavailable, errors.New("divine bond configuration unavailable for battle suit")
	}
	levels, err := parseDivineBondLevels(suitCustomDataValue(state, "DivineBond"), nodes)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	costs := make(map[string]gachaCost)
	positions := make([]int, 0, len(upgrades))
	for position, increment := range upgrades {
		node, exists := nodes[position]
		if !exists {
			return nil, http.StatusBadRequest, fmt.Errorf("unknown divine bond node %d", position)
		}
		if increment > node.maxLevel-levels[position] {
			return nil, http.StatusConflict, fmt.Errorf("divine bond node %d exceeds level cap %d", position, node.maxLevel)
		}
		positions = append(positions, position)
		for _, base := range node.costs {
			total := costs[base.id]
			if base.count > math.MaxInt64/uint64(increment) || total.count > math.MaxInt64-base.count*uint64(increment) {
				return nil, http.StatusInternalServerError, errors.New("divine bond cost overflow")
			}
			costs[base.id] = gachaCost{id: base.id, kind: base.kind, count: total.count + base.count*uint64(increment)}
		}
	}
	sort.Ints(positions)
	// Validate reachability from the initial state and earlier applied entries.
	pending := len(upgrades)
	applied := make(map[int]bool, pending)
	for pending > 0 {
		progressed := false
		for _, position := range positions {
			if applied[position] {
				continue
			}
			requirement := nodes[position].requirement
			total := 0
			for _, parent := range requirement.positions {
				total += levels[parent]
			}
			if total < requirement.totalLevel {
				continue
			}
			levels[position] += upgrades[position]
			applied[position] = true
			pending--
			progressed = true
		}
		if !progressed {
			return nil, http.StatusConflict, errors.New("divine bond prerequisites not satisfied")
		}
	}
	inventory, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64)
	for _, item := range inventory {
		if _, needed := costs[item.ID]; !needed {
			continue
		}
		if _, duplicate := have[item.ID]; duplicate || item.Count > math.MaxInt64 || item.Type != costs[item.ID].kind {
			return nil, http.StatusInternalServerError, fmt.Errorf("invalid divine bond inventory item %q", item.ID)
		}
		have[item.ID] = item.Count
	}
	costIDs := make([]string, 0, len(costs))
	for id := range costs {
		costIDs = append(costIDs, id)
	}
	sort.Strings(costIDs)
	for _, id := range costIDs {
		if have[id] < costs[id].count {
			return nil, http.StatusConflict, fmt.Errorf("not enough %s (have %d, need %d)", id, have[id], costs[id].count)
		}
	}
	saved := make([]divineBondLevel, 0, len(levels))
	for position, level := range levels {
		saved = append(saved, divineBondLevel{Position: position, Level: level})
	}
	sort.Slice(saved, func(i, j int) bool { return saved[i].Position < saved[j].Position })
	encoded, err := json.Marshal(saved)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	newState, _, err := setSuitCustomData(state, map[string]string{"DivineBond": string(encoded)})
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	entryData, ok := pbwire.ReplaceBytes(entries[entryIdx].Data, 2, newState)
	if !ok {
		return nil, http.StatusInternalServerError, errors.New("divine bond instance update failed")
	}
	entries[entryIdx].Data = entryData
	newModule := encodeFields(entries)

	login := s.loginBody
	for _, id := range costIDs {
		cost := costs[id]
		login, _, err = GiveItem(login, cost.id, cost.kind, -int64(cost.count))
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	blocks, err = setLoginModule(blocks, suitIdx, 5, newModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if err := s.writeLoginStateLocked(rebuildBlk2(top, blocks)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var delta []byte
	delta = appendModuleDelta(delta, blocks, 3)
	delta = appendModuleDelta(delta, blocks, 5)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}
