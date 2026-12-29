package offline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const achievementModule = 20

func parseAchievementIDs(body []byte) ([]string, error) {
	fields, err := pbwire.Decode(body)
	if err != nil || len(fields) == 0 {
		return nil, errors.New("invalid achievement reward request")
	}
	seen := make(map[string]bool, len(fields))
	var ids []string
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 || len(f.Data) == 0 || !utf8.Valid(f.Data) {
			return nil, errors.New("invalid achievement ID")
		}
		id := string(f.Data)
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func claimAchievements(module []byte, ids []string) ([]byte, []stageRewardItem, error) {
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, nil, err
	}
	indices := map[string]int{}
	ambiguous := map[string]bool{}
	for i, f := range entries {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		m, err := pbwire.Decode(f.Data)
		if err != nil {
			return nil, nil, err
		}
		for _, key := range m {
			if key.Num == 1 && key.Wire == 2 {
				id := string(key.Data)
				if _, ok := indices[id]; ok {
					ambiguous[id] = true
				}
				indices[id] = i
			}
		}
	}
	var rewards []stageRewardItem
	for _, id := range ids {
		i, found := indices[id]
		if !found || ambiguous[id] {
			return nil, nil, fmt.Errorf("unknown or ambiguous achievement %q", id)
		}
		entry := entries[i].Data
		fields, _ := pbwire.Decode(entry) // already checked while indexing
		if missionValue(fields, 10) != 0 || missionValue(fields, 14) != 1 {
			continue
		}
		criteria, err := pbwire.Decode(gachaBytes(entry, 7))
		threshold := missionValue(criteria, 2)
		if err != nil || threshold == 0 || threshold > math.MaxInt32 {
			return nil, nil, fmt.Errorf("invalid criteria for achievement %q", id)
		}
		if missionValue(fields, 9) < threshold {
			continue
		}
		items, err := missionRewardItems(fields, 11, false)
		if err != nil || len(items) == 0 {
			return nil, nil, fmt.Errorf("invalid reward for achievement %q", id)
		}
		for _, item := range items {
			switch item.Kind {
			case "Gold", "Gem", "GachaTicket", "Badge", "ProfileBackground", "ArtifactExp", "BattleSuitGift":
			default:
				return nil, nil, fmt.Errorf("unsupported reward %q for achievement %q", item.Kind, id)
			}
		}
		rewards = append(rewards, items...)
		entries[i].Data, _ = setVarintField(entry, 10, 1)
	}
	if len(rewards) == 0 {
		return module, nil, nil
	}
	return encodeFields(entries), rewards, nil
}

func (s *Server) commitAchievementRewardLocked(ids []string, nonce uint64) ([]byte, int, error) {
	if s.rev >= math.MaxInt32 {
		return nil, http.StatusConflict, errors.New("achievement revision exhausted")
	}
	login := s.loginBody
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	idx, _, module, err := loginModule(blocks, achievementModule)
	if err != nil || idx < 0 {
		return nil, http.StatusInternalServerError, errors.New("achievement module missing")
	}
	updated, rewards, err := claimAchievements(module, ids)
	if err != nil {
		return nil, http.StatusUnprocessableEntity, err
	}
	var delta []byte
	if len(rewards) > 0 {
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
		top, blocks, err = splitBlk2(login)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		blocks, err = setLoginModule(blocks, idx, achievementModule, updated)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if err := s.writeLoginStateLocked(rebuildBlk2(top, blocks)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		delta = pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
		delta = appendModuleDelta(delta, blocks, 3)
		if !bytes.Equal(oldPool, loginModuleBlock(login, 6)) {
			delta = appendModuleDelta(delta, blocks, 6)
		}
	}
	delta = appendModuleDelta(delta, blocks, achievementModule)
	// A client left open across a server upgrade can still have the old process's nonce.
	if nonce > s.rev {
		s.rev = nonce
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	return pbwire.AppendUvarint(delta, 5, 1), http.StatusOK, nil
}

func (s *Server) handleAchievementReward(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		http.Error(w, "invalid achievement reward body", http.StatusBadRequest)
		return
	}
	ids, err := parseAchievementIDs(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var nonce uint64
	if header := r.Header.Get("Nonce"); header != "" {
		nonce, err = strconv.ParseUint(header, 10, 31)
		if err != nil || nonce >= math.MaxInt32 {
			http.Error(w, "invalid achievement reward nonce", http.StatusBadRequest)
			return
		}
	}
	s.mu.Lock()
	delta, status, err := s.commitAchievementRewardLocked(ids, nonce)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("achievement reward rejected", "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("achievement reward processed", "missions", len(ids), "resp_bytes", len(delta))
	writeProto(w, delta)
}
