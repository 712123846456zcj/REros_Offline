package offline

import (
	"bytes"
	_ "embed"
	"errors"
	"math"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

//go:embed tables/equipment_upgrade.csv
var equipmentUpgradeCSV []byte

type equipmentGrade struct{ tier, rarity int }

// Index zero is unused: the client displays stored Level 1 as +0.
var equipmentThresholds = func() map[equipmentGrade][]uint64 {
	rows, err := parseCSVMap(bytes.NewReader(equipmentUpgradeCSV))
	if err != nil || len(rows) != 560 {
		panic("invalid equipment experience table")
	}
	levels := map[equipmentGrade][]uint64{}
	for _, row := range rows {
		tier, e1 := strconv.Atoi(row["tier"])
		rarity, e2 := strconv.Atoi(row["rarity"])
		lv, e3 := strconv.Atoi(row["level"])
		total, e4 := strconv.ParseUint(row["total"], 10, 31)
		grade := equipmentGrade{tier, rarity}
		if levels[grade] == nil {
			levels[grade] = []uint64{0}
		}
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || lv != len(levels[grade]) || lv > 16 || (lv == 1 && total != 0) || (lv > 1 && total <= levels[grade][lv-1]) {
			panic("invalid equipment threshold")
		}
		levels[grade] = append(levels[grade], total)
	}
	if len(levels) != 35 {
		panic("incomplete equipment experience table")
	}
	return levels
}()

var equipmentExpItems = map[string]uint64{"exp_equip_0": 500, "exp_equip_1": 1500, "exp_equip_2": 6000, "exp_equip_3": 10000}

// Do not silently skip an invalid payment or consume equipment instances.
func equipmentPayments(body []byte) (uint64, uint64, map[string]uint64, uint64, error) {
	invalid := errors.New("invalid equipment upgrade request")
	fields, err := pbwire.Decode(body)
	if err != nil {
		return 0, 0, nil, 0, invalid
	}
	var level, exp, total uint64
	var hasExp bool
	items := map[string]uint64{}
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 0 && !hasExp:
			exp, hasExp = f.Var, true
		case f.Num == 2 && f.Wire == 0 && f.Var > 0 && level == 0:
			level = f.Var
		case f.Num == 3 && f.Wire == 2:
			payment, err := pbwire.Decode(f.Data)
			if err != nil {
				return 0, 0, nil, 0, invalid
			}
			id, kind, count := parseGachaItem(f.Data)
			unit := equipmentExpItems[id]
			if kind != "EquipmentExp" || unit == 0 || count == 0 || count > (math.MaxInt32-total)/unit {
				return 0, 0, nil, 0, invalid
			}
			var seen [5]bool
			for _, p := range payment {
				if p.Num < 1 || p.Num > 4 || seen[p.Num] || (p.Num == 4 && (p.Wire != 2 || string(p.Data) != id)) {
					return 0, 0, nil, 0, invalid
				}
				seen[p.Num] = true
			}
			items[id] += count
			total += count * unit
		default:
			return 0, 0, nil, 0, invalid
		}
	}
	if level == 0 || total == 0 {
		return 0, 0, nil, 0, invalid
	}
	return level, exp, items, total, nil
}

func (s *Server) upgradeEquipmentLocked(tx *itemGrant, uid string, body []byte) (int, error) {
	srcLv, srcExp, items, gain, err := equipmentPayments(body)
	if err != nil {
		return 400, err
	}
	module := gachaBytes(loginModuleBlock(tx.login, 8), 8)
	_, state, ok := lookupSuitEntry(module, uid)
	if !ok || protoStringField(state, 1) != uid {
		return 404, errors.New("equipment not found")
	}
	row := s.equipment[protoStringField(state, 2)]
	if row == nil {
		return 409, errors.New("unknown equipment grade")
	}
	curve := equipmentThresholds[equipmentGrade{row.Tier, row.Rarity}]
	lv, e1 := suitProgressValue(state, "Level", 1)
	exp, e2 := suitProgressValue(state, "Exp", 0)
	if e1 != nil || e2 != nil || lv != srcLv || exp != srcExp || lv == 0 || lv+1 >= uint64(len(curve)) || exp >= curve[lv+1]-curve[lv] {
		return 409, errors.New("equipment changed or at maximum level")
	}
	if !tx.canSpend("gold", "Gold", gain) {
		return 409, errors.New("insufficient gold")
	}
	for id, n := range items {
		if !tx.canSpend(id, "EquipmentExp", n) {
			return 409, errors.New("insufficient equipment materials")
		}
	}
	total := min(curve[lv]+exp+gain, curve[len(curve)-1])
	for lv+1 < uint64(len(curve)) && total >= curve[lv+1] {
		lv++
	}
	updated, _, err := setSuitCustomData(state, map[string]string{"Level": strconv.FormatUint(lv, 10), "Exp": strconv.FormatUint(total-curve[lv], 10)})
	if err != nil {
		return 500, err
	}
	matches := 0
	next, changed := rewriteProjectionChildren(module, 1, func(entry []byte) ([]byte, bool) {
		if protoStringField(entry, 1) != uid {
			return entry, false
		}
		return rewriteProjectionChildren(entry, 2, func([]byte) ([]byte, bool) { matches++; return updated, true })
	})
	if !changed || matches != 1 {
		return 409, errors.New("ambiguous equipment instance")
	}
	for id, n := range items {
		if err := tx.changeStack(id, "EquipmentExp", -int64(n)); err != nil {
			return 500, err
		}
	}
	if err := tx.changeStack("gold", "Gold", -int64(gain)); err != nil {
		return 500, err
	}
	tx.modules[8] = next
	return 200, nil
}
