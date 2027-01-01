package offline

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	mathrand "math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 关卡奖励表（客户端「固定奖励」面板的数据源）在 /login 响应顶层 #3：
//
//	#3 → #1 → #2 → repeated #1 { #1: stageId, #2: { #1: stageId, #2 repeated itemMsg(首通), #3 repeated { #1: itemMsg, #2: float32 概率 } } }
//
// 服务端在关卡结算（PATCH /stage/{id}）时按同一张表发奖，保证「预览 = 实发」。
type stageRewardItem struct {
	ID    string
	Kind  string
	Count uint64
}

type stageDrop struct {
	Item stageRewardItem
	Prob float32
}

type stageReward struct {
	ID    string
	First []stageRewardItem
	Drops []stageDrop
}

// stageStarKeys 是 E19 抓包里 1-1 三星条件（也是 1-4 面板显示的三条：完成关卡/无人被击倒/敌人行动≤60次）。
var stageStarKeys = []string{
	"enemyActionCount_lessEq90000",
	"deathCount_eq0",
	"enemyActionCount_lessEq60",
}

func parseStageRewardItem(b []byte) (stageRewardItem, bool) {
	fs, err := pbwire.Decode(b)
	if err != nil {
		return stageRewardItem{}, false
	}
	var it stageRewardItem
	for _, f := range fs {
		switch {
		case f.Num == 1 && f.Wire == 2:
			it.ID = string(f.Data)
		case f.Num == 2 && f.Wire == 2:
			it.Kind = string(f.Data)
		case f.Num == 3 && f.Wire == 0:
			it.Count = f.Var
		}
	}
	if it.ID == "" || it.Kind == "" {
		return stageRewardItem{}, false
	}
	return it, true
}

func parseStageRewardEntry(entry []byte) (*stageReward, error) {
	id := protoStringField(entry, 1)
	if id == "" {
		return nil, errors.New("stage reward entry: stage id missing")
	}
	body := gachaBytes(entry, 2)
	fs, err := pbwire.Decode(body)
	if err != nil {
		return nil, err
	}
	r := &stageReward{ID: id}
	for _, f := range fs {
		switch {
		case f.Num == 2 && f.Wire == 2:
			if it, ok := parseStageRewardItem(f.Data); ok {
				r.First = append(r.First, it)
			}
		case f.Num == 3 && f.Wire == 2:
			sub, err := pbwire.Decode(f.Data)
			if err != nil {
				continue
			}
			var d stageDrop
			for _, s := range sub {
				switch {
				case s.Num == 1 && s.Wire == 2:
					if it, ok := parseStageRewardItem(s.Data); ok {
						d.Item = it
					}
				case s.Num == 2 && s.Wire == 5 && len(s.Fixed) == 4:
					d.Prob = math.Float32frombits(binary.LittleEndian.Uint32(s.Fixed))
				}
			}
			if d.Item.ID != "" {
				r.Drops = append(r.Drops, d)
			}
		}
	}
	return r, nil
}

// parseStageRewards 解析 /login 顶层 #3 的关卡奖励表（5450 条）。
func parseStageRewards(login []byte) (map[string]*stageReward, error) {
	top, err := pbwire.Decode(login)
	if err != nil {
		return nil, err
	}
	var table []byte
	for _, f := range top {
		if f.Num == 3 && f.Wire == 2 {
			table = f.Data
			break
		}
	}
	if len(table) == 0 {
		return nil, errors.New("login: top field 3 (stage reward table) missing")
	}
	// #3 → #1 → #2（条目块）内 repeated #1
	entries, err := pbwire.Decode(gachaBytes(gachaBytes(table, 1), 2))
	if err != nil {
		return nil, err
	}
	out := make(map[string]*stageReward, len(entries))
	for _, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		r, err := parseStageRewardEntry(e.Data)
		if err != nil {
			return nil, err
		}
		out[r.ID] = r
	}
	if len(out) == 0 {
		return nil, errors.New("login: stage reward table is empty")
	}
	return out, nil
}

