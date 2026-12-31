package offline

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func rawReplayLogin(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if err != nil {
		t.Skipf("data/replay/login.proto 缺失，跳过: %v", err)
	}
	return b
}

// 所有带 #15 Select 的池在应用默认选择后，每个槽位都有合法当前选择；Familia 三槽不重复。
func TestApplyDefaultGachaSelections(t *testing.T) {
	raw := rawReplayLogin(t)
	out, changed, err := applyDefaultGachaSelections(raw)
	if err != nil {
		t.Fatalf("apply defaults: %v", err)
	}
	if !changed {
		t.Fatal("expected raw replay login to gain default selections")
	}
	pools, err := parseGachaPools(out)
	if err != nil {
		t.Fatalf("parse pools: %v", err)
	}
	selectPools := []string{"GachaEvent313", "GachaEventFamilia", "GachaEvent312", "GachaEvent314", "GachaEvent316"}
	for _, id := range selectPools {
		p := pools[id]
		if p == nil || p.selectAt < 0 {
			t.Fatalf("pool %s missing select info", id)
		}
		for _, slot := range p.selectSlots {
			sel, ok := p.selection(slot)
			if !ok {
				t.Fatalf("pool %s slot %s has no default selection", id, slot)
			}
			valid := false
			for _, o := range p.selectOptions {
				if o.id == sel.id {
					valid = true
					break
				}
			}
			if !valid {
				t.Fatalf("pool %s slot %s default %q not in select options", id, slot, sel.id)
			}
		}
		if len(p.selectCur) != len(p.selectSlots) {
			t.Fatalf("pool %s selections=%d slots=%d", id, len(p.selectCur), len(p.selectSlots))
		}
		if id == "GachaEvent313" {
			if sel, _ := p.selection("SelectPool_Placeholder_Goddess313"); sel.id != "suit_Fen_9" {
				t.Fatalf("313 default=%q, want suit_Fen_9", sel.id)
			}
		}
	}
	fp := pools["GachaEventFamilia"]
	seen := map[string]bool{}
	for _, sel := range fp.selectCur {
		if seen[sel.id] {
			t.Fatalf("familia default reuses %q", sel.id)
		}
		seen[sel.id] = true
	}
	if len(seen) != 3 {
		t.Fatalf("familia defaults=%d distinct, want 3", len(seen))
	}

	out2, changed2, err := applyDefaultGachaSelections(out)
	if err != nil {
		t.Fatalf("apply defaults second time: %v", err)
	}
	if changed2 || !bytes.Equal(out, out2) {
		t.Fatal("applyDefaultGachaSelections is not idempotent")
	}
}

// 玩家改选后重新套用默认选择不会覆盖，仍能再次改选。
func TestDefaultSelectionsPreservePlayerReselect(t *testing.T) {
	s := gachaFixture(t)
	giveAllGachaCurrency(t, s)
	// New() 已给 313 填默认 suit_Fen_9。
	p := poolOf(t, s.loginBody, "GachaEvent313")
	if sel, ok := p.selection("SelectPool_Placeholder_Goddess313"); !ok || sel.id != "suit_Fen_9" {
		t.Fatalf("fixture default=%+v ok=%v, want suit_Fen_9", sel, ok)
	}
	req := gachaSelectReq("GachaEvent313", [][2]string{{"SelectPool_Placeholder_Goddess313", "suit_Keleira_6"}})
	if _, status, err := s.commitGachaSelectLocked(req); err != nil || status != http.StatusOK {
		t.Fatalf("reselect: status=%d err=%v", status, err)
	}
	next, changed, err := applyDefaultGachaSelections(s.loginBody)
	if err != nil {
		t.Fatalf("apply defaults after reselect: %v", err)
	}
	if changed {
		t.Fatal("defaults overwrote existing selection")
	}
	after := poolOf(t, next, "GachaEvent313")
	if sel, _ := after.selection("SelectPool_Placeholder_Goddess313"); sel.id != "suit_Keleira_6" {
		t.Fatalf("selection after defaults=%q, want suit_Keleira_6", sel.id)
	}
}
