package offline

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

var (
	errGrowthFundNotFound     = errors.New("growth fund not found")
	errGrowthFundAlreadyPaid  = errors.New("growth fund already purchased")
	errGrowthFundNotUnlocked  = errors.New("growth fund not unlocked")
	errGrowthFundDuplicated   = errors.New("growth fund matched more than once")
	errGrowthFundNoRewards    = errors.New("growth fund has no rewards")
	errGrowthFundMalformed    = errors.New("malformed growth fund module")
	errMonthlyCardNotFound    = errors.New("monthly card not found")
	errMonthlyCardInactive    = errors.New("monthly card is not active")
	errMonthlyCardMaxDuration = errors.New("monthly card duration limit reached")
	errMonthlyCardDuplicate   = errors.New("monthly card matched more than once")
)

const (
	growthFundModule        = 51
	monthlyCardDefaultSpan  = 2592000  // 30 天
	monthlyCardDefaultLimit = 15552000 // 180 天
)

// setVarintInFields replaces (or appends) one singular varint field.
func setVarintInFields(fs []pbwire.Field, num int, val uint64) ([]pbwire.Field, error) {
	found := -1
	for i := range fs {
		if fs[i].Num == num && fs[i].Wire == 0 {
			if found >= 0 {
				return nil, fmt.Errorf("duplicate varint field %d", num)
			}
			found = i
		}
	}
	if found >= 0 {
		fs[found].Var = val
		return fs, nil
	}
	return append(fs, pbwire.Field{Num: num, Wire: 0, Var: val}), nil
}

// setBytesInFields replaces (or appends) one singular length-delimited field.
func setBytesInFields(fs []pbwire.Field, num int, val []byte) ([]pbwire.Field, error) {
	found := -1
	for i := range fs {
		if fs[i].Num == num && fs[i].Wire == 2 {
			if found >= 0 {
				return nil, fmt.Errorf("duplicate bytes field %d", num)
			}
			found = i
		}
	}
	if found >= 0 {
		fs[found].Data = val
		return fs, nil
	}
	return append(fs, pbwire.Field{Num: num, Wire: 2, Data: val}), nil
}

func varintFieldOf(raw []byte, num int) uint64 {
	for _, f := range mustFields(raw) {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	return 0
}

// growthFundInfo describes one fund while walking module 51.
type growthFundInfo struct {
	EventID     string
	FundKey     string
	FundID      string
	CommodityID string
	HasPaid     bool
}

// rewriteGrowthFundModule walks module 51 (GrowthFund), invoking fn for matching
// funds. matchFundID is compared with Fund #1 Id and #5 CommodityId.
func rewriteGrowthFundModule(module []byte, matchFundID string, fn func(info growthFundInfo, fund []byte) ([]byte, bool, error)) ([]byte, int, bool, error) {
	top, err := pbwire.Decode(module)
	if err != nil {
		return module, 0, false, errGrowthFundMalformed
	}
	matched, changedAny := 0, false
	for ti := range top {
		if top[ti].Num != 1 || top[ti].Wire != 2 {
			continue
		}
		evEntry, err := pbwire.Decode(top[ti].Data)
		if err != nil {
			return module, matched, changedAny, errGrowthFundMalformed
		}
		evIdx := -1
		for j := range evEntry {
			if evEntry[j].Num == 2 && evEntry[j].Wire == 2 {
				evIdx = j
				break
			}
		}
		if evIdx < 0 {
			continue
		}
		evFs, err := pbwire.Decode(evEntry[evIdx].Data)
		if err != nil {
			return module, matched, changedAny, errGrowthFundMalformed
		}
		eventID := protoStringField(encodeFields(evFs), 1)
		evChanged := false
		for fi := range evFs {
			if evFs[fi].Num != 2 || evFs[fi].Wire != 2 {
				continue
			}
			entryFs, err := pbwire.Decode(evFs[fi].Data)
			if err != nil {
				return module, matched, changedAny, errGrowthFundMalformed
			}
			fundKey := protoStringField(evFs[fi].Data, 1)
			fund := gachaBytes(evFs[fi].Data, 2)
			if fundKey == "" || len(fund) == 0 {
				continue
			}
			fundID := protoStringField(fund, 1)
			commodityID := protoStringField(fund, 5)
			if matchFundID != "" && fundID != matchFundID && commodityID != matchFundID {
				continue
			}
			matched++
			info := growthFundInfo{
				EventID:     eventID,
				FundKey:     fundKey,
				FundID:      fundID,
				CommodityID: commodityID,
				HasPaid:     varintFieldOf(fund, 2) != 0,
			}
			newFund, changed, ferr := fn(info, fund)
			if ferr != nil {
				return module, matched, changedAny, ferr
			}
			if !changed {
				continue
			}
			newEntry, eerr := setBytesInFields(entryFs, 2, newFund)
			if eerr != nil {
				return module, matched, changedAny, eerr
			}
			evFs[fi].Data = encodeFields(newEntry)
			evChanged = true
		}
		if evChanged {
			evEntry[evIdx].Data = encodeFields(evFs)
			top[ti].Data = encodeFields(evEntry)
			changedAny = true
		}
	}
	if matched > 1 {
		return module, matched, changedAny, errGrowthFundDuplicated
	}
	if !changedAny {
		return module, matched, false, nil
	}
	return encodeFields(top), matched, true, nil
}

func growthFundPurchaseState(login []byte, commodityID string) (found, paid bool, err error) {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return false, false, err
	}
	_, _, module, err := loginModule(blocks, growthFundModule)
	if err != nil || len(module) == 0 {
		return false, false, err
	}
	_, matched, _, err := rewriteGrowthFundModule(module, commodityID, func(info growthFundInfo, fund []byte) ([]byte, bool, error) {
		paid = info.HasPaid
		return fund, false, nil
	})
	if err != nil {
		return false, false, err
	}
	return matched > 0, paid, nil
}

