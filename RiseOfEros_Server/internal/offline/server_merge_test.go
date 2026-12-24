package offline

import (
	"os"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// loginMods 把 /login 快照的 #2 拆成 模块号 → 模块块 的映射（模块号 = 块内首字段编号）。
func loginMods(t *testing.T, login []byte) map[int][]byte {
	t.Helper()
	_, blk2, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]byte{}
	for _, f := range blk2 {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		fs, err := pbwire.Decode(f.Data)
		if err != nil || len(fs) == 0 {
			t.Fatal("bad snapshot chunk")
		}
		out[fs[0].Num] = f.Data
	}
	return out
}

// deltaMods 把一份「玩家模块增量」响应拆成 模块号 → 模块块。
func deltaMods(t *testing.T, d []byte) map[int][]byte {
	t.Helper()
	fs, err := pbwire.Decode(d)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]byte{}
	for _, f := range fs {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		inner, err := pbwire.Decode(f.Data)
		if err != nil || len(inner) == 0 {
			t.Fatal("bad delta chunk")
		}
		out[inner[0].Num] = f.Data
	}
	return out
}

// TestMergeLoginModules 用 data/replay 下的真实抓包校验：解锁/播放增量并入登录快照后，
// 每个同号模块都被增量整块替换，且重复合并结果不变（幂等）。缺数据时跳过（CI 无 data 目录）。
func TestMergeLoginModules(t *testing.T) {
	login, err := os.ReadFile("../../data/replay/login.proto")
	if err != nil || len(login) == 0 {
		t.Skip("data/replay/login.proto 缺失，跳过")
	}
	for _, name := range []string{"character_unlock.proto", "character_eros_play.proto"} {
		delta, err := os.ReadFile("../../data/replay/" + name)
		if err != nil || len(delta) == 0 {
			t.Skipf("data/replay/%s 缺失，跳过", name)
		}
		merged, err := mergeLoginModules(login, delta)
		if err != nil {
			t.Fatal(err)
		}
		lm := loginMods(t, login)
		um := deltaMods(t, delta)
		mm := loginMods(t, merged)
		t.Logf("%s: login mods=%d delta mods=%d merged mods=%d len %d->%d",
			name, len(lm), len(um), len(mm), len(login), len(merged))
		for id, d := range um {
			if id == 3 {
				// 背包模块（#3）走并集合并，保留 GM 发放/已获得的数量，单独校验。
				continue
			}
			if string(mm[id]) != string(d) {
				t.Fatalf("%s: 模块 %d 未被增量替换", name, id)
			}
		}
		if d3, ok := um[3]; ok {
			mergedEntries, ok := parseInvEntries(mm[3])
			if !ok {
				t.Fatalf("%s: 合并后缺背包模块", name)
			}
			got := map[string]uint64{}
			for _, e := range mergedEntries {
				if e.Num == 1 && e.Wire == 2 {
					got[invEntryID(e.Data)] = invEntryCount(e.Data)
				}
			}
			deltaEntries, _ := parseInvEntries(d3)
			for _, e := range deltaEntries {
				if e.Num != 1 || e.Wire != 2 {
					continue
				}
				id := invEntryID(e.Data)
				if got[id] < invEntryCount(e.Data) {
					t.Fatalf("%s: 背包条目 %s 数量被冲掉", name, id)
				}
			}
		}
		top, _, _ := splitBlk2(merged)
		if len(top) != 3 || top[0].Num != 1 || len(top[0].Data) == 0 || top[0].Data[0] != 'j' {
			t.Fatalf("%s: 顶层字段被破坏", name)
		}
		again, _ := mergeLoginModules(merged, delta)
		if string(again) != string(merged) {
			t.Fatalf("%s: 重复合并结果不一致", name)
		}
	}
}
