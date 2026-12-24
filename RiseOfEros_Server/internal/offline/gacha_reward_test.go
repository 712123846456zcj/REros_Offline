package offline

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// gachaRewardReq 构造 POST /gacha/reward 请求：{1: eventId, 2: accuId}。
func gachaRewardReq(poolID, accuID string) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(poolID))
	return pbwire.AppendBytes(b, 2, []byte(accuID))
}

// gainItemRecords 取 delta 里 PlayerUniversalResponse.Event.GainItemEvent（字段 4）的奖励记录。
func gainItemRecords(t *testing.T, delta []byte) [][]byte {
	t.Helper()
	top := gachaBytes(delta, 1)
	grp := gachaBytes(top, 4)
	if grp == nil {
		return nil
	}
	fs, err := pbwire.Decode(grp)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]byte, 0, len(fs))
	for _, f := range fs {
		if f.Num == 1 && f.Wire == 2 {
			out = append(out, f.Data)
		}
	}
	return out
}

func TestGachaRewardClaim(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	var err error
	if s.loginBody, err = s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	}

	// 抽 10 次 313 单抽 → 累计抽数 = 10，达到 StepAccumulateDiamond50-10。
	for i := 0; i < 10; i++ {
		if _, status, err := s.commitGachaDrawLocked("GachaEvent313", "GachaEvent313Unit01", func() float64 { return 0.5 }); err != nil || status != http.StatusOK {
			t.Fatalf("draw %d: status=%d err=%v", i, status, err)
		}
	}
	before := itemCountOf(t, s.loginBody, "gem")

	// 未达到的档位：幂等 200，只刷新 gacha 模块，不发奖。
	if delta, status, err := s.commitGachaRewardLocked(gachaRewardReq("GachaEvent313", "StepAccumulateDiamond50-20")); err != nil || status != http.StatusOK {
		t.Fatalf("unreached reward status=%d err=%v, want 200", status, err)
	} else if recs := gainItemRecords(t, delta); len(recs) != 0 {
		t.Fatalf("unreached reward emitted %d gain records, want 0", len(recs))
	}
	// 不存在的档位。
	if _, status, err := s.commitGachaRewardLocked(gachaRewardReq("GachaEvent313", "nope")); err == nil || status != http.StatusBadRequest {
		t.Fatalf("unknown reward status=%d err=%v, want 400", status, err)
	}

	delta, status, err := s.commitGachaRewardLocked(gachaRewardReq("GachaEvent313", "StepAccumulateDiamond50-10"))
	if err != nil || status != http.StatusOK {
		t.Fatalf("claim status=%d err=%v", status, err)
	}
	after := itemCountOf(t, s.loginBody, "gem")
	if after != before+1000 {
		t.Fatalf("gem after claim = %d, want %d (+1000)", after, before+1000)
	}
	if recs := gainItemRecords(t, delta); len(recs) != 1 {
		t.Fatalf("delta gain-item records = %d, want 1", len(recs))
	}
	df, derr := pbwire.Decode(delta)
	if derr != nil {
		t.Fatal(derr)
	}
	mod6 := false
	for _, f := range df {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		inner, _ := pbwire.Decode(f.Data)
		for _, g := range inner {
			if g.Num == 6 {
				mod6 = true
			}
		}
	}
	if !mod6 {
		t.Fatal("delta missing gacha module")
	}
	// 状态里 Rewarded 已置 1。
	pool := poolOf(t, s.loginBody, "GachaEvent313")
	rewarded := false
	for _, f := range pool.fields {
		if f.Num != 5 || f.Wire != 2 || protoStringField(f.Data, 1) != "StepAccumulateDiamond50-10" {
			continue
		}
		fs, _ := pbwire.Decode(f.Data)
		for _, g := range fs {
			if g.Num == 3 && g.Wire == 0 && g.Var == 1 {
				rewarded = true
			}
		}
	}
	if !rewarded {
		t.Fatal("Rewarded flag not persisted")
	}
	// 重复领取：幂等 200（只刷新 gacha 模块，不发奖、不报错）。
	beforeDouble := itemCountOf(t, s.loginBody, "gem")
	ddelta, status, err := s.commitGachaRewardLocked(gachaRewardReq("GachaEvent313", "StepAccumulateDiamond50-10"))
	if err != nil || status != http.StatusOK {
		t.Fatalf("double claim status=%d err=%v, want 200", status, err)
	}
	if recs := gainItemRecords(t, ddelta); len(recs) != 0 {
		t.Fatalf("double claim emitted %d gain records, want 0", len(recs))
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != beforeDouble {
		t.Fatalf("gem after double claim = %d, want %d", got, beforeDouble)
	}
}

func TestGachaRewardRoute(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	var err error
	if s.loginBody, err = s.refreshGachaAffordable(s.loginBody); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, status, err := s.commitGachaDrawLocked("GachaEvent313", "GachaEvent313Unit01", func() float64 { return 0.5 }); err != nil || status != http.StatusOK {
			t.Fatalf("draw %d: status=%d err=%v", i, status, err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/gacha/reward", strings.NewReader(string(gachaRewardReq("GachaEvent313", "StepAccumulateDiamond50-10"))))
	rec := httptest.NewRecorder()
	s.handleGachaReward(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("POST /gacha/reward status=%d bytes=%d body=%s", rec.Code, rec.Body.Len(), rec.Body.String())
	}
}