func activateGrowthFundRewardGroup(group []byte) ([]byte, int, error) {
	fs, err := pbwire.Decode(group)
	if err != nil {
		return group, 0, errGrowthFundMalformed
	}
	count := 0
	changed := false
	for i := range fs {
		if fs[i].Wire != 2 || (fs[i].Num != 2 && fs[i].Num != 3) {
			continue
		}
		itemFs, err := pbwire.Decode(fs[i].Data)
		if err != nil {
			return group, count, errGrowthFundMalformed
		}
		status := uint64(0)
		for _, f := range itemFs {
			if f.Num == 1 {
				if f.Wire != 0 {
					return group, count, errGrowthFundMalformed
				}
				status = f.Var
				break
			}
		}
		if status > 2 {
			return group, count, errGrowthFundMalformed
		}
		count++
		if status == 0 {
			itemFs, err = setVarintInFields(itemFs, 1, 1)
			if err != nil {
				return group, count, err
			}
			fs[i].Data = encodeFields(itemFs)
			changed = true
		}
	}
	if !changed {
		return group, count, nil
	}
	return encodeFields(fs), count, nil
}

func activateGrowthFundRewards(fund []byte) ([]byte, error) {
	fs, err := pbwire.Decode(fund)
	if err != nil {
		return fund, errGrowthFundMalformed
	}
	fs, err = setVarintInFields(fs, 2, 1)
	if err != nil {
		return fund, err
	}
	groups, items := 0, 0
	for i := range fs {
		if fs[i].Num != 3 || fs[i].Wire != 2 {
			continue
		}
		entryFs, err := pbwire.Decode(fs[i].Data)
		if err != nil {
			return fund, errGrowthFundMalformed
		}
		group := gachaBytes(fs[i].Data, 2)
		if len(group) == 0 {
			return fund, errGrowthFundMalformed
		}
		newGroup, n, err := activateGrowthFundRewardGroup(group)
		if err != nil {
			return fund, err
		}
		groups++
		items += n
		newEntry, err := setBytesInFields(entryFs, 2, newGroup)
		if err != nil {
			return fund, err
		}
		fs[i].Data = encodeFields(newEntry)
	}
	if groups == 0 || items == 0 {
		return fund, errGrowthFundNoRewards
	}
	return encodeFields(fs), nil
}

func activateGrowthFundInLogin(login []byte, commodityID string) ([]byte, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, err
	}
	idx, _, module, err := loginModule(blocks, growthFundModule)
	if err != nil || len(module) == 0 || idx < 0 {
		return login, errGrowthFundNotFound
	}
	updatedModule, matched, changed, err := rewriteGrowthFundModule(module, commodityID, func(info growthFundInfo, fund []byte) ([]byte, bool, error) {
		if info.HasPaid {
			return fund, false, errGrowthFundAlreadyPaid
		}
		newFund, err := activateGrowthFundRewards(fund)
		if err != nil {
			return fund, false, err
		}
		return newFund, true, nil
	})
	if err != nil {
		return login, err
	}
	if matched == 0 {
		return login, errGrowthFundNotFound
	}
	if !changed {
		return login, errGrowthFundMalformed
	}
	blocks, err = setLoginModule(blocks, idx, growthFundModule, updatedModule)
	if err != nil {
		return login, err
	}
	return rebuildBlk2(top, blocks), nil
}

