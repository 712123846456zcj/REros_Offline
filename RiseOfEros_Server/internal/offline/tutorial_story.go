package offline

import (
	"bytes"
	"github.com/eros-offline/riseofeseros/internal/pbwire"
	"slices"
)

const guideStoryID = "MainStageAvg01B"

// The fresh template predates 1-1. The tutorial can jump directly to 1-2;
// never let the next real settlement roll the client back to that template.
func (s *Server) syncFirstChapterLocked() {
	if !s.usesFreshStart() || !s.cleared102 || s.cleared103 {
		return
	}
	_, storyDone := s.stageStars[guideStoryID]
	stage := stage102ID
	if storyDone {
		stage = guideStoryID
	}
	replay := s.stageUpdateByID[stage]
	if len(replay) == 0 {
		return
	}
	ids := []string{stage101ID, stage102ID}
	if storyDone {
		ids = append(ids, guideStoryID)
	}
	login := projectLoginStageIDs(s.loginBody, ids...)
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return
	}
	idx, _, profile, err := loginModule(blocks, 2)
	if err != nil || idx < 0 {
		return
	}
	current, ok := parseProfileProgress(profile)
	for _, f := range mustFields(replay) {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		ref := gachaBytes(f.Data, 2)
		floor, valid := parseProfileProgress(ref)
		if !ok || !valid || floor.need == 0 || current.level > floor.level || (current.level == floor.level && current.exp >= floor.exp) {
			continue
		}
		updated, changed := pbwire.ReplaceBytes(profile, 6, gachaBytes(ref, 6))
		if !changed {
			return
		}
		updated, _ = setVarintField(updated, 7, floor.need)
		blocks, err = setLoginModule(blocks, idx, 2, updated)
		if err != nil {
			return
		}
		login = rebuildBlk2(top, blocks)
		break
	}
	if !bytes.Equal(login, s.loginBody) {
		if err := s.writeLoginStateLocked(login); err != nil {
			s.log.Warn("tutorial profile save failed", "err", err)
			return
		}
		s.loginBody = login
	}
	if s.stageStars[stage101ID] != stageClearStars {
		if s.stageStars == nil {
			s.stageStars = make(map[string]int)
		}
		s.stageStars[stage101ID] = stageClearStars
		s.saveProgressLocked()
	}
	if storyDone {
		s.syncStoryFlagLocked()
	}
}

func (s *Server) syncStoryFlagLocked() {
	const key = "TUTORIAL_FLAG_DATA"
	vals, _, err := decodeStorageEntries(s.storageState)
	if err != nil {
		return
	}
	flags, ok := tutorialFlagList(vals[key])
	if !ok || !slices.Contains(flags, "1-2_Result_End") || slices.Contains(flags, "AVG02_Result_End") {
		return
	}
	value, ok := encodeTutorialFlags(append(flags, "AVG02_Result_End"))
	if !ok {
		return
	}
	entry := pbwire.AppendBytes(nil, 1, []byte(key))
	entry = pbwire.AppendBytes(entry, 2, value)
	s.storageState = mergeStorage(s.storageState, pbwire.AppendBytes(nil, 1, entry))
	s.saveState(s.storageState)
}

// Keep the actual first-clear grant, inventory, account, campaign and revision.
// Only fill modules absent from the real settlement with the tutorial response.
func withStoryTutorial(delta, replay []byte) []byte {
	seen := map[int]bool{}
	var out []byte
	for _, f := range mustFields(delta) {
		if f.Num > 2 {
			continue
		}
		if f.Num == 2 {
			if fields := mustFields(f.Data); len(fields) > 0 {
				seen[fields[0].Num] = true
			}
		}
		out = appendField(out, f)
	}
	for _, f := range mustFields(replay) {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		fields := mustFields(f.Data)
		if len(fields) > 0 && !seen[fields[0].Num] {
			out = appendField(out, f)
		}
	}
	for _, f := range mustFields(delta) {
		if f.Num > 2 {
			out = appendField(out, f)
		}
	}
	return out
}
