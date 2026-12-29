package offline

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	passModule        = 44
	passEvent026      = "PassEvent026"
	passExp026        = "PassExp026"
	passExpProduct026 = "PassEvent026_Exp"
	passPage026       = "Page_PassEvent026"
	passRewardable    = 2
	passRewarded      = 3
)

//go:embed tables/pass_event_026.csv
var passLevelsCSV []byte

type passLevelReward struct{ free, paid stageRewardItem }

var pass026Levels = loadPass026Levels()

func loadPass026Levels() []passLevelReward {
	rows, err := parseCSVMap(bytes.NewReader(passLevelsCSV))
	if err != nil || len(rows) != 60 {
		panic("invalid embedded PassEvent026 levels")
	}
	levels := make([]passLevelReward, 0, len(rows))
	for i, row := range rows {
		if row["level"] != strconv.Itoa(i+1) {
			panic("invalid embedded PassEvent026 level")
		}
		parse := func(track string) stageRewardItem {
			item := stageRewardItem{ID: row[track+"_id"], Kind: row[track+"_kind"]}
			q := row[track+"_count"]
			if item.ID == "" && item.Kind == "" && (q == "" || q == "0") {
				return item
			}
			n, err := strconv.ParseUint(q, 10, 32)
			if err != nil || n == 0 || item.ID == "" || item.Kind == "" || isInstanceKind(item.Kind) {
				panic("invalid embedded PassEvent026 reward")
			}
			item.Count = n
			return item
		}
		levels = append(levels, passLevelReward{free: parse("free"), paid: parse("paid")})
	}
	return levels
}

var errPassUnavailable = errors.New("pass event unavailable")
var errPassLimit = errors.New("pass purchase exceeds maximum level")

type passSnapshot struct {
	top, blocks, events, eventEntry, event []pbwire.Field
	moduleIndex, eventIndex, eventField    int
}

func readPassSnapshot(login []byte) (*passSnapshot, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, err
	}
	idx, _, raw, err := loginModule(blocks, passModule)
	if err != nil {
		return nil, err
	}
	if idx < 0 {
		return nil, errPassUnavailable
	}
	events, err := pbwire.Decode(raw)
	if err != nil {
		return nil, err
	}
	var found *passSnapshot
	for i, f := range events {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		entry, err := pbwire.Decode(f.Data)
		if err != nil {
			return nil, err
		}
		if protoStringField(f.Data, 1) != passEvent026 {
			continue
		}
		if found != nil {
			return nil, errors.New("duplicate pass event")
		}
		for j, v := range entry {
			if v.Num != 2 || v.Wire != 2 {
				continue
			}
			event, err := pbwire.Decode(v.Data)
			if err != nil {
				return nil, err
			}
			if protoStringField(v.Data, 1) != passEvent026 || protoStringField(v.Data, 3) != passEvent026 {
				return nil, errors.New("unexpected pass event or level group")
			}
			found = &passSnapshot{top: top, blocks: blocks, events: events, eventEntry: entry, event: event, moduleIndex: idx, eventIndex: i, eventField: j}
			break
		}
	}
	if found == nil {
		return nil, errPassUnavailable
	}
	per := missionValue(found.event, 5)
	if per == 0 || per > math.MaxInt64/uint64(len(pass026Levels)) || missionValue(found.event, 4) > math.MaxInt64 {
		return nil, errors.New("invalid pass experience values")
	}
	return found, nil
}

func (p *passSnapshot) store() ([]byte, error) {
	p.eventEntry[p.eventField].Data = encodeFields(p.event)
	p.events[p.eventIndex].Data = encodeFields(p.eventEntry)
	blocks, err := setLoginModule(p.blocks, p.moduleIndex, passModule, encodeFields(p.events))
	if err != nil {
		return nil, err
	}
	return rebuildBlk2(p.top, blocks), nil
}

func setPassVarint(fields []pbwire.Field, num int, value uint64) []pbwire.Field {
	for i, f := range fields {
		if f.Num == num && f.Wire == 0 {
			fields[i].Var = value
			return fields
		}
	}
	return append(fields, pbwire.Field{Num: num, Wire: 0, Var: value})
}

// changeRewards updates only the known map entries, preserving unknown fields and tracks.
func (p *passSnapshot) changeRewards(change func(uint64, []pbwire.Field) []pbwire.Field) error {
	seen := map[uint64]bool{}
	for i, f := range p.event {
		if f.Num != 8 || f.Wire != 2 {
			continue
		}
		entry, err := pbwire.Decode(f.Data)
		if err != nil {
			return err
		}
		lv := missionValue(entry, 1)
		if lv == 0 || lv > uint64(len(pass026Levels)) {
			continue
		}
		if seen[lv] {
			return fmt.Errorf("duplicate pass reward level %d", lv)
		}
		seen[lv] = true
		for j, value := range entry {
			if value.Num != 2 || value.Wire != 2 {
				continue
			}
			state, err := pbwire.Decode(value.Data)
			if err != nil {
				return err
			}
			if updated := change(lv, state); updated != nil {
				entry[j].Data = encodeFields(updated)
				p.event[i].Data = encodeFields(entry)
			}
			break
		}
	}
	return nil
}

func (p *passSnapshot) capacity() uint64 {
	cap := missionValue(p.event, 5) * uint64(len(pass026Levels))
	total := missionValue(p.event, 4)
	if total >= cap {
		return 0
	}
	return cap - total
}