func claimGrowthFundGroup(group []byte, allowPaid bool, tx *itemGrant) ([]byte, int, error) {
	fs, err := pbwire.Decode(group)
	if err != nil {
		return group, 0, errGrowthFundMalformed
	}
	claimed, changed := 0, false
	for i := range fs {
		if fs[i].Wire != 2 {
			continue
		}
		if fs[i].Num == 3 && !allowPaid {
			continue
		}
		if fs[i].Num != 2 && fs[i].Num != 3 {
			continue
		}
		itemFs, err := pbwire.Decode(fs[i].Data)
		if err != nil {
			return group, claimed, errGrowthFundMalformed
		}
		status := uint64(0)
		for _, f := range itemFs {
			if f.Num == 1 {
				if f.Wire != 0 {
					return group, claimed, errGrowthFundMalformed
				}
				status = f.Var
				break
			}
		}
		if status != 1 {
			continue
		}
		item := gachaBytes(fs[i].Data, 2)
		if len(item) == 0 {
			return group, claimed, errGrowthFundMalformed
		}
		reward := shopItem{
			ID:    protoStringField(item, 1),
			Kind:  protoStringField(item, 2),
			Count: varintFieldOf(item, 3),
		}
		if reward.ID == "" || reward.Kind == "" || reward.Count == 0 {
			return group, claimed, errGrowthFundMalformed
		}
		if err := tx.grant(reward); err != nil {
			return group, claimed, err
		}
		itemFs, err = setVarintInFields(itemFs, 1, 2)
		if err != nil {
			return group, claimed, err
		}
		fs[i].Data = encodeFields(itemFs)
		claimed++
		changed = true
	}
	if !changed {
		return group, 0, nil
	}
	return encodeFields(fs), claimed, nil
}

func claimGrowthFundInTx(tx *itemGrant, fundID string) (int, error) {
	_, blocks, err := splitBlk2(tx.login)
	if err != nil {
		return 0, err
	}
	idx, _, module, err := loginModule(blocks, growthFundModule)
	if err != nil || len(module) == 0 || idx < 0 {
		return 0, errGrowthFundNotFound
	}
	total := 0
	updatedModule, matched, changed, err := rewriteGrowthFundModule(module, fundID, func(info growthFundInfo, fund []byte) ([]byte, bool, error) {
		fs, err := pbwire.Decode(fund)
		if err != nil {
			return fund, false, errGrowthFundMalformed
		}
		claimedHere := 0
		for i := range fs {
			if fs[i].Num != 3 || fs[i].Wire != 2 {
				continue
			}
			entryFs, err := pbwire.Decode(fs[i].Data)
			if err != nil {
				return fund, false, errGrowthFundMalformed
			}
			group := gachaBytes(fs[i].Data, 2)
			newGroup, n, err := claimGrowthFundGroup(group, info.HasPaid, tx)
			if err != nil {
				return fund, false, err
			}
			if n == 0 {
				continue
			}
			newEntry, err := setBytesInFields(entryFs, 2, newGroup)
			if err != nil {
				return fund, false, err
			}
			fs[i].Data = encodeFields(newEntry)
			claimedHere += n
		}
		if claimedHere == 0 {
			if !info.HasPaid {
				return fund, false, errGrowthFundNotUnlocked
			}
			return fund, false, nil
		}
		total += claimedHere
		return encodeFields(fs), true, nil
	})
	if err != nil {
		return total, err
	}
	if matched == 0 {
		return total, errGrowthFundNotFound
	}
	if changed {
		top, latestBlocks, err := splitBlk2(tx.login)
		if err != nil {
			return total, err
		}
		latestIdx, _, _, err := loginModule(latestBlocks, growthFundModule)
		if err != nil || latestIdx < 0 {
			return total, errGrowthFundNotFound
		}
		latestBlocks, err = setLoginModule(latestBlocks, latestIdx, growthFundModule, updatedModule)
		if err != nil {
			return total, err
		}
		tx.login = rebuildBlk2(top, latestBlocks)
		tx.modules[growthFundModule] = updatedModule
	}
	return total, nil
}

