package offline

import (
	"encoding/csv"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 玩家档案（profile）与等级/经验：
//
//   - profile 模块（模块号 2）里的 `#6` = `{ #1: level, #2: 本级已积累经验 }`，
//     `#7` = 升到下一级所需经验（与客户端 SETTINGS `PlayerLevels` 第 level 行的 Exp 一致：
//     Lv1→168、Lv2→178、Lv3→189 …）。
//   - 关卡通关/扫荡按 SETTINGS `Stages.StageExp` 给经验（1-0..1-5 都是 48）。
//   - 升级后 `#7` 取 `PlayerLevels` 里新等级的 Exp，满级不再升。

// PlayerLevelRow 是 SETTINGS `PlayerLevels` 表的一行。
type PlayerLevelRow struct {
	Level        int
	ExpToNext    uint64
	SuitMaxLevel int
}

// LoadPlayerLevels 读取 data/tables/player_levels.csv（列 level,exp_to_next,battle_suit_max_level）。
func (s *Server) LoadPlayerLevels(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return err
	}
	rows := make([]PlayerLevelRow, 0, len(recs))
	for i, rec := range recs {
		if i == 0 || len(rec) < 3 {
			continue
		}
		lv, err := strconv.Atoi(strings.TrimSpace(rec[0]))
		if err != nil {
			return err
		}
		exp, err := strconv.ParseUint(strings.TrimSpace(rec[1]), 10, 64)
		if err != nil {
			return err
		}
		suitMax, _ := strconv.Atoi(strings.TrimSpace(rec[2]))
		rows = append(rows, PlayerLevelRow{Level: lv, ExpToNext: exp, SuitMaxLevel: suitMax})
	}
	if len(rows) == 0 {
		return errors.New("player_levels.csv: empty")
	}
	s.playerLevels = rows
	return nil
}

// LoadStageExp 读取 data/tables/stage_exp.csv（列 stage_id,stage_name,stage_type,stage_exp,use_stamina,can_sweep）。
func (s *Server) LoadStageExp(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return err
	}
	out := make(map[string]uint64, len(recs))
	for i, rec := range recs {
		if i == 0 || len(rec) < 4 {
			continue
		}
		exp, err := strconv.ParseUint(strings.TrimSpace(rec[3]), 10, 64)
		if err != nil {
			continue
		}
		out[strings.TrimSpace(rec[0])] = exp
	}
	if len(out) == 0 {
		return errors.New("stage_exp.csv: empty")
	}
	s.stageExp = out
	return nil
}

// StageExpCount 返回已载入的关卡经验条数（启动日志用）。
func (s *Server) StageExpCount() int { return len(s.stageExp) }

// expToNext 返回 level 级升到 level+1 所需经验；满级（无下一行）返回 0。
func (s *Server) expToNext(level int) uint64 {
	for _, r := range s.playerLevels {
		if r.Level == level {
			return r.ExpToNext
		}
	}
	return 0
}

type profileProgress struct {
	level uint64
	exp   uint64
	need  uint64
}

// parseProfileProgress 读 profile 模块的 #6 {1:level, 2:exp} 与 #7（下一级阈值）。
func parseProfileProgress(mod []byte) (profileProgress, bool) {
	var p profileProgress
	ok := false
	for _, f := range mustFields(mod) {
		switch {
		case f.Num == 6 && f.Wire == 2:
			for _, sf := range mustFields(f.Data) {
				switch {
				case sf.Num == 1 && sf.Wire == 0:
					p.level = sf.Var
					ok = true
				case sf.Num == 2 && sf.Wire == 0:
					p.exp = sf.Var
				}
			}
		case f.Num == 7 && f.Wire == 0:
			p.need = f.Var
		}
	}
	return p, ok
}

// applyProfileExp 给 profile 模块加经验并按 PlayerLevels 升级，重写 #6/#7，其余字段原样保留。
// 新档的 login_initial 回放里 profile 只有 #7（下一级阈值）而没有 #6，这里按 1 级 0 经验补建 #6；
// 只带 #6 缺 #7 的回放档则按 PlayerLevels 补阈值。
func (s *Server) applyProfileExp(mod []byte, gain uint64) ([]byte, profileProgress, bool) {
	p, ok := parseProfileProgress(mod)
	if !ok {
		p = profileProgress{level: 1}
	}
	if p.level == 0 {
		p.level = 1
	}
	if p.need == 0 {
		p.need = s.expToNext(int(p.level))
	}
	if gain == 0 {
		return mod, p, true
	}
	p.exp += gain
	for p.need > 0 && p.exp >= p.need {
		p.exp -= p.need
		p.level++
		next := s.expToNext(int(p.level))
		if next == 0 {
			p.need = 0
			break
		}
		p.need = next
	}
	out := make([]byte, 0, len(mod)+16)
	var saw6, saw7 bool
	for _, f := range mustFields(mod) {
		switch {
		case f.Num == 6 && f.Wire == 2:
			body := pbwire.AppendUvarint(nil, 1, p.level)
			body = pbwire.AppendUvarint(body, 2, p.exp)
			out = pbwire.AppendBytes(out, 6, body)
			saw6 = true
		case f.Num == 7 && f.Wire == 0:
			out = pbwire.AppendUvarint(out, 7, p.need)
			saw7 = true
		default:
			out = appendField(out, f)
		}
	}
	if !saw6 {
		body := pbwire.AppendUvarint(nil, 1, p.level)
		body = pbwire.AppendUvarint(body, 2, p.exp)
		out = pbwire.AppendBytes(out, 6, body)
	}
	if !saw7 {
		out = pbwire.AppendUvarint(out, 7, p.need)
	}
	return out, p, true
}