func addPassExperience(login []byte, quantity uint64) ([]byte, error) {
	p, err := readPassSnapshot(login)
	if err != nil {
		return nil, err
	}
	if quantity == 0 || quantity > p.capacity() {
		return nil, errPassLimit
	}
	before := missionValue(p.event, 4)
	return p.unlockLevels(before, before+quantity)
}

func (p *passSnapshot) unlockLevels(before, after uint64) ([]byte, error) {
	per := missionValue(p.event, 5)
	paid := missionValue(p.event, 9) != 0
	p.event = setPassVarint(p.event, 4, after)
	if err := p.changeRewards(func(lv uint64, state []pbwire.Field) []pbwire.Field {
		if lv <= before/per || lv > after/per {
			return nil
		}
		rewards := pass026Levels[lv-1]
		freeState, paidState := missionValue(state, 1), missionValue(state, 2)
		changed := false
		if rewards.free.Count != 0 && freeState < passRewardable {
			state = setPassVarint(state, 1, passRewardable)
			changed = true
		}
		if paid && rewards.paid.Count != 0 && paidState < passRewardable {
			state = setPassVarint(state, 2, passRewardable)
			changed = true
		}
		if !changed {
			return nil
		}
		return state
	}); err != nil {
		return nil, err
	}
	return p.store()
}

// recoverPassExperience moves experience misplaced by the old shop handler into the pass.
// Removing it from inventory in the same snapshot makes the migration safe to repeat.
func recoverPassExperience(login []byte) ([]byte, uint64, error) {
	items, err := Inventory(login)
	if err != nil {
		return nil, 0, err
	}
	for _, it := range items {
		if it.ID != passExp026 || it.Type != "PassExp" || it.Count == 0 {
			continue
		}
		p, err := readPassSnapshot(login)
		if errors.Is(err, errPassUnavailable) {
			return login, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		move := min(it.Count, p.capacity())
		if move == 0 {
			return login, 0, nil
		}
		if it.Count > math.MaxInt64 {
			return nil, 0, errors.New("invalid stored pass experience count")
		}
		updated, err := addPassExperience(login, move)
		if err != nil {
			return nil, 0, err
		}
		updated, _, err = GiveItem(updated, passExp026, "PassExp", -int64(move))
		if err != nil {
			return nil, 0, err
		}
		return updated, move, nil
	}
	return login, 0, nil
}

func (s *Server) commitPassRewardLocked(nonce uint64) ([]byte, int, error) {
	if s.rev >= math.MaxInt32 {
		return nil, http.StatusConflict, errors.New("pass revision exhausted")
	}
	p, err := readPassSnapshot(s.loginBody)
	if errors.Is(err, errPassUnavailable) {
		return nil, http.StatusNotFound, err
	}
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	level := missionValue(p.event, 4) / missionValue(p.event, 5)
	paid := missionValue(p.event, 9) != 0
	var rewards []stageRewardItem
	err = p.changeRewards(func(lv uint64, state []pbwire.Field) []pbwire.Field {
		if lv > level {
			return nil
		}
		tiers := pass026Levels[lv-1]
		changed := false
		if tiers.free.Count != 0 && missionValue(state, 1) == passRewardable {
			rewards = append(rewards, tiers.free)
			state = setPassVarint(state, 1, passRewarded)
			changed = true
		}
		if paid && tiers.paid.Count != 0 && missionValue(state, 2) == passRewardable {
			rewards = append(rewards, tiers.paid)
			state = setPassVarint(state, 2, passRewarded)
			changed = true
		}
		if !changed {
			return nil
		}
		return state
	})
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var delta []byte
	blocks := p.blocks
	if len(rewards) > 0 {
		login, err := p.store()
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		var group []byte
		for _, it := range rewards {
			login, _, err = GiveItem(login, it.ID, it.Kind, int64(it.Count))
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
			group = pbwire.AppendBytes(group, 1, stageRewardRecord(it))
		}
		oldPool := loginModuleBlock(s.loginBody, 6)
		if len(oldPool) > 0 {
			if login, err = syncAllPoolBalances(login); err == nil {
				login, err = s.refreshGachaAffordable(login)
			}
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
		}
		_, blocks, err = splitBlk2(login)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if err = s.writeLoginStateLocked(login); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		delta = pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
		delta = appendModuleDelta(delta, blocks, 3)
		if !bytes.Equal(oldPool, loginModuleBlock(login, 6)) {
			delta = appendModuleDelta(delta, blocks, 6)
		}
	}
	delta = appendModuleDelta(delta, blocks, passModule)
	s.rev = max(s.rev, nonce)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	return pbwire.AppendUvarint(delta, 5, 1), http.StatusOK, nil
}

func purchaseNonce(r *http.Request) (uint64, error) {
	raw := r.Header.Get("Nonce")
	if raw == "" {
		return 0, nil
	}
	nonce, err := strconv.ParseUint(raw, 10, 31)
	if err != nil || nonce >= math.MaxInt32 {
		return 0, errors.New("invalid nonce")
	}
	return nonce, nil
}

func (s *Server) handlePassReward(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	fields, wireErr := pbwire.Decode(body)
	if err != nil || wireErr != nil || len(fields) != 1 || fields[0].Num != 1 || fields[0].Wire != 2 || len(fields[0].Data) == 0 {
		http.Error(w, "invalid pass reward request", http.StatusBadRequest)
		return
	}
	if string(fields[0].Data) != passEvent026 {
		http.Error(w, errPassUnavailable.Error(), http.StatusNotFound)
		return
	}
	nonce, err := purchaseNonce(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitPassRewardLocked(nonce)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("pass reward rejected", "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("pass reward processed", "event", passEvent026, "resp_bytes", len(delta))
	writeProto(w, delta)
}
