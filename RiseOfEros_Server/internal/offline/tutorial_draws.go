package offline

import (
	"bytes"
	"fmt"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func tutorialModule(delta []byte, num int) []byte {
	for _, f := range mustFields(delta) {
		if f.Num == 2 && f.Wire == 2 {
			if m := gachaBytes(f.Data, num); m != nil {
				return m
			}
		}
	}
	return nil
}

// The client gates the tutorial on achievement 1, not the profile counter.
// Keep the player's own entry (including its claim bit), never import the replay list.
func guideAchievementFloor(module []byte, floor uint64) ([]byte, bool, error) {
	fields, err := pbwire.Decode(module)
	if err != nil {
		return module, false, err
	}
	idx := -1
	for i, f := range fields {
		if f.Num != 1 || f.Wire != 2 || protoStringField(f.Data, 1) != "1" {
			continue
		}
		if idx >= 0 {
			return module, false, nil
		}
		idx = i
	}
	if idx < 0 {
		return module, false, nil
	}
	entry := fields[idx].Data
	condition := gachaBytes(entry, 7)
	if protoStringField(entry, 2) != "NewbieTutorial" || protoStringField(condition, 1) != "GachaPlay" || stageVar(condition, 2) != 1 {
		return module, false, nil
	}
	if stageVar(entry, 9) >= floor && stageVar(entry, 14) != 0 {
		return module, false, nil
	}
	var ok bool
	if stageVar(entry, 9) < floor {
		entry, ok = setVarintField(entry, 9, floor)
		if !ok {
			return module, false, fmt.Errorf("invalid tutorial achievement progress")
		}
	}
	if stageVar(entry, 14) == 0 {
		entry, ok = setVarintField(entry, 14, 1)
		if !ok {
			return module, false, fmt.Errorf("invalid tutorial achievement completion")
		}
	}
	fields[idx].Data = entry
	return encodeFields(fields), true, nil
}

// The tutorial replays are full snapshots. Import only the two awards,
// formation and counter floors, never the recorded wallet or other teams.
func (s *Server) syncGuideDrawsLocked(team bool) error {
	if !s.usesFreshStart() || s.gachaCount < 1 || s.cleared103 {
		return nil
	}
	step := min(s.gachaCount, 2)
	floor := uint64(step)
	if step == 2 && team {
		step = 3
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return err
	}
	// The two tutorial deltas report profile #14.#4 = 1, then 2. Older
	// saves can have all rewards and a completed team but no profile count.
	idx, _, profile, err := loginModule(blocks, 2)
	if err != nil || idx < 0 {
		return fmt.Errorf("missing tutorial profile")
	}
	counts := gachaBytes(profile, 14)
	needCount := stageVar(counts, 4) < floor
	if needCount {
		updated, ok := setVarintField(counts, 4, floor)
		if !ok {
			return fmt.Errorf("invalid tutorial profile counts")
		}
		profile, ok = pbwire.ReplaceBytes(profile, 14, updated)
		if !ok {
			return fmt.Errorf("missing tutorial profile counts")
		}
		blocks, err = setLoginModule(blocks, idx, 2, profile)
		if err != nil {
			return err
		}
	}
	idx, _, achievements, err := loginModule(blocks, achievementModule)
	if err != nil {
		return err
	}
	needAchievement := false
	if idx >= 0 {
		achievements, needAchievement, err = guideAchievementFloor(achievements, floor)
		if err != nil {
			return err
		}
		if needAchievement {
			blocks, err = setLoginModule(blocks, idx, achievementModule, achievements)
			if err != nil {
				return err
			}
		}
	}
	if s.guideStep >= step {
		if needCount || needAchievement {
			return s.writeLoginStateLocked(rebuildBlk2(top, blocks))
		}
		return nil
	}
	for _, award := range []struct {
		mod    int
		replay []byte
		item   string
	}{{7, s.gachaPlayBody, "artifact_Uni_SSR_1"}, {5, s.gachaPlay2Body, "suit_Kart_1"}} {
		if award.mod == 5 && step < 2 {
			break
		}
		idx, _, current, err := loginModule(blocks, award.mod)
		if err != nil || idx < 0 {
			return fmt.Errorf("missing tutorial module %d", award.mod)
		}
		var entry []byte
		for _, f := range mustFields(tutorialModule(award.replay, award.mod)) {
			if f.Num == 1 && f.Wire == 2 && protoStringField(gachaBytes(f.Data, 2), 2) == award.item {
				entry = f.Data
				break
			}
		}
		uid := protoStringField(entry, 1)
		if uid == "" {
			return fmt.Errorf("missing tutorial award %s", award.item)
		}
		exists := false
		for _, f := range mustFields(current) {
			if f.Num == 1 && f.Wire == 2 && protoStringField(f.Data, 1) == uid {
				exists = true
				break
			}
		}
		if !exists {
			blocks, err = setLoginModule(blocks, idx, award.mod, pbwire.AppendBytes(bytes.Clone(current), 1, entry))
			if err != nil {
				return err
			}
		}
	}
	if step == 3 {
		idx, _, current, err := loginModule(blocks, 4)
		if err != nil || idx < 0 {
			return fmt.Errorf("missing team module")
		}
		original := gachaBytes(gachaBytes(loginModuleBlock(s.offlineStarterLogin, 4), 4), 1)
		first := gachaBytes(tutorialModule(s.teamSetEasy0102Body, 4), 1)
		if len(first) > 0 && len(original) > 0 && bytes.Equal(original, gachaBytes(current, 1)) {
			fields := mustFields(current)
			for i, f := range fields {
				if f.Num == 1 && f.Wire == 2 {
					fields[i].Data = first
					break
				}
			}
			blocks, err = setLoginModule(blocks, idx, 4, encodeFields(fields))
			if err != nil {
				return err
			}
		}
	}
	idx, _, pools, err := loginModule(blocks, 6)
	if err != nil || idx < 0 {
		return fmt.Errorf("missing pool module")
	}
	fields := mustFields(pools)
	for i, f := range fields {
		if f.Num != 1 || f.Wire != 2 || protoStringField(f.Data, 1) != residentPool {
			continue
		}
		body := gachaBytes(f.Data, 2)
		p, err := parseGachaPool(residentPool, body)
		if err != nil {
			return err
		}
		if p.draws < floor {
			body, _ = setVarintField(body, 6, floor)
		}
		if p.counter < floor && p.counterAt >= 0 {
			body, _ = pbwire.ReplaceBytes(body, 10, []byte(fmt.Sprintf("%s:%d", residentPool, floor)))
		}
		fields[i].Data = gachaEntry(residentPool, body)
	}
	blocks, err = setLoginModule(blocks, idx, 6, encodeFields(fields))
	if err != nil {
		return err
	}
	login, err := s.refreshGachaAffordable(rebuildBlk2(top, blocks))
	if err != nil {
		return err
	}
	if err = s.writeLoginStateLocked(login); err != nil {
		return err
	}
	s.guideStep = step
	return nil
}

// ensureTutorialAwardLocked imports one tutorial gacha award into its login
// module when the UID is not present yet. The 1-2 tutorial team replay
// references suit_Kart_1 even when the player has not gone through the two
// tutorial draws yet; the client resolves every team suit through its login
// battle-suit pack and throws KeyNotFoundException when the suit is absent.
func (s *Server) ensureTutorialAwardLocked(mod int, replay []byte, item string) error {
	if len(replay) == 0 {
		return nil
	}
	var entry []byte
	for _, f := range mustFields(tutorialModule(replay, mod)) {
		if f.Num == 1 && f.Wire == 2 && protoStringField(gachaBytes(f.Data, 2), 2) == item {
			entry = f.Data
			break
		}
	}
	uid := protoStringField(entry, 1)
	if uid == "" {
		return fmt.Errorf("missing tutorial award %s", item)
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return err
	}
	idx, _, current, err := loginModule(blocks, mod)
	if err != nil || idx < 0 {
		return fmt.Errorf("missing tutorial module %d", mod)
	}
	for _, f := range mustFields(current) {
		if f.Num == 1 && f.Wire == 2 && protoStringField(f.Data, 1) == uid {
			return nil
		}
	}
	blocks, err = setLoginModule(blocks, idx, mod, pbwire.AppendBytes(bytes.Clone(current), 1, entry))
	if err != nil {
		return err
	}
	return s.writeLoginStateLocked(rebuildBlk2(top, blocks))
}
