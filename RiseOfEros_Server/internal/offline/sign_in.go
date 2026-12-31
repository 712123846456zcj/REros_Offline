package offline

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const signInModule = 15

// 客户端规则：每日 11:00 (GMT+8) 跨日后可进行签到/补签。
var signInZone = time.FixedZone("GMT+8", 8*60*60)

type signInRecord struct {
	key         string
	id          string
	signCount   uint64
	expected    uint64
	endTime     uint64
	lastSigned  uint64
	resignable  bool
	payment     stageRewardItem
	hasPayment  bool
	rewards     []stageRewardItem
	rawData     []byte
	entryFields []pbwire.Field
	dataIndex   int
	entryPos    int
}

func signInGameDay(t time.Time) string {
	return t.In(signInZone).Add(-11 * time.Hour).Format("2006-01-02")
}

func signInDaysElapsed(lastSigned uint64, now time.Time) int {
	if lastSigned == 0 {
		return 0
	}
	last := signInGameDay(time.Unix(int64(lastSigned), 0))
	cur := signInGameDay(now)
	a, err1 := time.ParseInLocation("2006-01-02", last, signInZone)
	b, err2 := time.ParseInLocation("2006-01-02", cur, signInZone)
	if err1 != nil || err2 != nil {
		return 0
	}
	days := int(b.Sub(a) / (24 * time.Hour))
	if days < 0 {
		return 0
	}
	return days
}

func (r signInRecord) effectiveExpected(now time.Time) uint64 {
	expected := r.expected
	if days := signInDaysElapsed(r.lastSigned, now); days > 0 {
		expected += uint64(days)
	}
	if n := uint64(len(r.rewards)); n > 0 && expected > n {
		expected = n
	}
	return expected
}

func (r signInRecord) signedToday(now time.Time) bool {
	if r.lastSigned == 0 {
		return false
	}
	return signInGameDay(time.Unix(int64(r.lastSigned), 0)) == signInGameDay(now)
}

func (r signInRecord) displayID() string {
	if r.id != "" {
		return r.id
	}
	return r.key
}

func parseSignInRecord(entry []byte, entryPos int) (signInRecord, error) {
	rec := signInRecord{entryPos: entryPos}
	ef, err := pbwire.Decode(entry)
	if err != nil {
		return rec, fmt.Errorf("sign-in entry: %w", err)
	}
	rec.entryFields = ef
	for i, f := range ef {
		switch {
		case f.Num == 1 && f.Wire == 2:
			rec.key = string(f.Data)
		case f.Num == 2 && f.Wire == 2:
			rec.dataIndex = i
			rec.rawData = append([]byte(nil), f.Data...)
		}
	}
	if rec.dataIndex == 0 {
		return rec, errors.New("sign-in entry missing data")
	}
	sf, err := pbwire.Decode(rec.rawData)
	if err != nil {
		return rec, fmt.Errorf("sign-in data: %w", err)
	}
	for _, f := range sf {
		switch {
		case f.Num == 1 && f.Wire == 2:
			rec.id = string(f.Data)
		case f.Num == 2 && f.Wire == 0:
			rec.signCount = f.Var
		case f.Num == 3 && f.Wire == 0:
			rec.expected = f.Var
		case f.Num == 4 && f.Wire == 0:
			rec.endTime = f.Var
		case f.Num == 5 && f.Wire == 0:
			rec.lastSigned = f.Var
		case f.Num == 6 && f.Wire == 0:
			rec.resignable = f.Var != 0
		case f.Num == 7 && f.Wire == 2:
			if it, ok := parseStageRewardItem(f.Data); ok && it.Count > 0 {
				rec.payment = it
				rec.hasPayment = true
			}
		case f.Num == 8 && f.Wire == 2:
			sub, derr := pbwire.Decode(f.Data)
			if derr != nil {
				continue
			}
			for _, x := range sub {
				if x.Num == 1 && x.Wire == 2 {
					if it, ok := parseStageRewardItem(x.Data); ok && it.Count > 0 {
						rec.rewards = append(rec.rewards, it)
					}
				}
			}
		}
	}
	return rec, nil
}