func (s *Server) stageGrowthFundReward(tx *itemGrant, _ string, body []byte) (int, error) {
	fs, err := pbwire.Decode(body)
	if err != nil || len(fs) != 1 || fs[0].Num != 1 || fs[0].Wire != 2 || len(fs[0].Data) == 0 {
		return http.StatusBadRequest, errors.New("invalid growth fund reward request")
	}
	fundID := string(fs[0].Data)
	claimed, err := claimGrowthFundInTx(tx, fundID)
	if err != nil {
		switch {
		case errors.Is(err, errGrowthFundNotFound):
			return http.StatusUnprocessableEntity, err
		case errors.Is(err, errGrowthFundNotUnlocked):
			return http.StatusConflict, err
		case errors.Is(err, errGrowthFundMalformed), errors.Is(err, errGrowthFundDuplicated):
			return http.StatusUnprocessableEntity, err
		}
		return http.StatusInternalServerError, err
	}
	tx.s.log.Info("growth fund reward", "fund", fundID, "claimed", claimed)
	return http.StatusOK, nil
}

// ---- monthly cards ----

type monthlyCardState struct {
	ID          string
	Begin       int64
	End         int64
	Interval    uint64
	MaxDuration uint64
	Meta        map[string]any
}

func parseMonthlyCardState(card []byte) (monthlyCardState, error) {
	fs, err := pbwire.Decode(card)
	if err != nil {
		return monthlyCardState{}, errors.New("malformed monthly card")
	}
	st := monthlyCardState{ID: protoStringField(card, 1)}
	if dur := gachaBytes(card, 2); len(dur) > 0 {
		st.Begin = int64(varintFieldOf(dur, 1))
		st.End = int64(varintFieldOf(dur, 2))
	}
	st.Interval = varintFieldOf(card, 8)
	st.MaxDuration = varintFieldOf(card, 9)
	if meta := gachaBytes(card, 6); len(meta) > 0 {
		rawJSON := gachaBytes(meta, 2)
		if len(rawJSON) > 0 {
			if err := json.Unmarshal(rawJSON, &st.Meta); err != nil {
				return st, fmt.Errorf("monthly card meta json: %w", err)
			}
		}
	}
	_ = fs
	return st, nil
}

func monthlyCardDailyItems(card []byte) ([]MailItem, error) {
	st, err := parseMonthlyCardState(card)
	if err != nil {
		return nil, err
	}
	raw, _ := st.Meta["DailyGetItems"].(string)
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("monthly card daily rewards missing")
	}
	var out []MailItem
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Split(part, ",")
		if len(fields) != 3 {
			return nil, fmt.Errorf("monthly card daily reward %q malformed", part)
		}
		typ := strings.TrimSpace(fields[0])
		id := strings.TrimSpace(fields[1])
		count, err := strconv.ParseUint(strings.TrimSpace(fields[2]), 10, 64)
		if typ == "" || id == "" || err != nil || count == 0 {
			return nil, fmt.Errorf("monthly card daily reward %q malformed", part)
		}
		out = append(out, MailItem{ID: id, Type: typ, Count: count})
	}
	if len(out) == 0 {
		return nil, errors.New("monthly card daily rewards empty")
	}
	return out, nil
}

func rewriteMonthlyCardModule(module []byte, matchID string, fn func(key string, card []byte) ([]byte, bool, error)) (out []byte, matchedKey string, matched int, changed bool, err error) {
	fs, err := pbwire.Decode(module)
	if err != nil {
		return module, "", 0, false, errors.New("malformed monthly card module")
	}
	for i := range fs {
		if fs[i].Num != 3 || fs[i].Wire != 2 {
			continue
		}
		entryFs, err := pbwire.Decode(fs[i].Data)
		if err != nil {
			return module, matchedKey, matched, false, errors.New("malformed monthly card entry")
		}
		key := protoStringField(fs[i].Data, 1)
		card := gachaBytes(fs[i].Data, 2)
		if key == "" || len(card) == 0 {
			continue
		}
		cardID := protoStringField(card, 1)
		if matchID != "" && key != matchID && cardID != matchID {
			continue
		}
		matched++
		matchedKey = key
		newCard, cardChanged, ferr := fn(key, card)
		if ferr != nil {
			return module, matchedKey, matched, false, ferr
		}
		if !cardChanged {
			continue
		}
		newEntry, eerr := setBytesInFields(entryFs, 2, newCard)
		if eerr != nil {
			return module, matchedKey, matched, false, eerr
		}
		fs[i].Data = encodeFields(newEntry)
		changed = true
	}
	if matched > 1 {
		return module, matchedKey, matched, changed, errMonthlyCardDuplicate
	}
	if !changed {
		return module, matchedKey, matched, false, nil
	}
	return encodeFields(fs), matchedKey, matched, true, nil
}