func mustFields(b []byte) []pbwire.Field {
	fs, _ := pbwire.Decode(b)
	return fs
}

// stageRewardRecord 生成一条关卡奖励记录，形态同抓包里的 #1 组内记录：
// { #1: { #1: itemMsg }, #2: { #1: itemMsg } }。
func stageRewardRecord(it stageRewardItem) []byte {
	item := pbwire.AppendBytes(nil, 1, itemMsg(it.ID, it.Kind, it.Count))
	rec := pbwire.AppendBytes(nil, 1, item)
	return pbwire.AppendBytes(rec, 2, item)
}

// stackableRewards 过滤出堆叠类奖励。结算事件（GainItemEvent）里的奖励卡由客户端
// ItemInfoHelper 一律按 ItemProperties 堆叠表渲染（只读 ItemOutput.Item），实例类
// （战装/神器/装备）没有对应 ItemProperties 行，会出现 ??? 占位与 GetItemFromId 异常；
// 实例类仍写进模块 5/7/8，只是不进事件记录组。
func stackableRewards(items []stageRewardItem) []stageRewardItem {
	out := make([]stageRewardItem, 0, len(items))
	for _, it := range items {
		if it.Count == 0 || isInstanceKind(it.Kind) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// isInstanceKind 判断奖励是否为「实例类」（不进背包模块 3，各自写入专属模块）。
//   - BattleSuit → 模块 5（repeated #1 = {1: uid, 2: state}）
//   - Artifact   → 模块 7
//   - Equipment  → 模块 8（EquipmentsFieldNumber，见 StateUpdate proto）
func isInstanceKind(kind string) bool {
	switch kind {
	case "BattleSuit", "Artifact", "Equipment":
		return true
	}
	return false
}

// grantStageItemsLocked 按类型入账一批评奖：
// 非实例类走 GiveItem 进背包（模块 3）；实例类用抽卡模板 / 装备静态表造新实例写入模块 5/7/8。
// 返回新的 login、被改动的模块号集合（3 表示背包）以及奖励展示记录（records）：
// 非实例类为关卡结算记录（stageRewardRecord），实例类为抽卡记录（gachaRewardRecord，
// 带 popup 实例状态），客户端奖励弹窗只有拿到实例记录才能渲染神器/战装/装备。
func (s *Server) grantStageItemsLocked(login []byte, items []stageRewardItem, now uint64) ([]byte, map[int]bool, [][]byte, error) {
	touched := map[int]bool{}
	var records [][]byte
	var nonInstance []stageRewardItem
	suitItems, artItems, equipItems := map[string]uint64{}, map[string]uint64{}, map[string]uint64{}
	var suitOrder, artOrder, equipOrder []string
	for _, it := range items {
		if it.Count == 0 {
			continue
		}
		switch it.Kind {
		case "BattleSuit":
			if suitItems[it.ID] == 0 {
				suitOrder = append(suitOrder, it.ID)
			}
			suitItems[it.ID] += 1
		case "Artifact":
			if artItems[it.ID] == 0 {
				artOrder = append(artOrder, it.ID)
			}
			artItems[it.ID] += 1
		case "Equipment":
			if equipItems[it.ID] == 0 {
				equipOrder = append(equipOrder, it.ID)
			}
			equipItems[it.ID] += it.Count
		default:
			nonInstance = append(nonInstance, it)
		}
	}
	var err error
	for _, it := range nonInstance {
		if login, _, err = GiveItem(login, it.ID, it.Kind, int64(it.Count)); err != nil {
			return nil, nil, nil, err
		}
		touched[3] = true
		records = append(records, stageRewardRecord(it))
	}

	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, nil, nil, err
	}

	if len(suitOrder) > 0 {
		idx, _, suitModule, _ := loginModule(blocks, 5)
		if idx < 0 {
			return nil, nil, nil, errors.New("battle suit module missing")
		}
		module := append([]byte(nil), suitModule...)
		for _, id := range suitOrder {
			for n := uint64(0); n < suitItems[id]; n++ {
				rarity := s.rewardLevel(id, "BattleSuit")
				if rarity < 0 {
					rarity = 0
				}
				owned, popup, ierr := makeGachaInstance(s.gachaPlay2Body, gachaReward{id: id, kind: "BattleSuit"}, id, strconv.Itoa(rarity), now)
				if ierr != nil {
					return nil, nil, nil, ierr
				}
				module = pbwire.AppendBytes(module, 1, gachaEntry(id, owned))
				records = append(records, gachaRewardRecord(id, "BattleSuit", popup))
			}
		}
		blocks, err = setLoginModule(blocks, idx, 5, module)
		if err != nil {
			return nil, nil, nil, err
		}
		touched[5] = true
	}

	if len(artOrder) > 0 {
		_, _, rawArt, _ := loginModule(blocks, 7)
		artModule := append([]byte(nil), rawArt...)
		uids := map[string]bool{}
		for _, e := range gachaEntriesOf(artModule) {
			if uid := protoStringField(e.Data, 1); uid != "" {
				uids[uid] = true
			}
		}
		for _, id := range artOrder {
			for n := uint64(0); n < artItems[id]; n++ {
				uid, uerr := newArtifactUID(uids)
				if uerr != nil {
					return nil, nil, nil, uerr
				}
				rarity := s.rewardLevel(id, "Artifact")
				if rarity < 0 {
					rarity = 0
				}
				owned, popup, ierr := makeGachaInstance(s.gachaPlayBody, gachaReward{id: id, kind: "Artifact"}, uid, strconv.Itoa(rarity), now)
				if ierr != nil {
					return nil, nil, nil, ierr
				}
				artModule = pbwire.AppendBytes(artModule, 1, gachaEntry(uid, owned))
				uids[uid] = true
				records = append(records, gachaRewardRecord(id, "Artifact", popup))
			}
		}
		idx, _, _, _ := loginModule(blocks, 7)
		if idx < 0 {
			return nil, nil, nil, errors.New("artifact module missing")
		}
		blocks, err = setLoginModule(blocks, idx, 7, artModule)
		if err != nil {
			return nil, nil, nil, err
		}
		touched[7] = true
	}

	if len(equipOrder) > 0 {
		idx, _, rawEquip, _ := loginModule(blocks, 8)
		if idx < 0 {
			return nil, nil, nil, errors.New("equipment module missing")
		}
		equipModule := append([]byte(nil), rawEquip...)
		uids := map[string]bool{}
		for _, e := range gachaEntriesOf(equipModule) {
			if uid := protoStringField(e.Data, 1); uid != "" {
				uids[uid] = true
			}
		}
		for _, id := range equipOrder {
			if s.equipment[id] == nil {
				return nil, nil, nil, fmt.Errorf("equipment row %s missing", id)
			}
			for n := uint64(0); n < equipItems[id]; n++ {
				uid, uerr := newEquipmentUID(uids)
				if uerr != nil {
					return nil, nil, nil, uerr
				}
				state, serr := s.newEquipmentState(id, uid, now)
				if serr != nil {
					return nil, nil, nil, serr
				}
				equipModule = pbwire.AppendBytes(equipModule, 1, gachaEntry(uid, state))
				uids[uid] = true
				popup := pbwire.AppendUvarint(append([]byte(nil), state...), 6, 1)
				records = append(records, gachaRewardRecord(id, "Equipment", popup))
			}
		}
		blocks, err = setLoginModule(blocks, idx, 8, equipModule)
		if err != nil {
			return nil, nil, nil, err
		}
		touched[8] = true
	}

	if len(touched) == 0 {
		return login, touched, records, nil
	}
	return rebuildBlk2(top, blocks), touched, records, nil
}

// stageClearedInCampaign 判断 campaign 模块里某个关卡是否已通关（#2=1 或已有星）。
func stageClearedInCampaign(campaign []byte, stageID string) bool {
	cleared := false
	for _, group := range mustFields(campaign) {
		if group.Num != 1 || group.Wire != 2 {
			continue
		}
		for _, g := range mustFields(group.Data) {
			if g.Num != 2 || g.Wire != 2 {
				continue
			}
			for _, c := range mustFields(g.Data) {
				if c.Num != 1 || c.Wire != 2 {
					continue
				}
				for _, st := range mustFields(c.Data) {
					if st.Num != 3 || st.Wire != 2 || protoStringField(st.Data, 1) != stageID {
						continue
					}
					for _, f := range mustFields(st.Data) {
						switch {
						case f.Num == 2 && f.Wire == 0 && f.Var != 0:
							cleared = true
						case f.Num == 3 && f.Wire == 2 && len(f.Data) != 0:
							cleared = true
						}
					}
				}
			}
		}
	}
	return cleared
}

// commitStageClearLocked 结算一次通关：按关卡奖励表发首通/固定掉落，写回背包与战役进度并落盘。
// 返回 (nil, 0, nil) 表示不接管该请求（未知关卡、尚未走出教学、或非结算形态），调用方照旧走回放。
func (s *Server) commitStageClearLocked(stageID string, reqID string, rng func() float64) ([]byte, int, error) {
	if !s.cleared102 {
		return nil, 0, nil // 教学阶段仍走旧回放
	}
	rw := s.stageRewards[stageID]
	if rw == nil {
		return nil, 0, nil // 奖励表里没有该关卡：保持回放
	}
	if reqID != "" && reqID != stageID {
		return nil, 0, nil
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	campIdx, _, campaign, err := loginModule(blocks, 11)
	if err != nil || campIdx < 0 || len(campaign) == 0 {
		return nil, 0, nil // 存档里没有战役模块：保持回放
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	first := !stageClearedInCampaign(campaign, stageID)
	var firstItems []stageRewardItem
	if first {
		firstItems = append(firstItems, rw.First...)
	}
	dropItems := rollStageDrops(rw, rng)

	// 首通组与掉落组分两次发奖，各自持有的展示记录（含装备实例的 gachaRewardRecord）
	// 才能原样进到对应的 #1 结算组里；否则客户端奖励弹窗只能看到堆叠类，装备掉落不展示。
	now := uint64(time.Now().Unix())
	login := s.loginBody
	instMods := map[int]bool{}
	var firstRecords, dropRecords [][]byte
	for i, group := range [][]stageRewardItem{firstItems, dropItems} {
		if len(group) == 0 {
			continue
		}
		var records [][]byte
		var groupMods map[int]bool
		login, groupMods, records, err = s.grantStageItemsLocked(login, group, now)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		for m := range groupMods {
			instMods[m] = true
		}
		if i == 0 {
			firstRecords = records
		} else {
			dropRecords = records
		}
	}
	// 发奖后的快照重新拆块（背包模块已变）。
	if top, blocks, err = splitBlk2(login); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if campIdx, _, campaign, err = loginModule(blocks, 11); err != nil || campIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("campaign module missing")
	}
	if invIdx = findInventoryBlock(blocks); invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}

	// 战役进度：把之前「投影可知但未落进快照」的通关（如 1-2/1-3）与本次关卡一并写进模块 11。
	ids := s.clearedStageIDsLocked()
	ids = append(ids, stageID)
	newCampaign, changed := clearCampaignModule(campaign, ids...)
	if changed {
		if blocks, err = setLoginModule(blocks, campIdx, 11, newCampaign); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	// 玩家经验：按 Stages.StageExp 给 profile 模块（#6 {level, exp} / #7 阈值）加经验并升级。
	if profIdx, _, profile, perr := loginModule(blocks, 2); perr == nil && profIdx >= 0 {
		if newProfile, _, ok := s.applyProfileExp(profile, s.stageExp[stageID]); ok {
			if blocks, err = setLoginModule(blocks, profIdx, 2, newProfile); err != nil {
				return nil, http.StatusInternalServerError, err
			}
		}
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	erosChanged := false
	if synced, b2, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated = synced
		blocks = b2
		erosChanged = true
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	s.cleared = true
	if s.stageStars == nil {
		s.stageStars = map[string]int{}
	}
	story := isStoryStage(stageID)
	if story {
		s.stageStars[stageID] = 0 // 剧情关已清但无星（扫荡只认 3 星战斗关）
	} else {
		s.stageStars[stageID] = stageClearStars
	}
	if stageID == stage102ID {
		s.cleared102 = true
	}
	if stageID == stage103ID {
		s.cleared103 = true
	}
	s.saveProgressLocked()

	// 响应 delta：首通组 + 固定掉落组（均含实例类记录）+ 星标组 + 背包模块 + 战役模块 + 修订号。
	delta := []byte(nil)
	if len(firstRecords) > 0 {
		delta = pbwire.AppendBytes(delta, 1, rewardRecordGroup(firstRecords, "first_time"))
	}
	if len(dropRecords) > 0 {
		delta = pbwire.AppendBytes(delta, 1, rewardRecordGroup(dropRecords, ""))
	}
	if !story {
		stars := []byte(nil)
		for _, k := range stageStarKeys {
			stars = pbwire.AppendBytes(stars, 1, []byte("Star_"+k))
		}
		delta = pbwire.AppendBytes(delta, 1, pbwire.AppendBytes(nil, 8, stars))
	}
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	if campIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 11, mustModule(blocks, campIdx, 11)))
	}
	if profIdx, _, _, perr := loginModule(blocks, 2); perr == nil && profIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 2, mustModule(blocks, profIdx, 2)))
	}
	delta = appendInstanceModules(delta, blocks, instMods)
	if erosChanged {
		delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// appendInstanceModules 把本次发奖改动的实例模块（BattleSuits 5 / Artifacts 7 / Equipments 8）
// 追加进 delta 的 #2 模块区，客户端才会立刻看到新实例。
func appendInstanceModules(delta []byte, blocks []pbwire.Field, instMods map[int]bool) []byte {
	for _, m := range []int{5, 7, 8} {
		if !instMods[m] {
			continue
		}
		if idx, _, _, err := loginModule(blocks, m); err == nil && idx >= 0 {
			delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, m, mustModule(blocks, idx, m)))
		}
	}
	return delta
}

