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

//go:embed tables/equipment_extra_exp.csv
var equipmentExtraExpCSV []byte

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

var equipmentExtraExp = func() map[equipmentGrade]uint64 {
	rows, err := parseCSVMap(bytes.NewReader(equipmentExtraExpCSV))
	if err != nil || len(rows) != 35 {
		panic("invalid equipment extra experience table")
	}
	out := make(map[equipmentGrade]uint64, len(rows))
	for _, row := range rows {
		tier, e1 := strconv.Atoi(row["tier"])
		rarity, e2 := strconv.Atoi(row["rarity"])
		extra, e3 := strconv.ParseUint(row["extra"], 10, 31)
		g := equipmentGrade{tier, rarity}
		if e1 != nil || e2 != nil || e3 != nil || tier < 1 || rarity < 0 || rarity > 4 || extra == 0 || out[g] != 0 {
			panic("invalid equipment extra experience row")
		}
		out[g] = extra
	}
	return out
}()

// Client EquipmentExpUpgradeRatio = EquipmentExpRatioDst / EquipmentExpRatioSrc = 6 / 10.
var equipmentExpUpgradeRatio = float32(6) / float32(10)

type equipmentFodder struct {
	id  string
	uid string
}

type equipmentUpgradePayment struct {
	level    uint64
	exp      uint64
	items    map[string]uint64
	fodder   []equipmentFodder
	stackExp uint64
}

// Parse the repeated Payment entries. The client always sends all four EquipmentExp
// slots, including zero-count placeholders, and may also send owned Equipment
// instances as fodder. Only the referenced stacks and fodder instances are spent.
func equipmentPayments(body []byte) (equipmentUpgradePayment, error) {
	invalid := errors.New("invalid equipment upgrade request")
	fields, err := pbwire.Decode(body)
	if err != nil {
		return equipmentUpgradePayment{}, invalid
	}
	var p equipmentUpgradePayment
	var hasExp bool
	p.items = map[string]uint64{}
	seenFodder := map[string]bool{}
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 0 && !hasExp:
			p.exp, hasExp = f.Var, true
		case f.Num == 2 && f.Wire == 0 && f.Var > 0 && p.level == 0:
			p.level = f.Var
		case f.Num == 3 && f.Wire == 2:
			payment, err := pbwire.Decode(f.Data)
			if err != nil {
				return equipmentUpgradePayment{}, invalid
			}
			var id, kind, uid string
			var count uint64
			var seen [5]bool
			for _, q := range payment {
				if q.Num < 1 || q.Num > 4 || seen[q.Num] {
					return equipmentUpgradePayment{}, invalid
				}
				seen[q.Num] = true
				switch q.Num {
				case 1:
					if q.Wire != 2 || len(q.Data) == 0 {
						return equipmentUpgradePayment{}, invalid
					}
					id = string(q.Data)
				case 2:
					if q.Wire != 2 || len(q.Data) == 0 {
						return equipmentUpgradePayment{}, invalid
					}
					kind = string(q.Data)
				case 3:
					if q.Wire != 0 {
						return equipmentUpgradePayment{}, invalid
					}
					count = q.Var
				case 4:
					if q.Wire != 2 {
						return equipmentUpgradePayment{}, invalid
					}
					uid = string(q.Data)
				}
			}
			switch kind {
			case "EquipmentExp":
				unit := equipmentExpItems[id]
				if unit == 0 || (uid != "" && uid != id) {
					return equipmentUpgradePayment{}, invalid
				}
				if count == 0 {
					continue
				}
				if p.stackExp > math.MaxInt32 || count > (math.MaxInt32-p.stackExp)/unit {
					return equipmentUpgradePayment{}, invalid
				}
				p.items[id] += count
				p.stackExp += count * unit
			case "Equipment":
				if id == "" || uid == "" || count != 1 || seenFodder[uid] {
					return equipmentUpgradePayment{}, invalid
				}
				seenFodder[uid] = true
				p.fodder = append(p.fodder, equipmentFodder{id: id, uid: uid})
			default:
				return equipmentUpgradePayment{}, invalid
			}
		default:
			return equipmentUpgradePayment{}, invalid
		}
	}
	if p.level == 0 || (p.stackExp == 0 && len(p.fodder) == 0) {
		return equipmentUpgradePayment{}, invalid
	}
	return p, nil
}

