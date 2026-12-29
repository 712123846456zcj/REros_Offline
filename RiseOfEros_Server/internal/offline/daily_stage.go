package offline

import (
	"errors"
	"math"
	mathrand "math/rand"
	"net/http"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const dailyCampaignModule = 16

// Daily chapters are direct children of module 16. There is no Main difficulty
// group, star condition or chapter star total. Never infer the chapter from the ID.
func dailyStageNode(campaign []byte, chapter, id string) []byte {
	for _, ch := range mustFields(campaign) {
		if ch.Num != 1 || ch.Wire != 2 || protoStringField(ch.Data, 1) != chapter {
			continue
		}
		for _, st := range mustFields(ch.Data) {
			if st.Num == 3 && st.Wire == 2 && protoStringField(st.Data, 1) == id {
				return st.Data
			}
		}
	}
	return nil
}

func clearDailyStage(campaign []byte, chapter, id string) ([]byte, bool) {
	return rewriteProjectionChildren(campaign, 1, func(ch []byte) ([]byte, bool) {
		if protoStringField(ch, 1) != chapter {
			return ch, false
		}
		return rewriteProjectionChildren(ch, 3, func(st []byte) ([]byte, bool) {
			if protoStringField(st, 1) != id {
				return st, false
			}
			st, _ = setVarintField(st, 2, 1)
			return setVarintField(st, 4, 1)
		})
	})
}

// Replace only the daily projection in the captured selection response. Both
// snapshots and partial replies must reflect the same persisted first-clear bit.
func projectDailyCampaign(partial, login []byte) []byte {
	return replaceDeltaModule(partial, dailyCampaignModule, loginModuleBlock(login, dailyCampaignModule))
}

func isDailyStageRequest(id string, body []byte) bool {
	return strings.HasPrefix(id, "DailyStage") || protoStringField(body, 1) == "Daily"
}

func (s *Server) handleDailyStage(w http.ResponseWriter, r *http.Request, body []byte, id string, skip bool) {
	nonce, err := purchaseNonce(r)
	fields, decodeErr := pbwire.Decode(body)
	if err != nil || decodeErr != nil || protoStringField(body, 1) != "Daily" || !strings.HasPrefix(id, "DailyStage") {
		http.Error(w, "invalid daily request", http.StatusBadRequest)
		return
	}
	chapter := protoStringField(body, 2)
	times := uint64(1)
	if skip {
		chapter = protoStringField(body, 3)
		if r.Method != http.MethodPost || protoStringField(body, 4) != id {
			http.Error(w, "invalid daily skip", http.StatusBadRequest)
			return
		}
		for _, f := range fields {
			if f.Num == 5 {
				if f.Wire != 0 || f.Var < 1 || f.Var > 100 {
					http.Error(w, "invalid daily skip count", http.StatusBadRequest)
					return
				}
				times = f.Var
			}
		}
	} else {
		if protoStringField(body, 3) != id {
			http.Error(w, "daily stage mismatch", http.StatusBadRequest)
			return
		}
		if _, ok := stageClearRequest(body); !ok {
			// Leaving a fight (or losing it) must not replay the tutorial clear.
			writeProto(w, nil)
			return
		}
	}
	s.mu.Lock()
	delta, status, err := s.commitDailyStageLocked(chapter, id, skip, times, nonce)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("daily rejected", "stage", id, "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("daily settled", "stage", id, "chapter", chapter, "skip", skip, "times", times, "bytes", len(delta))
	writeProto(w, delta)
}

func (s *Server) commitDailyStageLocked(chapter, id string, skip bool, times, nonce uint64) ([]byte, int, error) {
	if !s.cleared102 || max(nonce, s.rev) >= math.MaxInt32 {
		return nil, http.StatusConflict, errors.New("daily stage unavailable")
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_, _, campaign, err := loginModule(blocks, dailyCampaignModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	node := dailyStageNode(campaign, chapter, id)
	rw := s.stageRewards[id]
	if len(node) == 0 || rw == nil || chapter == "" {
		return nil, http.StatusBadRequest, errors.New("unknown daily chapter or stage")
	}
	first := stageVar(node, 4) == 0
	if skip && first {
		return nil, http.StatusConflict, errors.New("daily stage not cleared")
	}
	txn, err := newItemGrant(s, s.loginBody, uint64(time.Now().Unix()))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var firstItems, drops []stageRewardItem
	if first {
		var changed bool
		campaign, changed = clearDailyStage(campaign, chapter, id)
		if !changed {
			return nil, http.StatusInternalServerError, errors.New("daily clear not applied")
		}
		firstItems = rw.First
	}
	txn.modules[dailyCampaignModule] = campaign
	if gain := s.stageExp[id] * times; gain != 0 {
		_, _, profile, err := loginModule(blocks, 2)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		updated, _, ok := s.applyProfileExp(profile, gain)
		if !ok {
			return nil, http.StatusInternalServerError, errors.New("daily profile missing")
		}
		txn.modules[2] = updated
	}
	for i := uint64(0); i < times; i++ {
		drops = append(drops, rollStageDrops(rw, mathrand.Float64)...)
	}
	// Combine identical drops for inventory writes (one GiveItem per stack,
	// not one whole-login rewrite per item per sweep). Keep display groups apart.
	var grants []shopItem
	index := make(map[[2]string]int)
	var events []byte
	for i, group := range [][]stageRewardItem{firstItems, drops} {
		for _, it := range group {
			if it.Count == 0 {
				continue
			}
			key := [2]string{it.ID, it.Kind}
			pos, ok := index[key]
			if !ok {
				pos = len(grants)
				index[key] = pos
				grants = append(grants, shopItem{ID: it.ID, Kind: it.Kind})
			}
			if it.Count > math.MaxInt64-grants[pos].Count {
				return nil, http.StatusInternalServerError, errors.New("daily grant overflow")
			}
			grants[pos].Count += it.Count
		}
		if shown := stackableRewards(group); len(shown) > 0 {
			label := ""
			if i == 0 {
				label = "first_time"
			}
			events = pbwire.AppendBytes(events, 1, stageRewardGroup(shown, label))
		}
	}
	for _, it := range grants {
		if err := txn.grant(it); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	// The generic grant popup is not a stage result: the client needs separate
	// first_time and drop groups, and equipment is sent via the instance module.
	txn.records = nil
	delta, status, err := txn.commit(nonce)
	if err != nil {
		return nil, status, err
	}
	return append(events, delta...), status, nil
}
