package offline

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func poolDurationsInModule(t *testing.T, login []byte, mod int) map[string][2]uint64 {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, module, err := loginModule(blocks, mod)
	if err != nil {
		t.Fatal(err)
	}
	if idx < 0 || len(module) == 0 {
		t.Fatalf("login has no module %d", mod)
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string][2]uint64)
	for _, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		poolID := protoStringField(e.Data, 1)
		pool := gachaBytes(e.Data, 2)
		if len(pool) == 0 {
			continue
		}
		fs, derr := pbwire.Decode(pool)
		if derr != nil {
			t.Fatalf("pool %s: %v", poolID, derr)
		}
		var got [2]uint64
		for _, f := range fs {
			if f.Num != 2 || f.Wire != 2 {
				continue
			}
			dfs, dderr := pbwire.Decode(f.Data)
			if dderr != nil {
				t.Fatalf("pool %s duration: %v", poolID, dderr)
			}
			for _, df := range dfs {
				if df.Wire != 0 {
					continue
				}
				if df.Num == 1 {
					got[0] = df.Var
				} else if df.Num == 2 {
					got[1] = df.Var
				}
			}
		}
		out[poolID] = got
	}
	return out
}

func TestApplyPermanentPoolTimesAllPoolsAndIdempotent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "login.proto"))
	if err != nil {
		t.Skipf("data/replay/login.proto 缺失，跳过: %v", err)
	}
	updated, changed, err := applyPermanentPoolTimes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected replay login pools to be normalized")
	}
	mod6 := poolDurationsInModule(t, updated, 6)
	if len(mod6) != 11 {
		t.Fatalf("module 6 pools=%d, want 11", len(mod6))
	}
	for id, d := range mod6 {
		if d != [2]uint64{permanentPoolStart, permanentPoolEnd} {
			t.Fatalf("pool %s duration=%v, want permanent", id, d)
		}
	}
	mod34 := poolDurationsInModule(t, updated, 34)
	if _, ok := mod34["GachaEventA040"]; !ok {
		t.Fatalf("module 34 missing GachaEventA040, got %v", mod34)
	}
	for id, d := range mod34 {
		if d != [2]uint64{permanentPoolStart, permanentPoolEnd} {
			t.Fatalf("accessory pool %s duration=%v, want permanent", id, d)
		}
	}
	// 其它模块不受影响。
	_, before, _ := splitBlk2(raw)
	_, after, _ := splitBlk2(updated)
	findBlock := func(blocks []pbwire.Field, num int) []byte {
		for _, b := range blocks {
			if b.Num == num {
				return b.Data
			}
		}
		return nil
	}
	if !bytes.Equal(findBlock(before, 2), findBlock(after, 2)) {
		t.Fatal("module 2 changed while normalizing pool times")
	}
	// 幂等：第二次调用零改动且字节一致。
	again, changed2, err := applyPermanentPoolTimes(updated)
	if err != nil {
		t.Fatal(err)
	}
	if changed2 {
		t.Fatal("applyPermanentPoolTimes is not idempotent")
	}
	if !bytes.Equal(again, updated) {
		t.Fatal("idempotent call changed bytes")
	}
}

func TestServerLoginSnapshotHasPermanentPools(t *testing.T) {
	s := gachaFixture(t)
	for _, body := range [][]byte{s.loginBody, s.guestLoginBody} {
		if len(body) == 0 {
			t.Fatal("empty login snapshot")
		}
		for _, mod := range []int{6, 34} {
			for id, d := range poolDurationsInModule(t, body, mod) {
				if d != [2]uint64{permanentPoolStart, permanentPoolEnd} {
					t.Fatalf("module %d pool %s duration=%v, want permanent", mod, id, d)
				}
			}
		}
	}
}