// signInModuleRecords 解码模块 15 的所有签到条目。返回模块字段的副本与各条目的
// raw entry；调用方通过 rec.entryPos 定位并写回。
func signInModuleRecords(module []byte) ([]pbwire.Field, []signInRecord, error) {
	fields, err := pbwire.Decode(module)
	if err != nil {
		return nil, nil, err
	}
	var records []signInRecord
	for i, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		rec, rerr := parseSignInRecord(f.Data, i)
		if rerr != nil {
			return nil, nil, rerr
		}
		records = append(records, rec)
	}
	return fields, records, nil
}

func putSignInRecordData(fields []pbwire.Field, rec signInRecord, data []byte) error {
	if rec.entryPos < 0 || rec.entryPos >= len(fields) {
		return errors.New("sign-in entry position out of range")
	}
	ef, err := pbwire.Decode(fields[rec.entryPos].Data)
	if err != nil {
		return err
	}
	if rec.dataIndex <= 0 || rec.dataIndex >= len(ef) {
		return errors.New("sign-in data index out of range")
	}
	ef[rec.dataIndex].Data = data
	fields[rec.entryPos].Data = encodeFields(ef)
	return nil
}

// projectSignInModule 把 ExpectedCount 按 LastSignedAt 推进到当前游戏日，
// 并封顶为奖励条数。只修改 #3 字段，缺省时不落盘。
func projectSignInModule(module []byte, now time.Time) ([]byte, bool, error) {
	fields, records, err := signInModuleRecords(module)
	if err != nil {
		return module, false, err
	}
	changed := false
	for _, rec := range records {
		eff := rec.effectiveExpected(now)
		if eff == rec.expected {
			continue
		}
		nd, ch := setVarintField(rec.rawData, 3, eff)
		if !ch {
			continue
		}
		if err := putSignInRecordData(fields, rec, nd); err != nil {
			return module, false, err
		}
		changed = true
	}
	if !changed {
		return module, false, nil
	}
	return encodeFields(fields), true, nil
}

// projectSignInPartial 用当前登录快照的模块 15 替换静态 partial 的顶层 #2 包装块。
func projectSignInPartial(partial, login []byte, now time.Time) ([]byte, error) {
	wrapper := loginModuleBlock(login, signInModule)
	if len(wrapper) == 0 {
		return nil, errors.New("sign-in module missing from login snapshot")
	}
	wf, err := pbwire.Decode(wrapper)
	if err != nil || len(wf) == 0 || wf[0].Num != signInModule || wf[0].Wire != 2 {
		return nil, errors.New("sign-in module block malformed")
	}
	module, _, err := projectSignInModule(wf[0].Data, now)
	if err != nil {
		return nil, err
	}
	wrapper = pbwire.AppendBytes(nil, signInModule, module)
	fields, err := pbwire.Decode(partial)
	if err != nil {
		return nil, fmt.Errorf("decode sign-in partial: %w", err)
	}
	out := make([]pbwire.Field, 0, len(fields)+1)
	for _, f := range fields {
		if f.Num == 2 && f.Wire == 2 {
			inner, derr := pbwire.Decode(f.Data)
			if derr == nil && len(inner) > 0 && inner[0].Num == signInModule {
				continue
			}
		}
		out = append(out, f)
	}
	out = append(out, pbwire.Field{Num: 2, Wire: 2, Data: wrapper})
	return encodeFields(out), nil
}

func signInEventDelta(id string, it stageRewardItem) []byte {
	body := pbwire.AppendBytes(nil, 1, stageRewardRecord(it))
	body = pbwire.AppendBytes(body, 2, []byte(id))
	return pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, body))
}

func signInRewardValid(it stageRewardItem) error {
	if it.ID == "" || it.Kind == "" || it.Count == 0 {
		return errors.New("invalid sign-in reward")
	}
	if isInstanceKind(it.Kind) {
		return fmt.Errorf("unsupported sign-in instance reward %s", it.Kind)
	}
	return nil
}

