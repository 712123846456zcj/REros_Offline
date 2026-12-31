package offline

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

type testGrowthReward struct {
	group  string
	paid   bool
	status uint64
	id     string
	kind   string
	count  uint64
}

type testGrowthFund struct {
	fundID      string
	commodityID string
	hasPaid     bool
	rewards     []testGrowthReward
}

func growthFundsForTest(t *testing.T, login []byte) []testGrowthFund {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	_, _, module, err := loginModule(blocks, growthFundModule)
	if err != nil || len(module) == 0 {
		t.Fatalf("module 51 missing: %v", err)
	}
	var out []testGrowthFund
	for _, top := range mustFields(module) {
		if top.Num != 1 || top.Wire != 2 {
			continue
		}
		ev := gachaBytes(top.Data, 2)
		for _, entry := range mustFields(ev) {
			if entry.Num != 2 || entry.Wire != 2 {
				continue
			}
			fund := gachaBytes(entry.Data, 2)
			if len(fund) == 0 {
				continue
			}
			f := testGrowthFund{
				fundID:      protoStringField(fund, 1),
				commodityID: protoStringField(fund, 5),
				hasPaid:     varintFieldOf(fund, 2) != 0,
			}
			for _, groupField := range mustFields(fund) {
				if groupField.Num != 3 || groupField.Wire != 2 {
					continue
				}
				group := gachaBytes(groupField.Data, 2)
				groupID := protoStringField(group, 1)
				for _, itemField := range mustFields(group) {
					if itemField.Wire != 2 || (itemField.Num != 2 && itemField.Num != 3) {
						continue
					}
					rewardData := gachaBytes(itemField.Data, 2)
					f.rewards = append(f.rewards, testGrowthReward{
						group:  groupID,
						paid:   itemField.Num == 3,
						status: varintFieldOf(itemField.Data, 1),
						id:     protoStringField(rewardData, 1),
						kind:   protoStringField(rewardData, 2),
						count:  varintFieldOf(rewardData, 3),
					})
				}
			}
			out = append(out, f)
		}
	}
	return out
}

func findPageIDByCommodity(raw []byte, commodityID string) string {
	for _, f := range mustFields(raw) {
		if f.Num == 4 && f.Wire == 2 && protoStringField(f.Data, 1) == commodityID {
			return protoStringField(raw, 1)
		}
	}
	for _, f := range mustFields(raw) {
		if f.Wire != 2 || len(f.Data) < 2 {
			continue
		}
		if id := findPageIDByCommodity(f.Data, commodityID); id != "" {
			return id
		}
	}
	return ""
}

func giftShopFixtureForTest(t *testing.T) *Server {
	t.Helper()
	s := shopFixture(t)
	s.partialShopsBody = convertEcoinShopSnapshot(s.partialShopsBody)
	return s
}

func shopBuyReqForTest(pageID, commodityID string) []byte {
	req := pbwire.AppendBytes(nil, 1, []byte("Shop_Test"))
	req = pbwire.AppendBytes(req, 2, []byte(pageID))
	req = pbwire.AppendBytes(req, 3, []byte(commodityID))
	return pbwire.AppendUvarint(req, 5, 1)
}

