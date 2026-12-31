package offline

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// VIP（特权等级）：
//   - 字段：/login 顶层 #2 → 模块 2（Profile，Pinkcore.Heros.Rest.Profile）的
//     `#12 = LevelExp{ #1: level, #2: exp }`（`VipLevelFieldNumber == 12`）。
//     证据：docs/evidence/2026-12-24-VIP特权等级字段定位.md（Frida 调 il2cpp 枚举运行时字段号常量）。
//   - 客户端特权等级面板把 VipLevel/VipExp 与 SETTINGS `VipLevels` 对照显示
//     （Lv1=0, Lv2=100, Lv3=300, …, Lv17=624950）；回放快照 #12={1:1} 时面板显示「VIP 1 / 0 / 100 EXP」。
//   - 开局把档案抬到 VIP 17（624950 经验）：applyStartVip 改写 #12，其余字段原样保留。

const (
	// StartVipLevel / StartVipExp 是开局目标特权等级（VipLevels 表最高级 17 = 624950 经验）。
	StartVipLevel uint64 = 17
	StartVipExp   uint64 = 624950
)

// VipLevelRow 是 SETTINGS `VipLevels` 表的一行（只保留服务器算等级/礼包需要的列）。
type VipLevelRow struct {
	Level    uint64
	Exp      uint64
	RewardID string
	PackID   string
}

// defaultVipLevels 是 SETTINGS `VipLevels` 的等级阈值（vip_levels.csv 未加载时兜底）。
var defaultVipLevels = []VipLevelRow{
	{Level: 1, Exp: 0},
	{Level: 2, Exp: 100},
	{Level: 3, Exp: 300},
	{Level: 4, Exp: 1100},
	{Level: 5, Exp: 2200},
	{Level: 6, Exp: 4500},
	{Level: 7, Exp: 7500},
	{Level: 8, Exp: 10850},
	{Level: 9, Exp: 15000},
	{Level: 10, Exp: 22000},
	{Level: 11, Exp: 32500},
	{Level: 12, Exp: 55000},
	{Level: 13, Exp: 87000},
	{Level: 14, Exp: 162000},
	{Level: 15, Exp: 325000},
	{Level: 16, Exp: 550000},
	{Level: 17, Exp: 624950},
}

// LoadVipLevels 读取 data/tables/vip_levels.csv（列 level,exp,reward_commodity_id,pack_commodity_id）。
func (s *Server) LoadVipLevels(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return err
	}
	rows := make([]VipLevelRow, 0, len(recs))
	for i, rec := range recs {
		if i == 0 || len(rec) < 4 {
			continue
		}
		lv, err := strconv.ParseUint(strings.TrimSpace(rec[0]), 10, 64)
		if err != nil {
			return err
		}
		exp, err := strconv.ParseUint(strings.TrimSpace(rec[1]), 10, 64)
		if err != nil {
			return err
		}
		rows = append(rows, VipLevelRow{
			Level:    lv,
			Exp:      exp,
			RewardID: strings.TrimSpace(rec[2]),
			PackID:   strings.TrimSpace(rec[3]),
		})
	}
	if len(rows) == 0 {
		return errors.New("vip_levels.csv: empty")
	}
	s.vipLevels = rows
	return nil
}

// VipLevelForExp 用 VipLevels 表把累计 VIP 经验换算成等级（表未加载时用内置阈值）。
func (s *Server) VipLevelForExp(exp uint64) uint64 {
	rows := s.vipLevels
	if len(rows) == 0 {
		rows = defaultVipLevels
	}
	var lv uint64 = 1
	for _, r := range rows {
		if r.Exp <= exp && r.Level > lv {
			lv = r.Level
		}
	}
	return lv
}

// VipLevelsCount 返回已加载的 VipLevels 行数（日志/测试用）。
func (s *Server) VipLevelsCount() int { return len(s.vipLevels) }

type profileVip struct{ level, exp uint64 }

// ProfileVip 读取 /login 快照里档案模块 #12 的 VIP 等级与经验（未找到时返回 0, 0）。
func ProfileVip(login []byte) (level, exp uint64) {
	_, blk2, err := splitBlk2(login)
	if err != nil {
		return 0, 0
	}
	_, _, mod, err := loginModule(blk2, 2)
	if err != nil {
		return 0, 0
	}
	v := parseProfileVip(mod)
	return v.level, v.exp
}

func parseProfileVip(mod []byte) profileVip {
	var v profileVip
	for _, f := range mustFields(mod) {
		if f.Num != 12 || f.Wire != 2 {
			continue
		}
		for _, sf := range mustFields(f.Data) {
			switch {
			case sf.Num == 1 && sf.Wire == 0:
				v.level = sf.Var
			case sf.Num == 2 && sf.Wire == 0:
				v.exp = sf.Var
			}
		}
		break
	}
	return v
}

// setProfileVip 把档案模块 #12 写成 LevelExp{level, exp}（缺失时追加），其余字段原样保留。
func setProfileVip(mod []byte, level, exp uint64) []byte {
	body := pbwire.AppendUvarint(nil, 1, level)
	body = pbwire.AppendUvarint(body, 2, exp)
	var out []byte
	done := false
	for _, f := range mustFields(mod) {
		if f.Num == 12 && f.Wire == 2 {
			if !done {
				out = pbwire.AppendBytes(out, 12, body)
				done = true
			}
			continue
		}
		out = appendField(out, f)
	}
	if !done {
		out = pbwire.AppendBytes(out, 12, body)
	}
	return out
}