// commitSignInLocked 执行一次日常签到事务：所有未在今天签过且还有可签天数的活动
// 各推进一天并发放 Rewards[SignCount]，最后写回存档并返回 PlayerUniversalResponse 增量。
func (s *Server) commitSignInLocked(now time.Time) ([]byte, int, error) {
	login := s.loginBody
	originalLogin := login
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	idx, _, module, err := loginModule(blocks, signInModule)
	if err != nil || idx < 0 {
		return nil, http.StatusInternalServerError, errors.New("sign-in module missing")
	}
	fields, records, err := signInModuleRecords(module)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var events []struct {
		id     string
		reward stageRewardItem
	}
	for _, rec := range records {
		if rec.signedToday(now) {
			continue
		}
		eff := rec.effectiveExpected(now)
		if rec.signCount >= eff || rec.signCount >= uint64(len(rec.rewards)) {
			continue
		}
		reward := rec.rewards[rec.signCount]
		if rerr := signInRewardValid(reward); rerr != nil {
			return nil, http.StatusUnprocessableEntity, rerr
		}
		login, _, err = GiveItem(login, reward.ID, reward.Kind, int64(reward.Count))
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		data := rec.rawData
		data, _ = setVarintField(data, 2, rec.signCount+1)
		data, _ = setVarintField(data, 3, eff)
		data, _ = setVarintField(data, 5, uint64(now.Unix()))
		if err := putSignInRecordData(fields, rec, data); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		events = append(events, struct {
			id     string
			reward stageRewardItem
		}{id: rec.displayID(), reward: reward})
	}
	updatedModule := encodeFields(fields)
	if len(events) > 0 {
		// GiveItem 已在 login 内改了背包，重切块避免用旧 blocks 覆盖掉奖励。
		if top, blocks, err = splitBlk2(login); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if blocks, err = setLoginModule(blocks, idx, signInModule, updatedModule); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		login = rebuildBlk2(top, blocks)
		if login, err = s.syncSignInRewardsLocked(login); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if err := s.writeLoginStateLocked(login); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		s.loginBody = login
	} else {
		// 幂等：仅刷新模块 15，不重写存档。
		if login, err = s.syncSignInRewardsLocked(login); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}

	_, updatedBlocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var delta []byte
	for _, ev := range events {
		delta = append(delta, signInEventDelta(ev.id, ev.reward)...)
	}
	if inv := findInventoryBlock(updatedBlocks); inv >= 0 {
		delta = appendModuleDelta(delta, updatedBlocks, 3)
	}
	delta = appendModuleDelta(delta, updatedBlocks, signInModule)
	if len(loginModuleBlock(login, 6)) > 0 && string(loginModuleBlock(originalLogin, 6)) != string(loginModuleBlock(login, 6)) {
		delta = appendModuleDelta(delta, updatedBlocks, 6)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// syncSignInRewardsLocked 在签到发奖后同步抽卡池余额/可负担状态。
func (s *Server) syncSignInRewardsLocked(login []byte) ([]byte, error) {
	if len(loginModuleBlock(login, 6)) == 0 {
		return login, nil
	}
	out, err := syncAllPoolBalances(login)
	if err != nil {
		return login, err
	}
	return s.refreshGachaAffordable(out)
}

// commitSignInResignLocked 执行补签：扣除该活动 #7 ResignPayment，推进一天并发放
// Rewards[SignCount]，不修改 LastSignedAt（不占用当天正常签到）。
func (s *Server) commitSignInResignLocked(id string, now time.Time) ([]byte, int, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, http.StatusBadRequest, errors.New("sign-in resign: empty signin id")
	}
	login := s.loginBody
	originalLogin := login
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	idx, _, module, err := loginModule(blocks, signInModule)
	if err != nil || idx < 0 {
		return nil, http.StatusInternalServerError, errors.New("sign-in module missing")
	}
	fields, records, err := signInModuleRecords(module)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	found := -1
	for i, rec := range records {
		if rec.id == id || rec.key == id {
			found = i
			break
		}
	}
	if found < 0 {
		return nil, http.StatusNotFound, fmt.Errorf("sign-in event %q not found", id)
	}
	rec := records[found]
	if !rec.resignable {
		return nil, http.StatusConflict, fmt.Errorf("sign-in event %q is not resignable", id)
	}
	if !rec.hasPayment || rec.payment.Count == 0 {
		return nil, http.StatusUnprocessableEntity, fmt.Errorf("sign-in event %q has no resign payment", id)
	}
	eff := rec.effectiveExpected(now)
	if rec.signCount >= eff || rec.signCount >= uint64(len(rec.rewards)) {
		return nil, http.StatusConflict, fmt.Errorf("sign-in event %q has no missed day to resign", id)
	}
	inv, err := Inventory(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	paid := false
	for _, pay := range inv {
		if pay.ID == rec.payment.ID && pay.Type == rec.payment.Kind && pay.Count >= rec.payment.Count {
			paid = true
			break
		}
	}
	if !paid {
		return nil, http.StatusPaymentRequired, fmt.Errorf("insufficient resign payment %s", rec.payment.ID)
	}
	reward := rec.rewards[rec.signCount]
	if rerr := signInRewardValid(reward); rerr != nil {
		return nil, http.StatusUnprocessableEntity, rerr
	}
	if login, _, err = GiveItem(login, rec.payment.ID, rec.payment.Kind, -int64(rec.payment.Count)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if login, _, err = GiveItem(login, reward.ID, reward.Kind, int64(reward.Count)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	data := rec.rawData
	data, _ = setVarintField(data, 2, rec.signCount+1)
	if err := putSignInRecordData(fields, rec, data); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	// GiveItem 改了背包，必须重切 blocks 再写模块 15。
	if top, blocks, err = splitBlk2(login); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if blocks, err = setLoginModule(blocks, idx, signInModule, encodeFields(fields)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	login = rebuildBlk2(top, blocks)
	if login, err = s.syncSignInRewardsLocked(login); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if err := s.writeLoginStateLocked(login); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	s.loginBody = login

	_, updatedBlocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	delta := signInEventDelta(rec.displayID(), reward)
	if findInventoryBlock(updatedBlocks) >= 0 {
		delta = appendModuleDelta(delta, updatedBlocks, 3)
	}
	delta = appendModuleDelta(delta, updatedBlocks, signInModule)
	if len(loginModuleBlock(login, 6)) > 0 && string(loginModuleBlock(originalLogin, 6)) != string(loginModuleBlock(login, 6)) {
		delta = appendModuleDelta(delta, updatedBlocks, 6)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// parseSignInResignRequest 解析 ReSignRequest：当前抓包字段为 #1 SigninId(string)；
// 兼容纯文本 body（直接把 signin id 当字符串发送）。
func parseSignInResignRequest(body []byte) (string, error) {
	if len(body) == 0 {
		return "", errors.New("empty sign-in resign request")
	}
	if fs, err := pbwire.Decode(body); err == nil {
		for _, f := range fs {
			if f.Num == 1 && f.Wire == 2 && len(f.Data) > 0 {
				return string(f.Data), nil
			}
		}
	}
	if s := strings.TrimSpace(string(body)); s != "" && !strings.ContainsAny(s, "\x00\x01\x02\x03\x04\x05\x06\x07") {
		return s, nil
	}
	return "", errors.New("signin id missing")
}

func (s *Server) handleSignIn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	_, _ = io.ReadAll(io.LimitReader(r.Body, 16<<10))
	s.mu.Lock()
	hasModule := len(loginModuleBlock(s.loginBody, signInModule)) > 0
	if hasModule {
		delta, status, err := s.commitSignInLocked(time.Now())
		s.mu.Unlock()
		if err != nil {
			s.log.Warn("sign_in sign rejected", "status", status, "err", err)
			http.Error(w, err.Error(), status)
			return
		}
		s.log.Info("sign_in sign settled", "resp_bytes", len(delta))
		writeProto(w, delta)
		return
	}
	s.mu.Unlock()
	// 旧最小夹具回退：保持原有回放行为。
	body := s.signInBody
	if len(body) == 0 {
		body = s.missionRewardBody
	}
	body = s.applyCharacterDelta(body)
	s.markSignedIn()
	s.log.Info("sign_in sign", "len", len(body))
	writeProto(w, body)
}

func (s *Server) handleSignInResign(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		http.Error(w, "invalid sign-in resign body", http.StatusBadRequest)
		return
	}
	id, perr := parseSignInResignRequest(body)
	s.mu.Lock()
	delta, status, cerr := s.commitSignInResignLocked(id, time.Now())
	s.mu.Unlock()
	if perr != nil {
		status, cerr = http.StatusBadRequest, perr
	}
	if cerr != nil {
		s.log.Warn("sign_in resign rejected", "status", status, "err", cerr, "req_hex", hex.EncodeToString(body))
		http.Error(w, cerr.Error(), status)
		return
	}
	s.log.Info("sign_in resign settled", "signin", id, "req_hex", hex.EncodeToString(body), "resp_bytes", len(delta))
	writeProto(w, delta)
}
