package offline

import (
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// freshProfileWithoutProgress 复刻 login_initial 回放里的 profile：无 #6（等级/经验），只有 #7 与其它普通字段。
func freshProfileWithoutProgress(need uint64) []byte {
	b := pbwire.AppendBytes(nil, 4, []byte("Player"))
	b = pbwire.AppendUvarint(b, 7, need)
	return b
}

// TestApplyProfileExpBootstrapsMissingProgress 新档 profile 缺 #6 时按 1 级 0 经验补建，#7 缺失时按 PlayerLevels 补阈值。
func TestApplyProfileExpBootstrapsMissingProgress(t *testing.T) {
	s := gachaFixture(t)
	need1 := s.expToNext(1)
	if need1 == 0 {
		t.Fatal("player_levels: Lv1 Exp missing")
	}
	mod := freshProfileWithoutProgress(need1)

	out, p, ok := s.applyProfileExp(mod, 48)
	if !ok {
		t.Fatal("applyProfileExp rejected fresh profile without #6")
	}
	if p.level != 1 || p.exp != 48 || p.need != need1 {
		t.Fatalf("progress = %+v, want level=1 exp=48 need=%d", p, need1)
	}
	got, ok := parseProfileProgress(out)
	if !ok || got != p {
		t.Fatalf("parsed = %+v ok=%v, want %+v", got, ok, p)
	}
	if protoStringField(out, 4) != "Player" {
		t.Fatal("profile: field #4 not preserved")
	}
	if n := countFields(out, 6); n != 1 {
		t.Fatalf("profile: #6 count = %d, want 1", n)
	}
	if n := countFields(out, 7); n != 1 {
		t.Fatalf("profile: #7 count = %d, want 1", n)
	}

	// 跨级：Lv1 阈值 + 32 → Lv2，按 PlayerLevels 取 Lv2 阈值。
	gain := need1 + 32
	out, p, ok = s.applyProfileExp(out, gain)
	if !ok {
		t.Fatal("applyProfileExp rejected profile after bootstrap")
	}
	if p.level != 2 || p.exp != 48+32 || p.need != s.expToNext(2) {
		t.Fatalf("progress after level up = %+v, want level=2 exp=%d need=%d", p, 48+32, s.expToNext(2))
	}
	if got, ok := parseProfileProgress(out); !ok || got != p {
		t.Fatalf("parsed after level up = %+v ok=%v", got, ok)
	}
}

// TestApplyProfileExpFillsMissingNeed 只有 #6 没有 #7 的回放档：保留等级/经验并按等级表补 #7。
func TestApplyProfileExpFillsMissingNeed(t *testing.T) {
	s := gachaFixture(t)
	body := pbwire.AppendUvarint(nil, 1, 3)
	body = pbwire.AppendUvarint(body, 2, 10)
	mod := pbwire.AppendBytes(nil, 6, body)

	out, p, ok := s.applyProfileExp(mod, 5)
	if !ok {
		t.Fatal("applyProfileExp rejected profile with #6 only")
	}
	if p.level != 3 || p.exp != 15 || p.need != s.expToNext(3) {
		t.Fatalf("progress = %+v, want level=3 exp=15 need=%d", p, s.expToNext(3))
	}
	if n := countFields(out, 7); n != 1 {
		t.Fatalf("profile: #7 count = %d, want 1", n)
	}
}

func countFields(body []byte, num int) int {
	n := 0
	for _, f := range mustFields(body) {
		if f.Num == num {
			n++
		}
	}
	return n
}
