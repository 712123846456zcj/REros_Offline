package offline

import (
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	firstStoryID      = "MainStageAvg01A"
	stage101ID        = "MainStageEasy0101"
	stage102ID        = "MainStageEasy0102"
	stage103ID        = "MainStageEasy0103"
	stageEasyChapter1 = "MainEasy1"
	stageClearStars   = 3
)

// stageClearRequest matches the settlement shape observed in E28 (PATCH /stage/{id}):
// #1 区域 "Main" 或 "Daily"、#3 关卡 id、#4 { #1: cleared=1, #2: 战斗统计 }。
// 返回请求体里的关卡 id；非通关结算形态返回 false。
func stageClearRequest(body []byte) (string, bool) {
	region := protoStringField(body, 1)
	if region != "Main" && region != "Daily" {
		return "", false
	}
	id := protoStringField(body, 3)
	if id == "" || (region == "Daily") != strings.HasPrefix(id, "DailyStage") {
		return "", false
	}
	fields, err := pbwire.Decode(body)
	if err != nil {
		return "", false
	}
	for _, f := range fields {
		if f.Num != 4 || f.Wire != 2 {
			continue
		}
		stats, err := pbwire.Decode(f.Data)
		if err != nil {
			return "", false
		}
		var cleared, hasStats bool
		for _, stat := range stats {
			switch {
			case stat.Num == 1 && stat.Wire == 0:
				cleared = stat.Var == 1
			case stat.Num == 2 && stat.Wire == 2 && len(stat.Data) > 0:
				hasStats = true
			}
		}
		if cleared && hasStats {
			return id, true
		}
		return "", false
	}
	return "", false
}

// isStage103Clear 保留旧判定名：请求体是否为 1-3 的通关结算。
func isStage103Clear(body []byte) bool {
	id, ok := stageClearRequest(body)
	return ok && id == stage103ID
}

// projectLoginStageIDs overlays persisted clears onto the login snapshot campaign
// without mutating the stored snapshot.
func projectLoginStageIDs(login []byte, ids ...string) []byte {
	if len(ids) == 0 {
		return login
	}
	out, _ := rewriteProjectionChildren(login, 2, func(snapshot []byte) ([]byte, bool) {
		return projectCampaignClears(snapshot, ids...)
	})
	return out
}

// projectLoginCampaign overlays persisted clears without mutating the replay or
// the durable login snapshot. The campaign in login is nested one level deeper.
func projectLoginCampaign(login []byte, cleared102, cleared103 bool) []byte {
	var ids []string
	if cleared102 {
		ids = append(ids, stage102ID)
	}
	if cleared103 {
		ids = append(ids, stage103ID)
	}
	if len(ids) == 0 {
		return login
	}
	out, _ := rewriteProjectionChildren(login, 2, func(snapshot []byte) ([]byte, bool) {
		return projectCampaignClears(snapshot, ids...)
	})
	return out
}

func projectClear103(body []byte) []byte {
	out, _ := projectCampaignClears(body, stage103ID)
	return out
}

func projectCampaignClears(body []byte, ids ...string) ([]byte, bool) {
	return rewriteProjectionChildren(body, 2, func(module []byte) ([]byte, bool) {
		return rewriteProjectionChildren(module, 11, func(campaign []byte) ([]byte, bool) {
			return clearCampaignModule(campaign, ids...)
		})
	})
}

// clearCampaignModule marks the given stage ids cleared inside a campaign module
// (login 模块 11 的消息体：{ #1: group(Easy/Hard) ... })。返回是否发生变化。
// 任一难度（Easy/Hard）下任意章节都参与，章节内全部子关清完后解锁下一章。
func clearCampaignModule(campaign []byte, ids ...string) ([]byte, bool) {
	return rewriteProjectionChildren(campaign, 1, func(group []byte) ([]byte, bool) {
		out := group
		changed := false
		if len(ids) > 0 {
			if o, ok := rewriteProjectionChildren(out, 2, func(chapters []byte) ([]byte, bool) {
				return rewriteProjectionChildren(chapters, 1, func(chapter []byte) ([]byte, bool) {
					return clearChapterStages(chapter, ids)
				})
			}); ok {
				out, changed = o, true
			}
		}
		if o, ok := rewriteProjectionChildren(out, 2, unlockNextChapters); ok {
			out, changed = o, true
		}
		return out, changed
	})
}

// stageNodeCleared 判断章节里的单个子关（Stage 消息 #1 id / #2 DailyEntryCount /
// #3 stars / #4 cleared）是否已通关。战斗关清后 #4=1，剧情关清后 #2=1 且 #4=1。
func stageNodeCleared(stage []byte) bool {
	return stageVar(stage, 4) == 1 || stageVar(stage, 2) == 1
}

// chapterComplete 判断章节是否所有子关都已通关（至少有一个子关）。
func chapterComplete(chapter []byte) bool {
	fields, err := pbwire.Decode(chapter)
	if err != nil {
		return false
	}
	stages := 0
	for _, f := range fields {
		if f.Num != 3 || f.Wire != 2 {
			continue
		}
		stages++
		if !stageNodeCleared(f.Data) {
			return false
		}
	}
	return stages > 0
}