func monthlyCardKeyForCommodity(login []byte, commodityID string) (string, bool) {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return "", false
	}
	_, _, module, err := loginModule(blocks, 17)
	if err != nil || len(module) == 0 {
		return "", false
	}
	keyFound := ""
	_, key, matched, _, err := rewriteMonthlyCardModule(module, commodityID, func(key string, card []byte) ([]byte, bool, error) {
		keyFound = key
		return card, false, nil
	})
	if err != nil || matched != 1 {
		return "", false
	}
	return keyFound, key != ""
}

func rewriteMonthlyCardWithFn(login []byte, matchID string, fn func(key string, card []byte) ([]byte, bool, error)) ([]byte, string, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, "", err
	}
	idx, _, module, err := loginModule(blocks, 17)
	if err != nil || len(module) == 0 {
		return login, "", errMonthlyCardNotFound
	}
	updated, key, matched, changed, err := rewriteMonthlyCardModule(module, matchID, fn)
	if err != nil {
		return login, "", err
	}
	if matched == 0 {
		return login, "", errMonthlyCardNotFound
	}
	if !changed {
		return login, key, nil
	}
	blocks, err = setLoginModule(blocks, idx, 17, updated)
	if err != nil {
		return login, key, err
	}
	return rebuildBlk2(top, blocks), key, nil
}

// activateMonthlyCardInLogin extends the card duration and refreshes collection metadata.
func activateMonthlyCardInLogin(login []byte, commodityID string, now, count uint64) ([]byte, string, error) {
	if count == 0 {
		count = 1
	}
	updated, key, err := rewriteMonthlyCardWithFn(login, commodityID, func(key string, card []byte) ([]byte, bool, error) {
		st, err := parseMonthlyCardState(card)
		if err != nil {
			return card, false, err
		}
		span := st.Interval
		if span == 0 {
			span = monthlyCardDefaultSpan
		}
		limit := st.MaxDuration
		if limit == 0 {
			limit = monthlyCardDefaultLimit
		}
		if count > math.MaxUint64/span {
			return card, false, errors.New("monthly card duration overflow")
		}
		base := now
		begin := now
		if st.End > int64(now) {
			base = uint64(st.End)
			if st.Begin > 0 {
				begin = uint64(st.Begin)
			}
		}
		maxEnd := now + limit
		if maxEnd < now || base >= maxEnd {
			return card, false, errMonthlyCardMaxDuration
		}
		newEnd := base + span*count
		if newEnd < base || newEnd > maxEnd {
			newEnd = maxEnd
		}
		duration := pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, begin), 2, newEnd)
		fs, err := pbwire.Decode(card)
		if err != nil {
			return card, false, errors.New("malformed monthly card")
		}
		fs, err = setBytesInFields(fs, 2, duration)
		if err != nil {
			return card, false, err
		}
		fs, err = setVarintInFields(fs, 4, 0)
		if err != nil {
			return card, false, err
		}
		fs, err = setVarintInFields(fs, 5, now+86400)
		if err != nil {
			return card, false, err
		}
		return encodeFields(fs), true, nil
	})
	if errors.Is(err, errMonthlyCardNotFound) {
		return login, "", errMonthlyCardNotFound
	}
	return updated, key, err
}

func monthlyCardMailKey(login []byte, cardKey string, date string) string {
	return "monthly_card:" + cardKey + ":" + date + ":" + templateUID(login)
}

func addMonthlyCardDayMail(login []byte, cardKey string, now uint64) ([]byte, bool, error) {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	_, _, module, err := loginModule(blocks, 17)
	if err != nil || len(module) == 0 {
		return login, false, errMonthlyCardNotFound
	}
	card := []byte(nil)
	_, gotKey, matched, _, err := rewriteMonthlyCardModule(module, cardKey, func(key string, value []byte) ([]byte, bool, error) {
		card = value
		return value, false, nil
	})
	if err != nil {
		return login, false, err
	}
	if matched == 0 || gotKey == "" || len(card) == 0 {
		return login, false, errMonthlyCardNotFound
	}
	items, err := monthlyCardDailyItems(card)
	if err != nil {
		return login, false, err
	}
	date := time.Unix(int64(now), 0).Format("2006-01-02")
	key := monthlyCardMailKey(login, gotKey, date)
	exists, err := hasMailUniqueKey(login, key)
	if err != nil {
		return login, false, err
	}
	if exists {
		return login, false, nil
	}
	title := "月卡每日奖励 · " + date
	body := fmt.Sprintf("月卡「%s」每日权益（梦之晶与每日道具）已发放，请及时领取。", gotKey)
	updated, _, err := addMailWithMeta(login, nil, title, body, items, 30, key, "system:monthly-card")
	if err != nil {
		return login, false, err
	}
	return updated, true, nil
}