// rollStageDrops 按掉落概率表掷点（每条独立判定）。离线服对装备类实例保底：
// 本次掷点没有任何 Equipment 条目命中时，按表内 Equipment 条目的概率加权补抽
// 1 条（概率全 0 时均匀取首条），保证装备关卡每次结算/扫荡都有装备掉落。
func rollStageDrops(rw *stageReward, rng func() float64) []stageRewardItem {
	var out []stageRewardItem
	equipped := false
	for _, d := range rw.Drops {
		if d.Item.Count == 0 {
			continue
		}
		if d.Prob >= 1 || rng() < float64(d.Prob) {
			out = append(out, d.Item)
			if d.Item.Kind == "Equipment" {
				equipped = true
			}
		}
	}
	if !equipped {
		if d, ok := pickEquipmentDrop(rw, rng); ok {
			out = append(out, d.Item)
		}
	}
	return out
}

// pickEquipmentDrop 在掉落表里挑一条 Equipment 掉落作为保底：按 Prob 加权抽取，
// 概率全为 0/负时均匀抽取。
func pickEquipmentDrop(rw *stageReward, rng func() float64) (stageDrop, bool) {
	var cands []stageDrop
	var total float64
	for _, d := range rw.Drops {
		if d.Item.Count == 0 || d.Item.Kind != "Equipment" {
			continue
		}
		cands = append(cands, d)
		if d.Prob > 0 {
			total += float64(d.Prob)
		}
	}
	if len(cands) == 0 {
		return stageDrop{}, false
	}
	if total <= 0 {
		idx := int(rng() * float64(len(cands)))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cands) {
			idx = len(cands) - 1
		}
		return cands[idx], true
	}
	roll := rng() * total
	for _, d := range cands {
		if d.Prob <= 0 {
			continue
		}
		roll -= float64(d.Prob)
		if roll < 0 {
			return d, true
		}
	}
	return cands[len(cands)-1], true
}