// applyStartVip 把 /login 快照里档案的 VIP 抬到开局目标（等级或经验低于目标时改写 #12）。
// changed=true 时返回新快照（仅 VIP 字段变化，其余字节保持）。
func applyStartVip(login []byte) (out []byte, changed bool) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false
	}
	idx, _, profile, err := loginModule(blocks, 2)
	if err != nil || idx < 0 {
		return login, false
	}
	cur := parseProfileVip(profile)
	if cur.level >= StartVipLevel && cur.exp >= StartVipExp {
		return login, false
	}
	blocks, err = setLoginModule(blocks, idx, 2, setProfileVip(profile, StartVipLevel, StartVipExp))
	if err != nil {
		return login, false
	}
	return rebuildBlk2(top, blocks), true
}

// —— VIP 限定商品的 criteriaFulfill ——
//
// /player/partial?proj=shops 的页 body：{1: pageId, 2, 3, 4: Commodity×N, 5}；
// Commodity（Pinkcore.Heros.Rest.ShopEvent.Types.Commodity）的 #10 是 criteriaFulfill(bool)，
// 由服务端直接给出：回放抓包时账号是 VIP 1，除 Weekly_Vip1_10000_gold 外其余 VIP 限定商品都没有 #10
// （= false），客户端因此显示红锁，点击弹「VIP 等级不足」（meta #2 的 AchieveConditionText）。
// VIP 限定等级在 Commodity #11 Meta → #2 JSON 的 "VipLimitedLevel"（"1".."17"）。
// 这里按当前档案 VIP 等级重算 #10，其余字段/字节原样保留。

// currentVipLevelLocked 返回当前 /login 快照档案模块的 VIP 等级（调用方需持有 s.mu）。
func (s *Server) currentVipLevelLocked() uint64 {
	lvl, _ := ProfileVip(s.loginBody)
	return lvl
}

// shopsBodyLocked 返回按当前 VIP 等级重算过 criteriaFulfill 的 shops 投影（调用方需持有 s.mu）。
// 结果按 VIP 等级缓存，等级变化（例如后续充值加经验）后自动重算。
func (s *Server) shopsBodyLocked() []byte {
	if len(s.partialShopsBody) == 0 {
		return nil
	}
	vip := s.currentVipLevelLocked()
	if s.shopsVipBody != nil && s.shopsVipLevel == vip {
		return s.shopsVipBody
	}
	s.shopsVipLevel = vip
	s.shopsVipBody = applyPermanentShopTimes(applyShopVipCriteria(s.partialShopsBody, vip))
	return s.shopsVipBody
}

// shopVipLimitedLevel 从商品 #11 Meta（#2 是 JSON 字符串）里解出 VipLimitedLevel。
// 返回 ok=false 表示该商品不是 VIP 限定（或 Meta 不带该字段）。
func shopVipLimitedLevel(commodity []byte) (level uint64, ok bool) {
	fs, err := pbwire.Decode(commodity)
	if err != nil {
		return 0, false
	}
	var meta []byte
	for _, f := range fs {
		if f.Num == 11 && f.Wire == 2 {
			meta = f.Data
			break
		}
	}
	if len(meta) == 0 {
		return 0, false
	}
	mfs, err := pbwire.Decode(meta)
	if err != nil {
		return 0, false
	}
	for _, f := range mfs {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		var m struct {
			VipLimitedLevel  string `json:"VipLimitedLevel"`
			FamiliaShopLevel string `json:"FamiliaShopLevel"`
		}
		if json.Unmarshal(f.Data, &m) != nil {
			return 0, false
		}
		if strings.TrimSpace(m.FamiliaShopLevel) != "" {
			return 0, false // 还有家族商店门槛：criteriaFulfill 交回原样
		}
		s := strings.TrimSpace(m.VipLimitedLevel)
		if s == "" {
			return 0, false
		}
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// setShopCommodityCriteria 把商品 #10 criteriaFulfill 写成 ok（缺失且 ok=true 时追加在末尾）。
func setShopCommodityCriteria(commodity []byte, ok bool) []byte {
	fs, err := pbwire.Decode(commodity)
	if err != nil {
		return commodity
	}
	want := uint64(0)
	if ok {
		want = 1
	}
	out := make([]byte, 0, len(commodity)+2)
	done := false
	for _, f := range fs {
		if f.Num == 10 && f.Wire == 0 {
			if done {
				continue
			}
			out = pbwire.AppendUvarint(out, 10, want)
			done = true
			continue
		}
		out = appendField(out, f)
	}
	if !done && ok {
		out = pbwire.AppendUvarint(out, 10, 1)
	}
	return out
}

// applyShopVipCriteria 递归重写 shops 投影里所有页内 VIP 限定商品的 #10 criteriaFulfill。
// 只有 Meta 带 VipLimitedLevel 的 Commodity 会被改写；vip < 限定等级时写 0，否则写 1。
func applyShopVipCriteria(raw []byte, vip uint64) []byte {
	fs, err := pbwire.Decode(raw)
	if err != nil || len(fs) == 0 {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for _, f := range fs {
		if f.Wire != 2 || len(f.Data) < 2 {
			out = appendField(out, f)
			continue
		}
		if f.Num == 4 {
			if lvl, ok := shopVipLimitedLevel(f.Data); ok {
				out = pbwire.AppendBytes(out, f.Num, setShopCommodityCriteria(f.Data, vip >= lvl))
				continue
			}
		}
		out = pbwire.AppendBytes(out, f.Num, applyShopVipCriteria(f.Data, vip))
	}
	return out
}