func TestGrowthFundPurchaseAndClaim(t *testing.T) {
	s := giftShopFixtureForTest(t)
	funds := growthFundsForTest(t, s.loginBody)
	var target *testGrowthFund
	for i := range funds {
		f := &funds[i]
		if f.commodityID != "" && len(f.rewards) > 0 && !f.hasPaid {
			allZero := true
			for _, rw := range f.rewards {
				if rw.status != 0 {
					allZero = false
					break
				}
			}
			if allZero {
				target = f
				break
			}
		}
	}
	if target == nil {
		t.Fatal("no fresh growth fund fixture found in replay module 51")
	}
	pageID := findPageIDByCommodity(s.partialShopsBody, target.commodityID)
	if pageID == "" {
		t.Fatalf("growth fund commodity %q page not found in shops snapshot", target.commodityID)
	}
	pageBody := findShopPageBody(s.partialShopsBody, pageID)
	rawCom := findShopCommodityRaw(pageBody, target.commodityID)
	if rawCom == nil {
		t.Fatalf("growth fund commodity %q raw not found", target.commodityID)
	}
	cost := parseShopItemMsg(gachaBytes(rawCom, 2))
	if cost.ID == "" || cost.ID == "ecoin" || cost.Kind == "Ecoin" {
		t.Fatalf("growth fund cost not converted to gem: %+v", cost)
	}

	var err error
	s.loginBody, _, err = GiveItem(s.loginBody, "gem", "Gem", 50000)
	if err != nil {
		t.Fatal(err)
	}
	beforeGem := itemCountOf(t, s.loginBody, "gem")
	req := shopBuyReqForTest(pageID, target.commodityID)
	delta, status, err := s.commitShopBuyWithNonceLocked(req, 1767225600, 100)
	if err != nil || status != http.StatusOK {
		t.Fatalf("growth fund buy status=%d err=%v", status, err)
	}
	if after := itemCountOf(t, s.loginBody, "gem"); after != beforeGem-cost.Count {
		t.Fatalf("gem after growth fund buy = %d, want %d", after, beforeGem-cost.Count)
	}
	if !deltaHasModule(delta, growthFundModule) {
		t.Fatal("growth fund buy delta missing module 51")
	}
	afterFunds := growthFundsForTest(t, s.loginBody)
	var after *testGrowthFund
	for i := range afterFunds {
		if afterFunds[i].fundID == target.fundID {
			after = &afterFunds[i]
			break
		}
	}
	if after == nil || !after.hasPaid {
		t.Fatalf("fund %s not marked paid after buy", target.fundID)
	}
	expectedGem := uint64(0)
	for _, rw := range after.rewards {
		if rw.status != 1 {
			t.Fatalf("reward %s/%s status after buy = %d, want 1", rw.group, rw.id, rw.status)
		}
		if rw.kind == "Gem" {
			expectedGem += rw.count
		}
	}
	if expectedGem == 0 {
		t.Fatal("growth fund fixture has no Gem reward to validate grant")
	}

	beforeClaimGem := itemCountOf(t, s.loginBody, "gem")
	tx, err := newItemGrant(s, s.loginBody, 1767225600)
	if err != nil {
		t.Fatal(err)
	}
	claimBody := pbwire.AppendBytes(nil, 1, []byte(target.fundID))
	if status, err = s.stageGrowthFundReward(tx, "", claimBody); err != nil || status != http.StatusOK {
		t.Fatalf("growth fund claim stage status=%d err=%v", status, err)
	}
	claimDelta, status, err := tx.commit(101)
	if err != nil || status != http.StatusOK || len(claimDelta) == 0 {
		t.Fatalf("growth fund claim commit status=%d len=%d err=%v", status, len(claimDelta), err)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeClaimGem+expectedGem {
		t.Fatalf("gem after claim = %d, want %d", got, beforeClaimGem+expectedGem)
	}
	claimedFunds := growthFundsForTest(t, s.loginBody)
	for i := range claimedFunds {
		if claimedFunds[i].fundID != target.fundID {
			continue
		}
		for _, rw := range claimedFunds[i].rewards {
			if rw.status != 2 {
				t.Fatalf("reward %s/%s status after claim = %d, want 2", rw.group, rw.id, rw.status)
			}
		}
	}

	// 重复领取幂等：不重复发奖，返回 200 空增量（带修订号）。
	beforeRepeat := itemCountOf(t, s.loginBody, "gem")
	tx, err = newItemGrant(s, s.loginBody, 1767225600)
	if err != nil {
		t.Fatal(err)
	}
	if status, err = s.stageGrowthFundReward(tx, "", claimBody); err != nil || status != http.StatusOK {
		t.Fatalf("repeat claim stage status=%d err=%v", status, err)
	}
	if _, status, err = tx.commit(102); err != nil || status != http.StatusOK {
		t.Fatalf("repeat claim commit status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeRepeat {
		t.Fatalf("repeat claim changed gem %d -> %d", beforeRepeat, got)
	}

	// 已购买后再次购买应拒绝。
	if _, status, err := s.commitShopBuyWithNonceLocked(req, 1767225600, 103); status != http.StatusConflict || err == nil {
		t.Fatalf("repeat growth fund buy status=%d err=%v, want 409", status, err)
	}
	// 畸形/未知领取请求。
	tx, _ = newItemGrant(s, s.loginBody, 1767225600)
	if status, err := s.stageGrowthFundReward(tx, "", pbwire.AppendBytes(nil, 1, nil)); status != http.StatusBadRequest || err == nil {
		t.Fatalf("empty fundId status=%d err=%v, want 400", status, err)
	}
	tx, _ = newItemGrant(s, s.loginBody, 1767225600)
	if status, err := s.stageGrowthFundReward(tx, "", pbwire.AppendBytes(nil, 1, []byte("NoSuchFund"))); status != http.StatusUnprocessableEntity || err == nil {
		t.Fatalf("unknown fundId status=%d err=%v, want 422", status, err)
	}
}

func monthlyCardRawForTest(t *testing.T, login []byte, key string) []byte {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	_, _, module, err := loginModule(blocks, 17)
	if err != nil || len(module) == 0 {
		t.Fatalf("module 17 missing: %v", err)
	}
	var card []byte
	_, _, matched, _, err := rewriteMonthlyCardModule(module, key, func(k string, value []byte) ([]byte, bool, error) {
		if k == key {
			card = append([]byte(nil), value...)
		}
		return value, false, nil
	})
	if err != nil || matched == 0 || len(card) == 0 {
		t.Fatalf("monthly card %s raw not found: err=%v matched=%d", key, err, matched)
	}
	return card
}

func resetMonthlyCardForTest(t *testing.T, s *Server, key string) {
	t.Helper()
	login, _, err := rewriteMonthlyCardWithFn(s.loginBody, key, func(k string, card []byte) ([]byte, bool, error) {
		fs, err := pbwire.Decode(card)
		if err != nil {
			return card, false, err
		}
		fs, err = setBytesInFields(fs, 2, nil)
		if err != nil {
			return card, false, err
		}
		fs, err = setVarintInFields(fs, 4, 0)
		if err != nil {
			return card, false, err
		}
		fs, err = setVarintInFields(fs, 5, 0)
		if err != nil {
			return card, false, err
		}
		return encodeFields(fs), true, nil
	})
	if err != nil {
		t.Fatalf("reset monthly card: %v", err)
	}
	s.loginBody = login
}

func TestMonthlyCardPurchaseAndDailyMail(t *testing.T) {
	s := giftShopFixtureForTest(t)
	key := "Mcard_small_1_Common01"
	if _, ok := monthlyCardKeyForCommodity(s.loginBody, key); !ok {
		t.Fatal("monthly card fixture missing from replay module 17")
	}
	resetMonthlyCardForTest(t, s, key)
	pageID := findPageIDByCommodity(s.partialShopsBody, key)
	if pageID == "" {
		t.Fatalf("monthly card commodity %q page not found", key)
	}
	pageBody := findShopPageBody(s.partialShopsBody, pageID)
	rawCom := findShopCommodityRaw(pageBody, key)
	if rawCom == nil {
		t.Fatalf("monthly card commodity %q raw not found", key)
	}
	cost := parseShopItemMsg(gachaBytes(rawCom, 2))
	if cost.ID != "gem" {
		t.Fatalf("monthly card cost not converted to gem: %+v", cost)
	}
	var err error
	s.loginBody, _, err = GiveItem(s.loginBody, "gem", "Gem", 50000)
	if err != nil {
		t.Fatal(err)
	}
	mailsBefore, err := Mails(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	beforeGem := itemCountOf(t, s.loginBody, "gem")
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
	nowUnix := uint64(now.Unix())

	req := shopBuyReqForTest(pageID, key)
	delta, status, err := s.commitShopBuyWithNonceLocked(req, nowUnix, 200)
	if err != nil || status != http.StatusOK {
		t.Fatalf("monthly card buy status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeGem-cost.Count {
		t.Fatalf("gem after monthly card buy = %d, want %d", got, beforeGem-cost.Count)
	}
	if !deltaHasModule(delta, 17) || !deltaHasModule(delta, 10) {
		t.Fatal("monthly card buy delta missing module 17 or 10")
	}
	card := monthlyCardRawForTest(t, s.loginBody, key)
	st, err := parseMonthlyCardState(card)
	if err != nil {
		t.Fatal(err)
	}
	if st.End <= int64(nowUnix) || st.Begin != int64(nowUnix) {
		t.Fatalf("monthly card duration = %d..%d, want begin=%d active", st.Begin, st.End, nowUnix)
	}
	if got := varintFieldOf(card, 5); got != nowUnix+86400 {
		t.Fatalf("monthly card NextCollectableAt = %d, want %d", got, nowUnix+86400)
	}
	mailsAfter, err := Mails(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	if len(mailsAfter) != len(mailsBefore)+1 {
		t.Fatalf("mail count after buy = %d, want %d", len(mailsAfter), len(mailsBefore)+1)
	}
	day1Key := monthlyCardMailKey(s.loginBody, key, now.Format("2006-01-02"))
	if ok, err := hasMailUniqueKey(s.loginBody, day1Key); err != nil || !ok {
		t.Fatalf("day1 monthly mail missing key=%s ok=%v err=%v", day1Key, ok, err)
	}
	// 同一天再次 ensure 幂等，次日追加一封。
	if _, changed, err := ensureMonthlyCardMails(s.loginBody, now); err != nil || changed {
		t.Fatalf("same-day ensure changed=%v err=%v, want false", changed, err)
	}
	nextDay := now.Add(24 * time.Hour)
	updated, changed, err := ensureMonthlyCardMails(s.loginBody, nextDay)
	if err != nil || !changed {
		t.Fatalf("next-day ensure changed=%v err=%v, want true", changed, err)
	}
	s.loginBody = updated
	day2Key := monthlyCardMailKey(s.loginBody, key, nextDay.Format("2006-01-02"))
	if ok, err := hasMailUniqueKey(s.loginBody, day2Key); err != nil || !ok {
		t.Fatalf("day2 monthly mail missing key=%s ok=%v err=%v", day2Key, ok, err)
	}
	mailsDay2, _ := Mails(s.loginBody)
	if len(mailsDay2) != len(mailsAfter)+1 {
		t.Fatalf("mail count after day2 = %d, want %d", len(mailsDay2), len(mailsAfter)+1)
	}

	// 手动领取接口：幂等且返回模块 17/10 增量。
	collectReq := httptest.NewRequest(http.MethodPost, "/monthly_card/collect/"+url.PathEscape(key), nil)
	collectReq.Header.Set("Nonce", "201")
	rr := httptest.NewRecorder()
	s.handleMonthlyCardCollect(rr, collectReq)
	if rr.Code != http.StatusOK {
		t.Fatalf("monthly card collect status=%d body=%s", rr.Code, rr.Body.String())
	}
	collectDelta := rr.Body.Bytes()
	if len(collectDelta) == 0 || !deltaHasModule(collectDelta, 17) || !deltaHasModule(collectDelta, 10) {
		t.Fatal("monthly card collect delta missing module 17 or 10")
	}
	mailsAfterCollect, _ := Mails(s.loginBody)
	if len(mailsAfterCollect) != len(mailsDay2) {
		t.Fatalf("idempotent collect added mail: %d -> %d", len(mailsDay2), len(mailsAfterCollect))
	}

	// 过期后不再补发每日邮件。
	expiredAt := now.Add(32 * 24 * time.Hour)
	beforeExpired, _ := Mails(s.loginBody)
	if _, changed, err := ensureMonthlyCardMails(s.loginBody, expiredAt); err != nil || changed {
		t.Fatalf("expired ensure changed=%v err=%v, want false", changed, err)
	}
	afterExpired, _ := Mails(s.loginBody)
	if len(beforeExpired) != len(afterExpired) {
		t.Fatalf("expired card added mail: %d -> %d", len(beforeExpired), len(afterExpired))
	}
	badReq := httptest.NewRequest(http.MethodPost, "/monthly_card/collect/NoSuchCard", nil)
	badRR := httptest.NewRecorder()
	s.handleMonthlyCardCollect(badRR, badReq)
	if badRR.Code != http.StatusNotFound {
		t.Fatalf("unknown monthly card collect status=%d, want 404", badRR.Code)
	}
}

func TestGrowthFundAllTenTiersPurchaseAndClaim(t *testing.T) {
	s := giftShopFixtureForTest(t)
	var err error
	s.loginBody, _, err = GiveItem(s.loginBody, "gem", "Gem", 200000)
	if err != nil {
		t.Fatal(err)
	}
	funds := growthFundsForTest(t, s.loginBody)
	if len(funds) != 10 {
		t.Fatalf("growth fund tiers = %d, want 10", len(funds))
	}
	counts := map[string]int{}
	nonce := uint64(200)
	for _, fund := range funds {
		if fund.commodityID == "" || len(fund.rewards) == 0 {
			t.Fatalf("fund %q missing commodity or rewards", fund.fundID)
		}
		counts[fund.fundID]++
		pageID := findPageIDByCommodity(s.partialShopsBody, fund.commodityID)
		if pageID == "" {
			t.Fatalf("commodity %q page not found", fund.commodityID)
		}
		beforeGem := itemCountOf(t, s.loginBody, "gem")
		delta, status, err := s.commitShopBuyWithNonceLocked(shopBuyReqForTest(pageID, fund.commodityID), 1767225600, nonce)
		if err != nil || status != http.StatusOK {
			t.Fatalf("buy %s status=%d err=%v", fund.fundID, status, err)
		}
		nonce++
		afterBuyGem := itemCountOf(t, s.loginBody, "gem")
		if afterBuyGem > beforeGem {
			t.Fatalf("buy %s did not deduct gems: %d -> %d", fund.fundID, beforeGem, afterBuyGem)
		}
		if !deltaHasModule(delta, growthFundModule) {
			t.Fatalf("buy %s delta missing module 51", fund.fundID)
		}
		afterFunds := growthFundsForTest(t, s.loginBody)
		var bought *testGrowthFund
		for i := range afterFunds {
			if afterFunds[i].fundID == fund.fundID {
				bought = &afterFunds[i]
				break
			}
		}
		if bought == nil || !bought.hasPaid {
			t.Fatalf("fund %s not marked paid", fund.fundID)
		}
		expectedGem := uint64(0)
		for _, rw := range bought.rewards {
			if rw.status != 1 {
				t.Fatalf("fund %s reward %s/%s status=%d after buy, want 1", fund.fundID, rw.group, rw.id, rw.status)
			}
			if rw.kind == "Gem" {
				expectedGem += rw.count
			}
		}
		tx, err := newItemGrant(s, s.loginBody, 1767225600)
		if err != nil {
			t.Fatal(err)
		}
		claimBody := pbwire.AppendBytes(nil, 1, []byte(fund.fundID))
		if status, err := s.stageGrowthFundReward(tx, "", claimBody); err != nil || status != http.StatusOK {
			t.Fatalf("claim %s stage status=%d err=%v", fund.fundID, status, err)
		}
		if _, status, err := tx.commit(nonce); err != nil || status != http.StatusOK {
			t.Fatalf("claim %s commit status=%d err=%v", fund.fundID, status, err)
		}
		nonce++
		afterClaimGem := itemCountOf(t, s.loginBody, "gem")
		if afterClaimGem != afterBuyGem+expectedGem {
			t.Fatalf("fund %s gem after claim = %d, want %d", fund.fundID, afterClaimGem, afterBuyGem+expectedGem)
		}
		for _, f2 := range growthFundsForTest(t, s.loginBody) {
			if f2.fundID != fund.fundID {
				continue
			}
			for _, rw := range f2.rewards {
				if rw.status != 2 {
					t.Fatalf("fund %s reward status=%d after claim, want 2", fund.fundID, rw.status)
				}
			}
		}
	}
	easy, hard := 0, 0
	for id := range counts {
		if len(id) >= 16 && id[:16] == "GrowthFund_Main_" {
			if len(id) >= 21 && id[16:21] == "Easy_" {
				easy++
			}
			if len(id) >= 21 && id[16:21] == "Hard_" {
				hard++
			}
		}
	}
	if easy != 5 || hard != 5 {
		t.Fatalf("verified tiers Easy=%d Hard=%d, want 5/5", easy, hard)
	}
}
