package offline

import (
	"fmt"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// applyPermanentActivityTimes 把活动任务（模块 9 的 #13 活动及其 #3 轨道）与
// 签到活动（模块 15 的每个签到条目）的结束时间改为常驻时间窗，去掉客户端倒计时。
// 只改已经存在的结束时间字段：#4（活动/签到）与#5（轨道结束），开始时间与
// 其它业务字段保持原样。重复调用幂等。
func applyPermanentActivityTimes(login []byte) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	changed := false
	// 模块 9：活动任务（field13 重复事件，事件 #4=end，#3 重复轨道，#5=end）。
	if idx, _, module, merr := loginModule(blocks, 9); merr != nil {
		return login, false, merr
	} else if idx >= 0 && len(module) > 0 {
		entries, derr := pbwire.Decode(module)
		if derr != nil {
			return login, false, derr
		}
		modChanged := false
		for i, e := range entries {
			if e.Num != 13 || e.Wire != 2 {
				continue
			}
			updated, ok, aerr := normalizeActivityEvent(e.Data)
			if aerr != nil {
				return login, false, aerr
			}
			if !ok {
				continue
			}
			entries[i].Data = updated
			modChanged = true
		}
		if modChanged {
			if blocks, err = setLoginModule(blocks, idx, 9, encodeFields(entries)); err != nil {
				return login, false, err
			}
			changed = true
		}
	}
	// 模块 15：签到条目 {1:key, 2:sign-in}，签到 #4=end。
	if idx, _, module, merr := loginModule(blocks, 15); merr != nil {
		return login, false, merr
	} else if idx >= 0 && len(module) > 0 {
		entries, derr := pbwire.Decode(module)
		if derr != nil {
			return login, false, derr
		}
		modChanged := false
		for i, e := range entries {
			if e.Num != 1 || e.Wire != 2 {
				continue
			}
			updated, ok, aerr := normalizeSignInEntry(e.Data)
			if aerr != nil {
				return login, false, aerr
			}
			if !ok {
				continue
			}
			entries[i].Data = updated
			modChanged = true
		}
		if modChanged {
			if blocks, err = setLoginModule(blocks, idx, 15, encodeFields(entries)); err != nil {
				return login, false, err
			}
			changed = true
		}
	}
	if !changed {
		return login, false, nil
	}
	return rebuildBlk2(top, blocks), true, nil
}

func normalizeActivityEvent(event []byte) ([]byte, bool, error) {
	fields, err := pbwire.Decode(event)
	if err != nil {
		return nil, false, fmt.Errorf("activity event: %w", err)
	}
	changed := false
	for i := range fields {
		f := &fields[i]
		if f.Num == 4 && f.Wire == 0 && f.Var != permanentPoolEnd {
			f.Var = permanentPoolEnd
			changed = true
		}
	}
	for i := range fields {
		f := &fields[i]
		if f.Num != 3 || f.Wire != 2 {
			continue
		}
		track, terr := pbwire.Decode(f.Data)
		if terr != nil {
			return nil, false, fmt.Errorf("activity track: %w", terr)
		}
		trackChanged := false
		for j := range track {
			tf := &track[j]
			if tf.Num == 5 && tf.Wire == 0 && tf.Var != permanentPoolEnd {
				tf.Var = permanentPoolEnd
				trackChanged = true
			}
		}
		if trackChanged {
			f.Data = encodeFields(track)
			changed = true
		}
	}
	if !changed {
		return event, false, nil
	}
	return encodeFields(fields), true, nil
}

func normalizeSignInEntry(entry []byte) ([]byte, bool, error) {
	fields, err := pbwire.Decode(entry)
	if err != nil {
		return nil, false, fmt.Errorf("sign-in entry: %w", err)
	}
	changed := false
	for i := range fields {
		f := &fields[i]
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		sign, serr := pbwire.Decode(f.Data)
		if serr != nil {
			return nil, false, fmt.Errorf("sign-in data: %w", serr)
		}
		signChanged := false
		for j := range sign {
			sf := &sign[j]
			if sf.Num == 4 && sf.Wire == 0 && sf.Var != permanentPoolEnd {
				sf.Var = permanentPoolEnd
				signChanged = true
			}
		}
		if signChanged {
			f.Data = encodeFields(sign)
			changed = true
		}
	}
	if !changed {
		return entry, false, nil
	}
	return encodeFields(fields), true, nil
}