// markChapterAvailable 给章节消息补 #2 Available=1（Chapter: #1 id / #2 available /
// #3 stages / #4 starRewards / #5 totalStars）。已为 1 时返回 false。
func markChapterAvailable(chapter []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(chapter)
	if err != nil {
		return chapter, false
	}
	for i, f := range fields {
		if f.Num == 2 && f.Wire == 0 {
			if f.Var == 1 {
				return chapter, false
			}
			fields[i].Var = 1
			return encodeProjectionFields(chapter, fields), true
		}
	}
	// 原章节无 #2：插到第一个字段号 >2 的字段之前（没有则补在末尾）。
	out := make([]byte, 0, len(chapter)+2)
	inserted := false
	for _, f := range fields {
		if !inserted && f.Num > 2 {
			out = pbwire.AppendUvarint(out, 2, 1)
			inserted = true
		}
		out = appendField(out, f)
	}
	if !inserted {
		out = pbwire.AppendUvarint(out, 2, 1)
	}
	return out, true
}

// chapterOrder 拆分章节 id 尾部数字：MainEasy2 → ("MainEasy", 2)。
// 章节列表里 MainPrequel1 夹在 MainEasy1 与 MainEasy2 之间，解锁必须按同前缀编号 +1，
// 不能按列表相邻元素推（m05802 原按位置解锁会把序章当下一章）。
func chapterOrder(id string) (string, int, bool) {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	if i == 0 || i == len(id) {
		return "", 0, false
	}
	n := 0
	for _, c := range id[i:] {
		n = n*10 + int(c-'0')
	}
	return id[:i], n, true
}

// unlockNextChapters 在“章节列表”消息（repeated #1 Chapter）里，把已全清的章节的
// 同前缀下一编号 #2 Available 置 1 —— 客户端只给 Available 章节建地图节点（m05802 第 2 章空白）。
func unlockNextChapters(chapters []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(chapters)
	if err != nil {
		return chapters, false
	}
	var idxs []int
	for i, f := range fields {
		if f.Num == 1 && f.Wire == 2 {
			idxs = append(idxs, i)
		}
	}
	type chapRef struct {
		idx      int
		prefix   string
		num      int
		complete bool
	}
	refs := make([]chapRef, 0, len(idxs))
	for _, i := range idxs {
		prefix, num, ok := chapterOrder(protoStringField(fields[i].Data, 1))
		if !ok {
			continue
		}
		refs = append(refs, chapRef{idx: i, prefix: prefix, num: num, complete: chapterComplete(fields[i].Data)})
	}
	changed := false
	for _, r := range refs {
		if !r.complete {
			continue
		}
		for _, t := range refs {
			if t.prefix != r.prefix || t.num != r.num+1 {
				continue
			}
			if out, ok := markChapterAvailable(fields[t.idx].Data); ok {
				fields[t.idx].Data = out
				changed = true
			}
		}
	}
	if !changed {
		return chapters, false
	}
	return encodeProjectionFields(chapters, fields), true
}

func clearChapterStages(chapter []byte, ids []string) ([]byte, bool) {
	fields, err := pbwire.Decode(chapter)
	if err != nil {
		return chapter, false
	}
	childField := make([]int, 0, len(fields))
	for i, f := range fields {
		if f.Num == 3 && f.Wire == 2 {
			childField = append(childField, i)
		}
	}
	children := make([][]byte, len(childField))
	cleared := make([]bool, len(childField))
	var addedStars uint64
	changed := false
	for n, fi := range childField {
		stage := fields[fi].Data
		children[n] = stage
		cleared[n] = stageNodeCleared(stage)
		id := protoStringField(stage, 1)
		for _, want := range ids {
			if id != want {
				continue
			}
			out, applied, starred := clearChapterStageNode(stage)
			if applied {
				children[n] = out
				cleared[n] = true
				if starred {
					addedStars += stageClearStars
				}
				changed = true
			}
		}
	}
	// The map's guide finger follows the first uncleared node. Story (AVG) nodes
	// sitting before the furthest cleared stage are already watched, so clear them
	// too; otherwise the finger sticks on a story node the player cannot replay.
	last := -1
	for n, done := range cleared {
		if done {
			last = n
		}
	}
	for n := 0; n < last; n++ {
		if cleared[n] || !strings.Contains(protoStringField(children[n], 1), "Avg") {
			continue
		}
		if out, applied := clearStoryStage(children[n]); applied {
			children[n] = out
			changed = true
		}
	}
	if !changed {
		return chapter, false
	}
	for n, fi := range childField {
		fields[fi].Data = children[n]
	}
	updated := false
	for i, f := range fields {
		if f.Num == 5 && f.Wire == 0 {
			fields[i].Var += addedStars
			updated = true
			break
		}
	}
	if updated {
		return encodeProjectionFields(chapter, fields), true
	}
	if addedStars == 0 {
		// 只清了剧情关、章节原本也无 #5：仅写回子关，不动总星数字段。
		return encodeProjectionFields(chapter, fields), true
	}
	// 原章节没有 #5 总星数（未通关过的章节，如 MainEasy2）：按字段号升序补入。
	out := make([]byte, 0, len(chapter)+4)
	inserted := false
	for _, f := range fields {
		if !inserted && f.Num > 5 {
			out = pbwire.AppendUvarint(out, 5, addedStars)
			inserted = true
		}
		out = appendField(out, f)
	}
	if !inserted {
		out = pbwire.AppendUvarint(out, 5, addedStars)
	}
	return out, true
}

