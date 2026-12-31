package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const accessoryTestPool = "GachaEventA040"

func accessoryTestRewards(t *testing.T, login []byte) ([]accessoryReward, bool, bool) {
	t.Helper()
	_, _, modIdx, entries, err := loadAccessoryModule(login)
	if err != nil || modIdx < 0 {
		t.Fatalf("module 34 missing: idx=%d err=%v", modIdx, err)
	}
	ei := findAccessoryEntry(entries, accessoryTestPool)
	if ei < 0 {
		t.Fatal("GachaEventA040 entry missing")
	}
	fs, err := pbwire.Decode(gachaBytes(entries[ei].Data, 2))
	if err != nil {
		t.Fatal(err)
	}
	var out []accessoryReward
	var bonusClaimed bool
	for _, f := range fs {
		switch {
		case f.Num == 6 && f.Wire == 0:
			bonusClaimed = f.Var != 0
		case f.Num == 7 && f.Wire == 2:
			r, ok := parseAccessoryReward(f.Data)
			if !ok {
				t.Fatalf("invalid accessory reward %x", f.Data)
			}
			out = append(out, r)
		}
	}
	return out, bonusClaimed, true
}

func accessoryRewardDeltaContains(login, delta []byte, id string) bool {
	return bytes.Contains(delta, []byte(id))
}

func TestGachaAccessoryPlayDrawsEveryRewardOnce(t *testing.T) {
	s := gachaFixture(t)
	if !s.isAccessoryPoolLocked(accessoryTestPool) {
		t.Fatal("GachaEventA040 should be detected as accessory pool")
	}
	rewards, _, _ := accessoryTestRewards(t, s.loginBody)
	if len(rewards) != 10 {
		t.Fatalf("accessory rewards = %d, want 10", len(rewards))
	}
	before := map[string]uint64{}
	for _, r := range rewards {
		before[r.id] = itemCountOf(t, s.loginBody, r.id)
	}

	for i := 0; i < len(rewards); i++ {
		req := httptest.NewRequest(http.MethodPost, "/gacha_accessory/play/"+accessoryTestPool, bytes.NewReader(nil))
		rec := httptest.NewRecorder()
		s.handleGachaPlay(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("draw %d: HTTP %d body=%s", i, rec.Code, rec.Body.String())
		}
	}

	afterRewards, bonusClaimed, _ := accessoryTestRewards(t, s.loginBody)
	if bonusClaimed {
		t.Fatal("bonus must stay unclaimed until clear reward endpoint is called")
	}
	seen := map[string]int{}
	for _, r := range afterRewards {
		if !r.claimed {
			t.Fatalf("reward %s not claimed after 10 draws", r.id)
		}
		seen[r.id]++
	}
	for _, r := range rewards {
		if seen[r.id] != 1 {
			t.Fatalf("reward %s appears %d times, want 1", r.id, seen[r.id])
		}
		if got, want := itemCountOf(t, s.loginBody, r.id), before[r.id]+r.count; got != want {
			t.Fatalf("inventory %s = %d, want %d", r.id, got, want)
		}
	}

	// 11th draw should be rejected with 409.
	req := httptest.NewRequest(http.MethodPost, "/gacha_accessory/play/"+accessoryTestPool, bytes.NewReader(nil))
	rec := httptest.NewRecorder()
	s.handleGachaPlay(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("11th draw HTTP %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestGachaAccessoryClearRewardGrantsBonusOnce(t *testing.T) {
	s := gachaFixture(t)
	if _, status, err := s.commitAccessoryClearRewardLocked(accessoryTestPool); err == nil || status != http.StatusConflict {
		t.Fatalf("clear before all rewards: status=%d err=%v, want 409", status, err)
	}
	for i := 0; i < 10; i++ {
		if _, status, err := s.commitAccessoryDrawLocked(accessoryTestPool, func() float64 { return 0 }); err != nil || status != http.StatusOK {
			t.Fatalf("draw %d failed: status=%d err=%v", i, status, err)
		}
	}
	beforeBonus := itemCountOf(t, s.loginBody, "gacha_ticket_battlesuit")
	delta, status, err := s.commitAccessoryClearRewardLocked(accessoryTestPool)
	if err != nil || status != http.StatusOK {
		t.Fatalf("clear reward: status=%d err=%v", status, err)
	}
	if !accessoryRewardDeltaContains(s.loginBody, delta, "gacha_ticket_battlesuit") {
		t.Fatal("clear reward delta should mention bonus item")
	}
	if got := itemCountOf(t, s.loginBody, "gacha_ticket_battlesuit"); got != beforeBonus+20 {
		t.Fatalf("bonus ticket = %d, want %d", got, beforeBonus+20)
	}
	if _, claimed, _ := accessoryTestRewards(t, s.loginBody); !claimed {
		t.Fatal("BonusRewardClamed should be true after clear reward")
	}
	// Repeat call is idempotent and must not grant again.
	if _, status, err := s.commitAccessoryClearRewardLocked(accessoryTestPool); err != nil || status != http.StatusOK {
		t.Fatalf("repeat clear reward: status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "gacha_ticket_battlesuit"); got != beforeBonus+20 {
		t.Fatalf("bonus ticket after repeat = %d, want %d", got, beforeBonus+20)
	}
}
