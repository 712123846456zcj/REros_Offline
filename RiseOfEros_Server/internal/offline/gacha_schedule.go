package offline

import (
	"fmt"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 常驻卡池使用的时间窗：与 GachaResident / GachaResidentArtifact 原始快照一致
// （2023-03-01 07:00:00 UTC 起，2030-07-26 前结束），客户端据此不显示倒计时。
const (
	permanentPoolStart uint64 = 1677639600
	permanentPoolEnd   uint64 = 1911265140
)

// encodeGachaPoolDuration 编码卡池 #2 Duration：{1: start, 2: end}。
func encodeGachaPoolDuration(start, end uint64) []byte {
	out := pbwire.AppendUvarint(nil, 1, start)
	return pbwire.AppendUvarint(out, 2, end)
}

// poolDurationMatches 判断 Duration 消息是否已是目标起止时间。
func poolDurationMatches(data []byte, start, end uint64) bool {
	var gotStart, gotEnd uint64
	fs, err := pbwire.Decode(data)
	if err != nil {
		return false
	}
	for _, f := range fs {
		if f.Wire != 0 {
			continue
		}
		switch f.Num {
		case 1:
			gotStart = f.Var
		case 2:
			gotEnd = f.Var
		}
	}
	return gotStart == start && gotEnd == end
}

// normalizePoolDuration 把单个池的 #2 Duration 重写为常驻时间窗。
// 没有 #2 字段的池保持原样（视为原本即无倒计时）；已经匹配时返回 changed=false。
func normalizePoolDuration(poolID string, pool []byte) ([]byte, bool, error) {
	fs, err := pbwire.Decode(pool)
	if err != nil {
		return nil, false, fmt.Errorf("pool %s: %w", poolID, err)
	}
	found := false
	for _, f := range fs {
		if f.Num == 2 && f.Wire == 2 {
			found = true
			if poolDurationMatches(f.Data, permanentPoolStart, permanentPoolEnd) {
				return pool, false, nil
			}
			break
		}
	}
	if !found {
		return pool, false, nil
	}
	dur := encodeGachaPoolDuration(permanentPoolStart, permanentPoolEnd)
	updated, ok := pbwire.ReplaceBytes(pool, 2, dur)
	if !ok {
		return nil, false, fmt.Errorf("pool %s: replace duration failed", poolID)
	}
	return updated, true, nil
}

// applyPermanentPoolTimes 将登录快照中所有卡池（模块 6 角色/神器/配件，模块 34
// GachaEventA040 配件池）的开放时间改为常驻时间窗。幂等。
func applyPermanentPoolTimes(login []byte) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	changed := false
	for _, mod := range []int{6, 34} {
		idx, _, module, merr := loginModule(blocks, mod)
		if merr != nil {
			return login, false, merr
		}
		if idx < 0 || len(module) == 0 {
			continue
		}
		entries, derr := pbwire.Decode(module)
		if derr != nil {
			return login, false, derr
		}
		modChanged := false
		for i, e := range entries {
			if e.Num != 1 || e.Wire != 2 {
				continue
			}
			poolID := protoStringField(e.Data, 1)
			pool := gachaBytes(e.Data, 2)
			if len(pool) == 0 {
				continue
			}
			updated, ok, perr := normalizePoolDuration(poolID, pool)
			if perr != nil {
				return login, false, perr
			}
			if !ok {
				continue
			}
			entries[i].Data = gachaEntry(poolID, updated)
			modChanged = true
		}
		if !modChanged {
			continue
		}
		blocks, err = setLoginModule(blocks, idx, mod, encodeFields(entries))
		if err != nil {
			return login, false, err
		}
		changed = true
	}
	if !changed {
		return login, false, nil
	}
	return rebuildBlk2(top, blocks), true, nil
}
