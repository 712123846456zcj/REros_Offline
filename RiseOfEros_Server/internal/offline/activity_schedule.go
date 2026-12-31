package offline

import (
	"fmt"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// applyPermanentActivityTimes 把活动/卡池/任务/精选蜜室外层结束时间统一改为
// 常驻时间窗，去掉客户端卡片倒计时。只修改已存在的 varint 结束字段，开始时间、
// 历史时间（如签到 LastSignedAt）和业务字段保持原样；重复调用幂等。
func applyPermanentActivityTimes(login []byte) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	changed := false
	applyModule := func(mod int, normalize func([]byte) ([]byte, bool, error)) error {
		idx, _, module, merr := loginModule(blocks, mod)
		if merr != nil {
			return merr
		}
		if idx < 0 || len(module) == 0 {
			return nil
		}
		updated, ok, nerr := normalize(module)
		if nerr != nil {
			return nerr
		}
		if !ok {
			return nil
		}
		nextBlocks, serr := setLoginModule(blocks, idx, mod, updated)
		if serr != nil {
			return serr
		}
		blocks = nextBlocks
		changed = true
		return nil
	}

	// 模块 6/34：卡池/配件池事件 #2 Duration 与顶层 #2 ExpireAt。
	if err := applyModule(6, normalizeDurationModule); err != nil {
		return login, false, err
	}
	if err := applyModule(34, normalizeDurationModule); err != nil {
		return login, false, err
	}
	// 模块 9：每日/周常 #11/#12 的 #4 EndAt，以及 #13 活动任务事件。
	if err := applyModule(9, normalizeMissionsModule); err != nil {
		return login, false, err
	}
	// 模块 15：签到条目的 #2.#4 EndTime（保留 #5 LastSignedAt）。
	if err := applyModule(15, normalizeSignInModule); err != nil {
		return login, false, err
	}
	// 模块 21：EventCampaign 的活动 EndTime 与章节 EndTime。
	if err := applyModule(21, normalizeEventCampaignModule); err != nil {
		return login, false, err
	}
	// 模块 30：BossFights 的 Duration/SendRewardTime/DisplayEndTime。
	if err := applyModule(30, normalizeBossFightsModule); err != nil {
		return login, false, err
	}
	// 模块 32：IapAccumulateEvents 事件 Duration 与顶层 ExpireAt。
	if err := applyModule(32, normalizeDurationModule); err != nil {
		return login, false, err
	}
	// 模块 41：Invitation 事件 #3 Duration 与顶层 ExpireAt。
	if err := applyModule(41, normalizeInvitationModule); err != nil {
		return login, false, err
	}
	// 模块 42：IapFirstPurchase 事件 #2 EndAt 与顶层 ExpireAt。
	if err := applyModule(42, normalizeEventEndAtModule); err != nil {
		return login, false, err
	}
	// 模块 44：Pass 事件 Duration 与任务页 NextResetAt。
	if err := applyModule(44, normalizePassModule); err != nil {
		return login, false, err
	}
	// 模块 52：IapFirstAccumulateEvents 事件 #2 ExpireAt 与顶层 ExpireAt。
	if err := applyModule(52, normalizeEventEndAtModule); err != nil {
		return login, false, err
	}
	// 模块 53：ErosSpotlight 事件 #4 Duration（房间 Begin 保持原值）。
	if err := applyModule(53, normalizeSpotlightModule); err != nil {
		return login, false, err
	}
	if !changed {
		return login, false, nil
	}
	return rebuildBlk2(top, blocks), true, nil
}

func normalizePermanentVarints(msg []byte, nums ...int) ([]byte, bool, error) {
	fields, err := pbwire.Decode(msg)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := range fields {
		f := &fields[i]
		if f.Wire != 0 {
			continue
		}
		for _, num := range nums {
			if f.Num == num && f.Var != permanentPoolEnd {
				f.Var = permanentPoolEnd
				changed = true
			}
		}
	}
	if !changed {
		return msg, false, nil
	}
	return encodeFields(fields), true, nil
}

func normalizePermanentChild(msg []byte, num int, normalize func([]byte) ([]byte, bool, error)) ([]byte, bool, error) {
	fields, err := pbwire.Decode(msg)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := range fields {
		f := &fields[i]
		if f.Num != num || f.Wire != 2 {
			continue
		}
		updated, ok, err := normalize(f.Data)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			continue
		}
		f.Data = updated
		changed = true
	}
	if !changed {
		return msg, false, nil
	}
	return encodeFields(fields), true, nil
}

func normalizePermanentMapEntries(msg []byte, entryNum int, normalize func([]byte) ([]byte, bool, error)) ([]byte, bool, error) {
	fields, err := pbwire.Decode(msg)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := range fields {
		f := &fields[i]
		if f.Num != entryNum || f.Wire != 2 {
			continue
		}
		value := gachaBytes(f.Data, 2)
		if len(value) == 0 {
			continue
		}
		updated, ok, err := normalize(value)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			continue
		}
		f.Data = replaceOrAppendBytes(f.Data, 2, updated)
		changed = true
	}
	if !changed {
		return msg, false, nil
	}
	return encodeFields(fields), true, nil
}