// isStoryStage 判断是否为剧情（AVG）关卡，例如 MainStageAvg01C。
func isStoryStage(id string) bool { return strings.Contains(id, "Avg") }

// clearChapterStageNode 清理章节里的一个子关：战斗关补 3 星（starred=true），
// 剧情 AVG 关只写 #2=1,#4=1（无星槽，starred=false）。
func clearChapterStageNode(stage []byte) (out []byte, applied bool, starred bool) {
	if out, applied := clearStage(stage); applied {
		return out, true, true
	}
	if !isStoryStage(protoStringField(stage, 1)) {
		return stage, false, false
	}
	out, applied = clearStoryStage(stage)
	return out, applied, false
}

// stageStoryClearRequest 匹配剧情关通关请求（15:52 日志 PATCH /stage/MainStageAvg01C，88B）：
// #1 "Main"、#2 章节、#3 关卡 id、#4 { #1: 1 }（无 #2 战斗统计）、#5 base64、#6 "[]"。
func stageStoryClearRequest(body []byte) (string, bool) {
	if len(body) == 0 || protoStringField(body, 1) != "Main" {
		return "", false
	}
	id := protoStringField(body, 3)
	if id == "" || !isStoryStage(id) {
		return "", false
	}
	fields, err := pbwire.Decode(body)
	if err != nil {
		return "", false
	}
	for _, f := range fields {
		if f.Num != 4 || f.Wire != 2 {
			continue
		}
		stats, err := pbwire.Decode(f.Data)
		if err != nil {
			return "", false
		}
		cleared := false
		for _, st := range stats {
			if st.Num == 1 && st.Wire == 0 {
				cleared = st.Var == 1
			}
			if st.Num == 2 && st.Wire == 2 && len(st.Data) > 0 {
				return "", false // 带战斗统计的是真战斗，交给 stageClearRequest
			}
		}
		if cleared {
			return id, true
		}
		return "", false
	}
	return "", false
}

// stageVar reads a varint field from a stage row; missing field reads as 0.
func stageVar(stage []byte, num int) uint64 {
	fields, err := pbwire.Decode(stage)
	if err != nil {
		return 0
	}
	for _, f := range fields {
		if f.Num == num && f.Wire == 0 {
			return f.Var
		}
	}
	return 0
}

// clearStoryStage marks a story (AVG) node cleared with the shape seen on
// MainStageAvg01A in the replay: #1 id, #2=1, #4=1 and no star slots.
func clearStoryStage(stage []byte) ([]byte, bool) {
	if stageVar(stage, 2) == 1 {
		return stage, false
	}
	fields, err := pbwire.Decode(stage)
	if err != nil {
		return stage, false
	}
	out := make([]byte, 0, len(stage)+4)
	for _, f := range fields {
		if f.Num == 2 || f.Num == 4 {
			continue
		}
		out = appendField(out, f)
	}
	out = pbwire.AppendUvarint(out, 2, 1)
	out = pbwire.AppendUvarint(out, 4, 1)
	return out, true
}

func clearStage(stage []byte) ([]byte, bool) {
	fields, _ := pbwire.Decode(stage)
	out := make([]byte, 0, len(stage)+12)
	stars := 0
	for _, f := range fields {
		switch {
		case f.Num == 2 && f.Wire == 0:
			if f.Var != 0 {
				return stage, false
			}
		case f.Num == 3 && f.Wire == 2:
			if len(f.Data) != 0 {
				return stage, false
			}
			stars++
			out = pbwire.AppendBytes(out, 3, []byte{8, 1})
		case f.Num == 4 && f.Wire == 0:
			// Replaced below with the value in the cleared battle template.
		default:
			out = appendField(out, f)
		}
	}
	if stars != stageClearStars {
		return stage, false
	}
	out = pbwire.AppendUvarint(out, 2, 1)
	out = pbwire.AppendUvarint(out, 4, 1)
	return out, true
}

func rewriteProjectionChildren(body []byte, num int, rewrite func([]byte) ([]byte, bool)) ([]byte, bool) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return body, false
	}
	changed := false
	for i, f := range fields {
		if f.Num == num && f.Wire == 2 {
			if data, ok := rewrite(f.Data); ok {
				fields[i].Data = data
				changed = true
			}
		}
	}
	if !changed {
		return body, false
	}
	return encodeProjectionFields(body, fields), true
}

func encodeProjectionFields(original []byte, fields []pbwire.Field) []byte {
	out := make([]byte, 0, len(original))
	for _, f := range fields {
		out = appendField(out, f)
	}
	return out
}
