package offline

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

//go:embed tables/artifact_exp.csv
var artifactExpCSV []byte

// artifactExpThresholds: rarity -> cumulative total exp indexed by level
// (index 0 unused; index 1 == 0). Table comes from the client's
// ArtifactExpToLevel settings dataset.
var artifactExpThresholds = func() map[uint64][]uint64 {
	rows, err := parseCSVMap(bytes.NewReader(artifactExpCSV))
	if err != nil || len(rows) != 105 {
		panic("invalid artifact experience table")
	}
	levels := map[uint64][]uint64{}
	for _, row := range rows {
		rarity, e1 := strconv.ParseUint(row["rarity"], 10, 32)
		lv, e2 := strconv.ParseUint(row["level"], 10, 32)
		total, e3 := strconv.ParseUint(row["total"], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || lv != uint64(len(levels[rarity])+1) || lv > 40 ||
			(lv == 1 && total != 0) || (lv > 1 && total <= levels[rarity][len(levels[rarity])-1]) {
			panic("invalid artifact threshold")
		}
		levels[rarity] = append(levels[rarity], total)
	}
	if len(levels) != 3 {
		panic("incomplete artifact experience table")
	}
	// levels[r][0] is the level 1 total (0); insert a dummy index 0 so
	// curve[level] is the cumulative threshold for that level.
	out := make(map[uint64][]uint64, len(levels))
	for rarity, curve := range levels {
		fixed := make([]uint64, len(curve)+1)
		copy(fixed[1:], curve)
		out[rarity] = fixed
	}
	return out
}()

// artifactExtraExp maps consumed artifact rarity to granted exp.
var artifactExtraExp = map[uint64]uint64{0: 150, 1: 700, 2: 2000}

// artifactExpItems maps dedicated artifact experience items (items.csv type
// ArtifactExp, param = granted exp) to their experience value.
var artifactExpItems = map[string]uint64{
	"exp_artifact_0": 5,
	"exp_artifact_1": 30,
	"exp_artifact_2": 300,
}

const artifactGoldPerExp uint64 = 2

type artifactPayment struct {
	id    string
	kind  string
	uid   string
	count uint64
}

func parseArtifactUpgradeRequest(body []byte) (uint64, uint64, []artifactPayment, error) {
	invalid := errors.New("invalid artifact upgrade request")
	fields, err := pbwire.Decode(body)
	if err != nil {
		return 0, 0, nil, invalid
	}
	var lv, exp uint64
	var hasLv, hasExp bool
	var payments []artifactPayment
	seenUID := map[string]bool{}
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 0 && !hasExp:
			exp, hasExp = f.Var, true
		case f.Num == 2 && f.Wire == 0 && !hasLv && f.Var > 0:
			lv, hasLv = f.Var, true
		case f.Num == 3 && f.Wire == 2:
			pf, derr := pbwire.Decode(f.Data)
			if derr != nil {
				return 0, 0, nil, invalid
			}
			var p artifactPayment
			var seen [5]bool
			for _, x := range pf {
				if x.Num < 1 || x.Num > 4 || seen[x.Num] {
					return 0, 0, nil, invalid
				}
				seen[x.Num] = true
				switch {
				case x.Num == 1 && x.Wire == 2:
					p.id = string(x.Data)
				case x.Num == 2 && x.Wire == 2:
					p.kind = string(x.Data)
				case x.Num == 3 && x.Wire == 0:
					p.count = x.Var
				case x.Num == 4 && x.Wire == 2:
					p.uid = string(x.Data)
				default:
					return 0, 0, nil, invalid
				}
			}
			if p.id == "" {
				return 0, 0, nil, invalid
			}
			switch p.kind {
			case "Artifact":
				if p.uid == "" || p.count != 1 || seenUID[p.uid] {
					return 0, 0, nil, invalid
				}
				seenUID[p.uid] = true
			case "ArtifactExp":
				if _, known := artifactExpItems[p.id]; !known || p.count == 0 || (p.uid != "" && p.uid != p.id) {
					return 0, 0, nil, invalid
				}
			default:
				return 0, 0, nil, invalid
			}
			payments = append(payments, p)
		default:
			return 0, 0, nil, invalid
		}
	}
	if !hasLv || len(payments) == 0 {
		return 0, 0, nil, invalid
	}
	return lv, exp, payments, nil
}