func normalizePermanentDuration(duration []byte) ([]byte, bool, error) {
	return normalizePermanentVarints(duration, 2)
}

func normalizeDurationEvent(event []byte) ([]byte, bool, error) {
	return normalizePermanentChild(event, 2, normalizePermanentDuration)
}

func normalizeDurationModule(module []byte) ([]byte, bool, error) {
	out, changed, err := normalizePermanentMapEntries(module, 1, normalizeDurationEvent)
	if err != nil {
		return nil, false, err
	}
	out, topChanged, err := normalizePermanentVarints(out, 2)
	return out, changed || topChanged, err
}

func normalizeMissionsModule(module []byte) ([]byte, bool, error) {
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := range entries {
		e := &entries[i]
		if e.Wire != 2 {
			continue
		}
		switch e.Num {
		case 11, 12:
			updated, ok, err := normalizePermanentVarints(e.Data, 4)
			if err != nil {
				return nil, false, fmt.Errorf("mission group %d: %w", e.Num, err)
			}
			if ok {
				e.Data = updated
				changed = true
			}
		case 13:
			updated, ok, err := normalizeActivityEvent(e.Data)
			if err != nil {
				return nil, false, err
			}
			if ok {
				e.Data = updated
				changed = true
			}
		}
	}
	if !changed {
		return module, false, nil
	}
	return encodeFields(entries), true, nil
}

func normalizeSignInModule(module []byte) ([]byte, bool, error) {
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := range entries {
		e := &entries[i]
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		updated, ok, err := normalizeSignInEntry(e.Data)
		if err != nil {
			return nil, false, err
		}
		if ok {
			e.Data = updated
			changed = true
		}
	}
	if !changed {
		return module, false, nil
	}
	return encodeFields(entries), true, nil
}

func normalizeEventCampaignEvent(event []byte) ([]byte, bool, error) {
	out, changed, err := normalizePermanentVarints(event, 2)
	if err != nil {
		return nil, false, err
	}
	out, chapterChanged, err := normalizePermanentChild(out, 3, func(chapter []byte) ([]byte, bool, error) {
		return normalizePermanentVarints(chapter, 7)
	})
	return out, changed || chapterChanged, err
}

func normalizeEventCampaignModule(module []byte) ([]byte, bool, error) {
	out, changed, err := normalizePermanentMapEntries(module, 1, normalizeEventCampaignEvent)
	if err != nil {
		return nil, false, err
	}
	out, topChanged, err := normalizePermanentVarints(out, 2)
	return out, changed || topChanged, err
}

func normalizeBossFightEvent(event []byte) ([]byte, bool, error) {
	out, changed, err := normalizeDurationEvent(event)
	if err != nil {
		return nil, false, err
	}
	out, timeChanged, err := normalizePermanentVarints(out, 18, 20)
	return out, changed || timeChanged, err
}

func normalizeBossFightsModule(module []byte) ([]byte, bool, error) {
	out, changed, err := normalizePermanentMapEntries(module, 1, normalizeBossFightEvent)
	if err != nil {
		return nil, false, err
	}
	out, topChanged, err := normalizePermanentVarints(out, 2)
	return out, changed || topChanged, err
}

func normalizeInvitationEvent(event []byte) ([]byte, bool, error) {
	return normalizePermanentChild(event, 3, normalizePermanentDuration)
}

func normalizeInvitationModule(module []byte) ([]byte, bool, error) {
	out, changed, err := normalizePermanentMapEntries(module, 1, normalizeInvitationEvent)
	if err != nil {
		return nil, false, err
	}
	out, topChanged, err := normalizePermanentVarints(out, 2)
	return out, changed || topChanged, err
}

func normalizeEventEndAtModule(module []byte) ([]byte, bool, error) {
	out, changed, err := normalizePermanentMapEntries(module, 1, func(event []byte) ([]byte, bool, error) {
		return normalizePermanentVarints(event, 2)
	})
	if err != nil {
		return nil, false, err
	}
	out, topChanged, err := normalizePermanentVarints(out, 2)
	return out, changed || topChanged, err
}

func normalizePassEvent(event []byte) ([]byte, bool, error) {
	out, changed, err := normalizeDurationEvent(event)
	if err != nil {
		return nil, false, err
	}
	out, pageChanged, err := normalizePermanentChild(out, 10, func(group []byte) ([]byte, bool, error) {
		return normalizePermanentMapEntries(group, 2, func(page []byte) ([]byte, bool, error) {
			return normalizePermanentVarints(page, 3)
		})
	})
	return out, changed || pageChanged, err
}

func normalizePassModule(module []byte) ([]byte, bool, error) {
	return normalizePermanentMapEntries(module, 1, normalizePassEvent)
}

func normalizeSpotlightEvent(event []byte) ([]byte, bool, error) {
	return normalizePermanentChild(event, 4, normalizePermanentDuration)
}

func normalizeSpotlightModule(module []byte) ([]byte, bool, error) {
	return normalizePermanentMapEntries(module, 1, normalizeSpotlightEvent)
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