// stageRewardGroup 生成一个 #1 组：{ #4: { #1: rec×N, #2?: label } }。
func stageRewardGroup(items []stageRewardItem, label string) []byte {
	records := make([][]byte, 0, len(items))
	for _, it := range items {
		records = append(records, stageRewardRecord(it))
	}
	return rewardRecordGroup(records, label)
}

// rewardRecordGroup 把已编码的奖励记录（非实例=stageRewardRecord，实例=gachaRewardRecord）
// 打包成 PlayerUniversalResponse#1 的奖励组：{4: {1: repeated record, 2: label}}。
func rewardRecordGroup(records [][]byte, label string) []byte {
	grp := []byte(nil)
	for _, rec := range records {
		grp = pbwire.AppendBytes(grp, 1, rec)
	}
	if label != "" {
		grp = pbwire.AppendBytes(grp, 2, []byte(label))
	}
	return pbwire.AppendBytes(nil, 4, grp)
}

// commitStageSkipLocked 处理扫荡（POST /stage_skip）：已通关关卡按掉落表发 times 次固定掉落。
func (s *Server) commitStageSkipLocked(stageID string, times int, rng func() float64) ([]byte, int, error) {
	if times < 1 {
		times = 1
	}
	if !s.cleared102 {
		return nil, 0, nil
	}
	rw := s.stageRewards[stageID]
	if rw == nil {
		return nil, 0, nil
	}
	// 扫荡只认 3 星战斗关；剧情关记为 0 星，不进扫荡。
	if s.stageStars[stageID] != stageClearStars {
		return nil, http.StatusConflict, fmt.Errorf("stage %s not cleared", stageID)
	}
	var drops []stageRewardItem
	for i := 0; i < times; i++ {
		drops = append(drops, rollStageDrops(rw, rng)...)
	}
	login, instMods, records, err := s.grantStageItemsLocked(s.loginBody, drops, uint64(time.Now().Unix()))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	// 玩家经验：扫荡每次按 Stages.StageExp 给经验（times 次累加）。
	if profIdx, _, profile, perr := loginModule(blocks, 2); perr == nil && profIdx >= 0 {
		if newProfile, _, ok := s.applyProfileExp(profile, s.stageExp[stageID]*uint64(times)); ok {
			if blocks, err = setLoginModule(blocks, profIdx, 2, newProfile); err != nil {
				return nil, http.StatusInternalServerError, err
			}
		}
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	erosChanged := false
	if synced, b2, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated = synced
		blocks = b2
		erosChanged = true
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	delta := []byte(nil)
	if len(records) > 0 {
		delta = pbwire.AppendBytes(delta, 1, rewardRecordGroup(records, ""))
	}
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	if profIdx, _, _, perr := loginModule(blocks, 2); perr == nil && profIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 2, mustModule(blocks, profIdx, 2)))
	}
	delta = appendInstanceModules(delta, blocks, instMods)
	if erosChanged {
		delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleStageSkip 处理 POST /stage_skip：请求体 { #1 区域, #3 章节, #4 stageId, #5 times }。
func (s *Server) handleStageSkip(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	stageID := protoStringField(body, 4)
	if stageID == "" {
		stageID = protoStringField(body, 3)
	}
	if isDailyStageRequest(stageID, body) {
		s.handleDailyStage(w, r, body, stageID, true)
		return
	}
	times := 1
	for _, f := range mustFields(body) {
		if f.Num == 5 && f.Wire == 0 && f.Var > 0 {
			times = int(f.Var)
		}
	}
	s.mu.Lock()
	delta, status, err := s.commitStageSkipLocked(stageID, times, mathrand.Float64)
	s.mu.Unlock()
	switch status {
	case http.StatusOK:
		s.log.Info("stage skip settled", "stage", stageID, "times", times, "req_bytes", len(body), "resp_bytes", len(delta))
		writeProto(w, delta)
	case 0:
		// 未知关卡 / 教学期：保持旧的空响应。
		writeProto(w, nil)
	default:
		s.log.Warn("stage skip rejected", "stage", stageID, "status", status, "err", err)
		http.Error(w, err.Error(), status)
	}
}

// handleStageResult 处理 /stage/{id}：通关结算按奖励表真实发奖；其余请求沿用回放。
func (s *Server) handleStageResult(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/stage/")
	if r.Method == http.MethodPatch {
		reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if strings.HasPrefix(id, "Tower") {
			s.log.Info("tower stage result request", "stage", id, "req_bytes", len(reqBody), "req_hex", hex.EncodeToString(reqBody))
			s.mu.Lock()
			delta, status, err := s.commitTowerStageClearLocked(id, reqBody)
			s.mu.Unlock()
			if status == http.StatusOK && len(delta) > 0 {
				s.log.Info("tower stage clear settled", "stage", id, "req_bytes", len(reqBody), "resp_bytes", len(delta))
				writeProto(w, delta)
				return
			}
			if status != 0 {
				s.log.Warn("tower stage clear rejected", "stage", id, "status", status, "err", err)
				http.Error(w, err.Error(), status)
				return
			}
		}
		if isDailyStageRequest(id, reqBody) {
			s.handleDailyStage(w, r, reqBody, id, false)
			return
		}
		reqID, clearShaped := stageClearRequest(reqBody)
		if !clearShaped {
			// 剧情（AVG）关通关没有战斗统计，请求体能形如 {#1 Main, #3 id, #4{#1:1}}。
			reqID, clearShaped = stageStoryClearRequest(reqBody)
		}
		if clearShaped {
			target := id
			if target == "" {
				target = reqID
			}
			s.mu.Lock()
			_, alreadyDone := s.stageStars[guideStoryID]
			guide := target == guideStoryID && reqID == target && s.usesFreshStart() && s.cleared102 && !s.cleared103 && !alreadyDone && len(s.stageUpdateByID[target]) > 0
			if guide {
				s.syncFirstChapterLocked()
			}
			delta, status, err := s.commitStageClearLocked(target, reqID, mathrand.Float64)
			if guide && status == http.StatusOK {
				s.syncStoryFlagLocked()
			}
			s.mu.Unlock()
			if status == http.StatusOK && len(delta) > 0 {
				if guide {
					delta = withStoryTutorial(delta, s.projectTutorialDelta(s.stageUpdateByID[target]))
				}
				s.log.Info("stage clear settled", "stage", target, "req_bytes", len(reqBody), "resp_bytes", len(delta))
				writeProto(w, delta)
				return
			}
			if status != 0 {
				s.log.Warn("stage clear rejected", "stage", target, "status", status, "err", err)
				http.Error(w, err.Error(), status)
				return
			}
		}
		// 旧教学标记沿用原逻辑（非 1-3 的 PATCH 一律推进；1-3 只认同关卡的结算形态）。
		if id != stage103ID || (clearShaped && reqID == stage103ID) {
			s.mu.Lock()
			s.cleared = true
			if s.stageStars == nil {
				s.stageStars = map[string]int{}
			}
			if id == firstStoryID && clearShaped && reqID == id && s.usesFreshStart() && !s.cleared102 {
				s.stageStars[id] = 0 // 剧情无星，重登时以键存在为准。
			}
			if id == stage101ID && clearShaped && reqID == id {
				s.stageStars[id] = stageClearStars
			}
			if id == stage102ID {
				s.cleared102 = true
				s.stageStars[stage102ID] = stageClearStars
				if clearShaped && reqID == id {
					s.syncFirstChapterLocked()
				}
			}
			if id == stage103ID {
				s.cleared103 = true
				s.stageStars[stage103ID] = stageClearStars
			}
			s.mu.Unlock()
			s.saveProgress()
		}
	}
	if strings.HasPrefix(id, "DailyStage") {
		http.Error(w, "expected PATCH", http.StatusMethodNotAllowed)
		return
	}
	if b, ok := s.stageUpdateByID[id]; ok && len(b) > 0 {
		writeProto(w, s.projectTutorialDelta(b))
		return
	}
	writeProto(w, s.projectTutorialDelta(s.stageUpdateBody))
}