func (s *Server) upgradeEquipmentLocked(tx *itemGrant, uid string, body []byte) (int, error) {
	pay, err := equipmentPayments(body)
	if err != nil {
		return 400, err
	}
	module := gachaBytes(loginModuleBlock(tx.login, 8), 8)
	states := map[string][]byte{}
	counts := map[string]int{}
	for _, e := range gachaEntriesOf(module) {
		entryUID := protoStringField(e.Data, 1)
		if entryUID == "" {
			continue
		}
		counts[entryUID]++
		if counts[entryUID] == 1 {
			states[entryUID] = gachaBytes(e.Data, 2)
		}
	}
	if counts[uid] == 0 || states[uid] == nil {
		return 404, errors.New("equipment not found")
	}
	if counts[uid] != 1 {
		return 409, errors.New("ambiguous equipment instance")
	}
	state := states[uid]
	row := s.equipment[protoStringField(state, 2)]
	if row == nil {
		return 409, errors.New("unknown equipment grade")
	}
	curve := equipmentThresholds[equipmentGrade{row.Tier, row.Rarity}]
	if len(curve) == 0 {
		return 409, errors.New("unknown equipment grade")
	}
	lv, e1 := suitProgressValue(state, "Level", 1)
	exp, e2 := suitProgressValue(state, "Exp", 0)
	if e1 != nil || e2 != nil || lv != pay.level || exp != pay.exp || lv == 0 || lv+1 >= uint64(len(curve)) || exp >= curve[lv+1]-curve[lv] {
		return 409, errors.New("equipment changed or at maximum level")
	}

	gain := pay.stackExp
	remove := map[string]bool{uid: true}
	for _, fodder := range pay.fodder {
		if fodder.uid == uid {
			return 400, errors.New("invalid equipment upgrade request")
		}
		if counts[fodder.uid] == 0 || states[fodder.uid] == nil {
			return 409, errors.New("equipment fodder unavailable")
		}
		if counts[fodder.uid] != 1 {
			return 409, errors.New("ambiguous equipment fodder")
		}
		fstate := states[fodder.uid]
		if protoStringField(fstate, 2) != fodder.id {
			return 409, errors.New("equipment fodder changed")
		}
		frow := s.equipment[fodder.id]
		if frow == nil {
			return 409, errors.New("unknown equipment grade")
		}
		fcurve := equipmentThresholds[equipmentGrade{frow.Tier, frow.Rarity}]
		if len(fcurve) == 0 {
			return 409, errors.New("unknown equipment grade")
		}
		flv, fe1 := suitProgressValue(fstate, "Level", 1)
		fexp, fe2 := suitProgressValue(fstate, "Exp", 0)
		if fe1 != nil || fe2 != nil || flv == 0 || flv >= uint64(len(fcurve)) || (flv+1 < uint64(len(fcurve)) && fexp >= fcurve[flv+1]-fcurve[flv]) || fexp > math.MaxInt32 || fcurve[flv] > math.MaxInt32-fexp {
			return 409, errors.New("invalid equipment fodder state")
		}
		extra, ok := equipmentExtraExp[equipmentGrade{frow.Tier, frow.Rarity}]
		if !ok {
			return 409, errors.New("unknown equipment grade")
		}
		totalExp := fcurve[flv] + fexp
		// Match the client: int32 -> float32, multiply by float32(6/10), then ceil.
		fodderExp := uint64(math.Ceil(float64(float32(totalExp)*equipmentExpUpgradeRatio))) + extra
		if fodderExp > math.MaxInt32 || gain > math.MaxInt32-fodderExp {
			return 400, errors.New("invalid equipment upgrade request")
		}
		gain += fodderExp
		remove[fodder.uid] = true
	}

	if !tx.canSpend("gold", "Gold", gain) {
		return 409, errors.New("insufficient gold")
	}
	for id, n := range pay.items {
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
	fields, err := pbwire.Decode(module)
	if err != nil {
		return 500, err
	}
	var next []byte
	matches, removed := 0, 0
	for _, f := range fields {
		if f.Num == 1 && f.Wire == 2 {
			entryUID := protoStringField(f.Data, 1)
			if entryUID == uid {
				entry, ok := rewriteProjectionChildren(f.Data, 2, func([]byte) ([]byte, bool) {
					matches++
					return updated, true
				})
				if ok {
					next = pbwire.AppendBytes(next, 1, entry)
				}
				continue
			}
			if remove[entryUID] {
				removed++
				continue
			}
		}
		next = appendField(next, f)
	}
	if matches != 1 || removed != len(pay.fodder) {
		return 409, errors.New("ambiguous equipment instance")
	}
	for id, n := range pay.items {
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
