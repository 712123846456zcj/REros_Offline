package offline

import (
	"embed"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// Derived from the client's ArtifactBreakThroughInfo / ArtifactBreakThroughConsumes
// settings datasets (see docs/05-协议规格.md 第 8 项).
//
//go:embed tables/artifact_breakthrough_caps.csv tables/artifact_breakthrough_costs.csv
var artifactBreakthroughCSV embed.FS

type artifactBreakCap struct {
	stage    uint64
	level    uint64
	canBreak bool
}

type artifactCostKey struct {
	rarity uint64
	stage  uint64
}

type artifactProgressionRules struct {
	caps  map[uint64][]artifactBreakCap
	costs map[artifactCostKey][]gachaCost
}

var artifactProgression = sync.OnceValues(loadArtifactProgression)

func loadArtifactProgression() (artifactProgressionRules, error) {
	read := func(name string) ([]map[string]string, error) {
		f, err := artifactBreakthroughCSV.Open("tables/" + name + ".csv")
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return parseCSVMap(f)
	}
	var out artifactProgressionRules
	rows, err := read("artifact_breakthrough_caps")
	if err != nil {
		return out, err
	}
	out.caps = make(map[uint64][]artifactBreakCap)
	expectStage := make(map[uint64]uint64)
	for _, row := range rows {
		rarity, re := strconv.ParseUint(row["rarity"], 10, 32)
		stage, se := strconv.ParseUint(row["stage"], 10, 32)
		level, le := strconv.ParseUint(row["max_level"], 10, 32)
		canBreak, be := strconv.ParseBool(row["can_break"])
		if re != nil || se != nil || le != nil || be != nil || rarity > 2 || level == 0 || stage != expectStage[rarity] {
			return out, fmt.Errorf("invalid artifact breakthrough cap: %v", row)
		}
		if prev := out.caps[rarity]; len(prev) > 0 && prev[len(prev)-1].level >= level {
			return out, fmt.Errorf("invalid artifact breakthrough cap order: %v", row)
		}
		out.caps[rarity] = append(out.caps[rarity], artifactBreakCap{stage: stage, level: level, canBreak: canBreak})
		expectStage[rarity] = stage + 1
	}
	if len(out.caps) != 3 {
		return out, errors.New("incomplete artifact breakthrough caps")
	}
	for rarity, caps := range out.caps {
		if len(caps) < 2 || caps[len(caps)-1].canBreak {
			return out, fmt.Errorf("artifact rarity %d has no terminal cap", rarity)
		}
		for i, c := range caps {
			if c.canBreak != (i+1 < len(caps)) {
				return out, fmt.Errorf("artifact rarity %d cap %d has invalid can_break", rarity, i)
			}
		}
	}

	costRows, err := read("artifact_breakthrough_costs")
	if err != nil {
		return out, err
	}
	out.costs = make(map[artifactCostKey][]gachaCost)
	for _, row := range costRows {
		rarity, re := strconv.ParseUint(row["rarity"], 10, 32)
		stage, se := strconv.ParseUint(row["stage"], 10, 32)
		qty, qe := strconv.ParseUint(row["quantity"], 10, 63)
		kind, id := row["item_type"], row["item_id"]
		if re != nil || se != nil || qe != nil || qty == 0 || id == "" {
			return out, fmt.Errorf("invalid artifact breakthrough cost: %v", row)
		}
		caps, ok := out.caps[rarity]
		if !ok || stage >= uint64(len(caps)) || !caps[stage].canBreak {
			return out, fmt.Errorf("artifact breakthrough cost without breakable cap: %v", row)
		}
		wantID := "artifact_transcend_" + strconv.FormatUint(rarity, 10)
		if (kind == "Gold") != (id == "gold") || (kind == "ArtifactBreakThroughItem") != (id == wantID) {
			return out, fmt.Errorf("invalid artifact breakthrough cost item: %v", row)
		}
		key := artifactCostKey{rarity, stage}
		for _, prev := range out.costs[key] {
			if prev.id == id {
				return out, fmt.Errorf("duplicate artifact breakthrough cost %s for %v", id, key)
			}
		}
		out.costs[key] = append(out.costs[key], gachaCost{id: id, kind: kind, count: qty})
	}
	if len(out.costs) != 15 {
		return out, fmt.Errorf("incomplete artifact breakthrough costs: %d", len(out.costs))
	}
	for key, costs := range out.costs {
		gold, trans := false, false
		for _, c := range costs {
			gold = gold || c.kind == "Gold"
			trans = trans || c.kind == "ArtifactBreakThroughItem"
		}
		if !gold || !trans {
			return out, fmt.Errorf("incomplete artifact breakthrough costs for %v", key)
		}
	}
	return out, nil
}

// parseArtifactBreakThroughRequest decodes BreakThroughRequest:
//
//	#1 Src (int32, current breakthrough stage; omitted == 0)
//	#3 repeated Payments (ItemRequest { #1 id; #2 kind; #3 count; #4 uid })
func parseArtifactBreakThroughRequest(body []byte) (uint64, []artifactPayment, error) {
	invalid := errors.New("invalid artifact breakthrough request")
	fields, err := pbwire.Decode(body)
	if err != nil {
		return 0, nil, invalid
	}
	var src uint64
	var hasSrc bool
	var payments []artifactPayment
	seenUID := map[string]bool{}
	for _, f := range fields {
		switch {
		case f.Num == 1 && f.Wire == 0 && !hasSrc:
			if f.Var > math.MaxInt32 {
				return 0, nil, invalid
			}
			src, hasSrc = f.Var, true
		case f.Num == 3 && f.Wire == 2:
			pf, derr := pbwire.Decode(f.Data)
			if derr != nil {
				return 0, nil, invalid
			}
			var p artifactPayment
			var seen [5]bool
			for _, x := range pf {
				if x.Num < 1 || x.Num > 4 || seen[x.Num] {
					return 0, nil, invalid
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
					return 0, nil, invalid
				}
			}
			switch p.kind {
			case "Artifact":
				if p.id == "" || p.uid == "" || p.count != 1 || seenUID[p.uid] {
					return 0, nil, invalid
				}
				seenUID[p.uid] = true
			case "ArtifactBreakThroughItem":
				if p.id == "" || p.count == 0 || (p.uid != "" && p.uid != p.id) {
					return 0, nil, invalid
				}
			case "Gold":
				if p.id != "gold" || p.count == 0 {
					return 0, nil, invalid
				}
			default:
				return 0, nil, invalid
			}
			payments = append(payments, p)
		default:
			return 0, nil, invalid
		}
	}
	artifactPayments := 0
	for _, p := range payments {
		if p.kind == "Artifact" {
			artifactPayments++
		}
	}
	if artifactPayments == 0 {
		return 0, nil, invalid
	}
	return src, payments, nil
}

// breakthroughArtifactLocked settles one artifact breakthrough inside an
// itemGrant transaction. A breakthrough consumes one duplicate instance of the
// same artifact (different uid), the configured gold amount and one
// artifact_transcend_<rarity> item; the target's BreakThroughLevel advances.
func (s *Server) breakthroughArtifactLocked(tx *itemGrant, uid string, body []byte) (int, error) {
	src, payments, err := parseArtifactBreakThroughRequest(body)
	if err != nil {
		return 400, err
	}
	rules, err := artifactProgression()
	if err != nil {
		return http.StatusServiceUnavailable, err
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
	caps, known := rules.caps[rarity]
	if !known {
		return http.StatusConflict, errors.New("unknown artifact rarity")
	}
	stage, err := suitProgressValue(state, "BreakThroughLevel", 0)
	if err != nil || stage >= uint64(len(caps)) {
		return http.StatusConflict, errors.New("invalid artifact breakthrough stage")
	}
	cap := caps[stage]
	if !cap.canBreak || src != stage {
		return http.StatusConflict, errors.New("artifact breakthrough stage changed or already maxed")
	}
	lv, err := suitProgressValue(state, "Level", 1)
	if err != nil {
		return http.StatusConflict, fmt.Errorf("invalid artifact level: %w", err)
	}
	if lv < cap.level {
		return http.StatusConflict, fmt.Errorf("artifact must reach level %d before breakthrough", cap.level)
	}
	artifactID := protoStringField(state, 2)
	if artifactID == "" {
		return http.StatusConflict, errors.New("artifact item id missing")
	}

	var dups []artifactPayment
	paidTrans := map[string]uint64{}
	for _, p := range payments {
		switch p.kind {
		case "Artifact":
			if p.uid == uid {
				return http.StatusBadRequest, errors.New("artifact cannot consume itself")
			}
			if p.id != artifactID {
				return http.StatusConflict, errors.New("artifact duplicate mismatch")
			}
			_, dupState, found := lookupSuitEntry(module, p.uid)
			if !found {
				return http.StatusNotFound, errors.New("artifact duplicate not found")
			}
			if protoStringField(dupState, 4) != "Artifact" || protoStringField(dupState, 2) != p.id {
				return http.StatusConflict, errors.New("artifact duplicate mismatch")
			}
			dups = append(dups, p)
		case "ArtifactBreakThroughItem":
			paidTrans[p.id] += p.count
		case "Gold":
			// Price is taken from the configuration table, never from the request.
		}
	}
	if len(dups) == 0 {
		return http.StatusBadRequest, errors.New("artifact breakthrough requires a duplicate artifact")
	}
	lastBreakable := uint64(len(caps)) - 1
	if stage+uint64(len(dups)) > lastBreakable {
		return http.StatusConflict, errors.New("artifact breakthrough exceeds max stage")
	}

	var goldCost uint64
	transNeed := map[string]uint64{}
	for i := uint64(0); i < uint64(len(dups)); i++ {
		next := stage + i
		if !caps[next].canBreak {
			return http.StatusConflict, errors.New("artifact breakthrough stage already maxed")
		}
		costs := rules.costs[artifactCostKey{rarity, next}]
		if len(costs) == 0 {
			return http.StatusServiceUnavailable, errors.New("no artifact breakthrough cost configured")
		}
		for _, c := range costs {
			switch c.kind {
			case "Gold":
				goldCost += c.count
			case "ArtifactBreakThroughItem":
				transNeed[c.id] += c.count
			}
		}
	}
	if goldCost > 0 && !tx.canSpend("gold", "Gold", goldCost) {
		return http.StatusConflict, errors.New("insufficient gold")
	}
	// The client's breakthrough flow sends only the duplicate artifacts; the
	// transcend material in the cost table is charged only when the request
	// carries it (keeps old saves without the material playable).
	deductTrans := map[string]uint64{}
	for id, need := range transNeed {
		if paidTrans[id] >= need {
			deductTrans[id] = need
			if !tx.canSpend(id, "ArtifactBreakThroughItem", need) {
				return http.StatusConflict, fmt.Errorf("insufficient %s", id)
			}
		}
	}

	finalStage := stage + uint64(len(dups))
	updated, _, err := setSuitCustomData(state, map[string]string{
		"BreakThroughLevel": strconv.FormatUint(finalStage, 10),
	})
	if err != nil {
		return http.StatusInternalServerError, err
	}
	fields, err := pbwire.Decode(module)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	removeSet := make(map[string]bool, len(dups))
	for _, d := range dups {
		removeSet[d.uid] = true
	}
	out := make([]pbwire.Field, 0, len(fields))
	matchedTarget, removed := 0, 0
	for _, f := range fields {
		if f.Num == 1 && f.Wire == 2 {
			entryUID := protoStringField(f.Data, 1)
			if removeSet[entryUID] {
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
	if matchedTarget != 1 || removed != len(dups) {
		return http.StatusConflict, errors.New("ambiguous artifact instance")
	}
	if goldCost > 0 {
		if err := tx.changeStack("gold", "Gold", -int64(goldCost)); err != nil {
			return http.StatusInternalServerError, err
		}
	}
	for id, need := range deductTrans {
		if err := tx.changeStack(id, "ArtifactBreakThroughItem", -int64(need)); err != nil {
			return http.StatusInternalServerError, err
		}
	}
	tx.modules[7] = encodeFields(out)
	return http.StatusOK, nil
}