// upgradeArtifactLocked settles one artifact enhancement inside an itemGrant
// transaction. Artifacts are unique instances in module 7; consumed instances
// are removed and the target's Level/Exp custom fields are rewritten.
func (s *Server) upgradeArtifactLocked(tx *itemGrant, uid string, body []byte) (int, error) {
	srcLv, srcExp, payments, err := parseArtifactUpgradeRequest(body)
	if err != nil {
		return 400, err
	}
	module := gachaBytes(loginModuleBlock(tx.login, 7), 7)
	if len(module) == 0 {
		return http.StatusInternalServerError, errors.New("artifact module missing")
	}
	_, state, ok := lookupSuitEntry(module, uid)
	if !ok || protoStringField(state, 1) != uid {
		return http.StatusNotFound, errors.New("artifact not found")
	}
	rarity, err := suitProgressValue(state, "Rarity", 0)
	if err != nil {
		return http.StatusConflict, fmt.Errorf("invalid artifact rarity: %w", err)
	}
	curve, ok := artifactExpThresholds[rarity]
	if !ok || len(curve) < 3 {
		return http.StatusConflict, errors.New("unknown artifact rarity")
	}
	lv, err1 := suitProgressValue(state, "Level", 1)
	exp, err2 := suitProgressValue(state, "Exp", 0)
	if err1 != nil || err2 != nil || lv == 0 || lv != srcLv || exp != srcExp {
		return http.StatusConflict, errors.New("artifact changed")
	}
	// 升级等级上限由突破阶段决定（ArtifactBreakThroughInfo.MaxLevel），
	// 到上限后需先突破才能继续升级。
	stage, serr := suitProgressValue(state, "BreakThroughLevel", 0)
	if serr != nil {
		return http.StatusConflict, fmt.Errorf("invalid artifact breakthrough stage: %w", serr)
	}
	rules, rerr := artifactProgression()
	if rerr != nil {
		return http.StatusInternalServerError, rerr
	}
	caps, cok := rules.caps[rarity]
	if !cok || stage >= uint64(len(caps)) {
		return http.StatusConflict, errors.New("unknown artifact breakthrough stage")
	}
	maxLv := uint64(len(curve) - 1)
	if caps[stage].level < maxLv {
		maxLv = caps[stage].level
	}
	if lv >= maxLv || exp >= curve[lv+1]-curve[lv] {
		return http.StatusConflict, errors.New("artifact at maximum level")
	}

	materials := make(map[string]bool, len(payments))
	stackUse := make(map[string]uint64, len(payments))
	var gained uint64
	for _, p := range payments {
		if p.kind == "ArtifactExp" {
			perItem, known := artifactExpItems[p.id]
			if !known || p.count > math.MaxUint64/perItem || gained > math.MaxUint64-perItem*p.count {
				return http.StatusConflict, errors.New("artifact experience overflow")
			}
			gained += perItem * p.count
			if stackUse[p.id] > math.MaxUint64-p.count {
				return http.StatusConflict, errors.New("artifact experience overflow")
			}
			stackUse[p.id] += p.count
			continue
		}
		if p.uid == uid {
			return 400, errors.New("artifact cannot consume itself")
		}
		_, matState, found := lookupSuitEntry(module, p.uid)
		if !found {
			return http.StatusNotFound, errors.New("artifact material not found")
		}
		if protoStringField(matState, 4) != "Artifact" || protoStringField(matState, 2) != p.id {
			return http.StatusConflict, errors.New("artifact material mismatch")
		}
		matRarity, rerr := suitProgressValue(matState, "Rarity", 0)
		if rerr != nil {
			return http.StatusConflict, errors.New("invalid artifact material rarity")
		}
		extra, known := artifactExtraExp[matRarity]
		if !known {
			return http.StatusConflict, errors.New("unknown artifact material rarity")
		}
		if gained > math.MaxUint64-extra {
			return http.StatusConflict, errors.New("artifact experience overflow")
		}
		gained += extra
		materials[p.uid] = true
	}
	if gained == 0 {
		return 400, errors.New("artifact upgrade requires materials")
	}
	if gained > math.MaxUint64/artifactGoldPerExp {
		return http.StatusConflict, errors.New("artifact gold cost overflow")
	}
	goldCost := gained * artifactGoldPerExp
	if !tx.canSpend("gold", "Gold", goldCost) {
		return http.StatusConflict, errors.New("insufficient gold")
	}
	for id, n := range stackUse {
		if !tx.canSpend(id, "ArtifactExp", n) {
			return http.StatusConflict, errors.New("insufficient artifact exp items")
		}
	}

	total := curve[lv] + exp + gained
	if total > curve[maxLv] {
		total = curve[maxLv]
	}
	newLv := lv
	for newLv+1 <= maxLv && total >= curve[newLv+1] {
		newLv++
	}
	newExp := total - curve[newLv]
	updated, _, err := setSuitCustomData(state, map[string]string{
		"Level": strconv.FormatUint(newLv, 10),
		"Exp":   strconv.FormatUint(newExp, 10),
	})
	if err != nil {
		return http.StatusInternalServerError, err
	}
	fields, err := pbwire.Decode(module)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	out := make([]pbwire.Field, 0, len(fields))
	matchedTarget, removed := 0, 0
	for _, f := range fields {
		if f.Num == 1 && f.Wire == 2 {
			entryUID := protoStringField(f.Data, 1)
			if materials[entryUID] {
				removed++
				continue
			}
			if entryUID == uid {
				f.Data = gachaEntry(uid, updated)
				matchedTarget++
				out = append(out, f)
				continue
			}
		}
		out = append(out, f)
	}
	if matchedTarget != 1 || removed != len(materials) {
		return http.StatusConflict, errors.New("ambiguous artifact instance")
	}
	if err := tx.changeStack("gold", "Gold", -int64(goldCost)); err != nil {
		return http.StatusInternalServerError, err
	}
	for id, n := range stackUse {
		if err := tx.changeStack(id, "ArtifactExp", -int64(n)); err != nil {
			return http.StatusInternalServerError, err
		}
	}
	tx.modules[7] = encodeFields(out)
	return http.StatusOK, nil
}