func ensureMonthlyCardMails(login []byte, now time.Time) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
	}
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	_, _, module, err := loginModule(blocks, 17)
	if err != nil || len(module) == 0 {
		return login, false, nil
	}
	fs, err := pbwire.Decode(module)
	if err != nil {
		return login, false, err
	}
	var keys []string
	for _, f := range fs {
		if f.Num != 3 || f.Wire != 2 {
			continue
		}
		key := protoStringField(f.Data, 1)
		card := gachaBytes(f.Data, 2)
		if key == "" || len(card) == 0 {
			continue
		}
		st, err := parseMonthlyCardState(card)
		if err != nil || st.End <= now.Unix() {
			continue
		}
		keys = append(keys, key)
	}
	changedAny := false
	for _, key := range keys {
		updated, changed, err := addMonthlyCardDayMail(login, key, uint64(now.Unix()))
		if err != nil {
			return login, changedAny, err
		}
		if changed {
			login = updated
			changedAny = true
		}
	}
	return login, changedAny, nil
}

func markMonthlyCardCollected(login []byte, cardKey string, now uint64) ([]byte, error) {
	updated, _, err := rewriteMonthlyCardWithFn(login, cardKey, func(key string, card []byte) ([]byte, bool, error) {
		fs, err := pbwire.Decode(card)
		if err != nil {
			return card, false, errors.New("malformed monthly card")
		}
		fs, err = setVarintInFields(fs, 4, 0)
		if err != nil {
			return card, false, err
		}
		fs, err = setVarintInFields(fs, 5, now+86400)
		if err != nil {
			return card, false, err
		}
		return encodeFields(fs), true, nil
	})
	return updated, err
}

func (s *Server) handleMonthlyCardCollect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rawID := strings.TrimPrefix(r.URL.Path, "/monthly_card/collect/")
	if decoded, err := url.PathUnescape(rawID); err == nil {
		rawID = decoded
	}
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		http.Error(w, "monthly card id required", http.StatusBadRequest)
		return
	}
	nonce, err := purchaseNonce(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	now := uint64(time.Now().Unix())
	s.mu.Lock()
	if max(s.rev, nonce) >= math.MaxInt32 {
		s.mu.Unlock()
		http.Error(w, "revision exhausted", http.StatusConflict)
		return
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		s.mu.Unlock()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _, module, err := loginModule(blocks, 17)
	if err != nil || len(module) == 0 {
		s.mu.Unlock()
		http.Error(w, errMonthlyCardNotFound.Error(), http.StatusNotFound)
		return
	}
	keyFound := ""
	cardFound := []byte(nil)
	_, keyFound, matched, _, merr := rewriteMonthlyCardModule(module, rawID, func(key string, card []byte) ([]byte, bool, error) {
		keyFound = key
		cardFound = card
		return card, false, nil
	})
	if merr != nil || matched == 0 || keyFound == "" {
		s.mu.Unlock()
		http.Error(w, errMonthlyCardNotFound.Error(), http.StatusNotFound)
		return
	}
	st, perr := parseMonthlyCardState(cardFound)
	if perr != nil {
		s.mu.Unlock()
		http.Error(w, perr.Error(), http.StatusUnprocessableEntity)
		return
	}
	if st.End <= int64(now) {
		s.mu.Unlock()
		http.Error(w, errMonthlyCardInactive.Error(), http.StatusConflict)
		return
	}
	updated, err := markMonthlyCardCollected(s.loginBody, keyFound, now)
	if err == nil {
		updated, _, err = addMonthlyCardDayMail(updated, keyFound, now)
	}
	if err != nil {
		s.mu.Unlock()
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		s.mu.Unlock()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, blocks, _ = splitBlk2(updated)
	delta := appendModuleDelta(nil, blocks, 17)
	delta = appendModuleDelta(delta, blocks, 10)
	s.rev = max(s.rev, nonce)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	s.mu.Unlock()
	s.log.Info("monthly card collect", "card", keyFound, "resp_bytes", len(delta))
	writeProto(w, delta)
}
