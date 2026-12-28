package offline

import (
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 装备（Equipment）静态表来自客户端 SETTINGS_DATASET 的同名表，见 docs/tables/export-settings-tables.py：
//
//	equipment.csv            Id,Type,Rarity,Tier,MainStat,SubStatPool,SetPool
//	equipment_stat.csv       Id,Stat,ValueMin,ValueMax,Step
//	equipment_stat_pool.csv  Pool,Weight,StatId（副词条池，按权重抽）
//	equipment_set.csv        Id,Type,Order（套装 Id = 客户端套装效果字典键）
//	equipment_set_pool.csv   Pool,Weight,SetType（SetPool 池名 → 套装 Id）
//
// 装备实例（模块 8 repeated #1 = {1: uid, 2: state}）的 state 与抽卡实例同构：
//
//	{1: uid, 2: eqptId, 3: uint64.max, 4: "Equipment", 5: customData 地图, 7: createAt}
//
// customData 的键由客户端 `EquipmentEntity::.ctor`（RVA 0xd8b810）实证：Liked / Level / Exp / Tier /
// Rarity / Set / BattleSuitId / Stats。Stats 是 JSON 数组，元素对应 EquipmentAttributeRaw
// {Type, StatName, BaseValue, Level}。
//
// 关键：StatName 必须是「属性短码」（EquipmentAttributeMapping.Stat，如 HP/ATK/CRIT），不是
// EquipmentStat.Id（MainHp/MainCrit）。客户端 EquipmentAttribute.Create(rawData, setting) 反汇编
// 实证走接口 vtable slot 11（GetFlattenBasicAttributeInfo(string)），按 FlattenBasicAttributeInfo.Stat
// 匹配；传 EquipmentStat.Id 会查不到 Option → OptionValueMissingException（装备选择菜单崩溃）。
// 证据见 docs/evidence/2026-12-24-装备穿戴与属性崩溃定位.md。
type EquipmentRow struct {
	ID          string
	Type        int
	Rarity      int
	Tier        int
	MainStat    []string
	SubStatPool string
	SetPool     string
}

type equipmentStatRow struct {
	ID       string
	Stat     string
	ValueMin float64
	ValueMax float64
	Step     int
}

type equipmentStatWeight struct {
	StatID string
	Weight float64
}

type equipmentSetWeight struct {
	SetID  string
	Weight float64
}

// equipmentSetForPool 按 EquipmentSetPool 权重为装备选定套装 Id（EquipmentSet.Id，如 DefenseRatio）。
// 客户端 EquipmentSuitAttributeManager 用该 Id 查套装效果字典；写池名（setDef）会抛
// KeyNotFoundException（_GetMatchedCriteria）。同一 uid 结果稳定（fnv64 取模）。
func (s *Server) equipmentSetForPool(pool, uid string) string {
	cands := s.equipmentSetPool[pool]
	if len(cands) == 0 {
		return ""
	}
	if len(cands) == 1 {
		return cands[0].SetID
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(uid))
	x := h.Sum64()
	total := 0.0
	for _, c := range cands {
		total += c.Weight
	}
	if total <= 0 {
		return cands[0].SetID
	}
	r := float64(x%10000) / 10000 * total
	acc := 0.0
	for _, c := range cands {
		acc += c.Weight
		if r < acc {
			return c.SetID
		}
	}
	return cands[len(cands)-1].SetID
}

// resolveEquipmentSet 把 customData 里的 "Set" 归一化为合法套装 Id：
// 若是池名（setDef/setAtk/…）按池权重换算；已是合法 Id 原样保留；都不认识则置空。
func (s *Server) resolveEquipmentSet(cur, uid string) string {
	if cur == "" {
		return ""
	}
	if _, isPool := s.equipmentSetPool[cur]; isPool {
		return s.equipmentSetForPool(cur, uid)
	}
	if s.equipmentSetIDs[cur] {
		return cur
	}
	return ""
}

// LoadEquipmentTables 读取 equipment.csv / equipment_stat.csv / equipment_stat_pool.csv。
func (s *Server) LoadEquipmentTables(dir string) error {
	rows, err := readCSVMap(filepath.Join(dir, "equipment.csv"))
	if err != nil {
		return err
	}
	eq := make(map[string]*EquipmentRow, len(rows))
	for _, r := range rows {
		typ, _ := strconv.Atoi(r["type"])
		rar, _ := strconv.Atoi(r["rarity"])
		tier, _ := strconv.Atoi(r["tier"])
		var main []string
		for _, m := range strings.Split(r["main_stat"], ",") {
			if m = strings.TrimSpace(m); m != "" {
				main = append(main, m)
			}
		}
		eq[r["id"]] = &EquipmentRow{
			ID: r["id"], Type: typ, Rarity: rar, Tier: tier,
			MainStat: main, SubStatPool: r["sub_stat_pool"], SetPool: r["set_pool"],
		}
	}
	if len(eq) == 0 {
		return errors.New("equipment table is empty")
	}

	stats := map[string]*equipmentStatRow{}
	if rows, err = readCSVMap(filepath.Join(dir, "equipment_stat.csv")); err == nil {
		for _, r := range rows {
			mn, _ := strconv.ParseFloat(r["value_min"], 64)
			mx, _ := strconv.ParseFloat(r["value_max"], 64)
			step, _ := strconv.Atoi(r["step"])
			stats[r["id"]] = &equipmentStatRow{ID: r["id"], Stat: r["stat"], ValueMin: mn, ValueMax: mx, Step: step}
		}
	}
	pool := map[string][]equipmentStatWeight{}
	if rows, err = readCSVMap(filepath.Join(dir, "equipment_stat_pool.csv")); err == nil {
		for _, r := range rows {
			w, _ := strconv.ParseFloat(r["weight"], 64)
			pool[r["pool"]] = append(pool[r["pool"]], equipmentStatWeight{StatID: r["stat_id"], Weight: w})
		}
	}
	setPool := map[string][]equipmentSetWeight{}
	if rows, err = readCSVMap(filepath.Join(dir, "equipment_set_pool.csv")); err == nil {
		for _, r := range rows {
			if r["pool"] == "" || r["set_type"] == "" {
				continue
			}
			w, _ := strconv.ParseFloat(r["weight"], 64)
			if w <= 0 {
				w = 1
			}
			setPool[r["pool"]] = append(setPool[r["pool"]], equipmentSetWeight{SetID: r["set_type"], Weight: w})
		}
	}
	setIDs := map[string]bool{}
	if rows, err = readCSVMap(filepath.Join(dir, "equipment_set.csv")); err == nil {
		for _, r := range rows {
			if r["id"] != "" {
				setIDs[r["id"]] = true
			}
		}
	}
	for _, cands := range setPool {
		for _, c := range cands {
			setIDs[c.SetID] = true
		}
	}

	s.mu.Lock()
	s.equipment = eq
	s.equipmentStats = stats
	s.equipmentSubPool = pool
	s.equipmentSetPool = setPool
	s.equipmentSetIDs = setIDs
	s.mu.Unlock()
	return nil
}

// EquipmentRows 返回装备静态表行数（启动日志用）。
func (s *Server) EquipmentRows() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.equipment)
}

func readCSVMap(path string) ([]map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := parseCSVMap(f)
	if err != nil {
		return nil, fmt.Errorf("read csv %s: %w", path, err)
	}
	return rows, nil
}

func parseCSVMap(source io.Reader) ([]map[string]string, error) {
	rd := csv.NewReader(source)
	rd.FieldsPerRecord = -1
	all, err := rd.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(all) < 1 {
		return nil, errors.New("empty csv")
	}
	head := all[0]
	out := make([]map[string]string, 0, len(all)-1)
	for _, r := range all[1:] {
		m := make(map[string]string, len(head))
		for i, h := range head {
			if i < len(r) {
				m[strings.TrimSpace(h)] = r[i]
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// equipmentStatsJSON 生成 Stats 字段的 JSON：主词条（按 EquipmentStat 取 ValueMin）。
// StatName 写属性短码 st.Stat（HP/ATK/…），客户端按它匹配 FlattenBasicAttributeInfo.Stat。
func (s *Server) equipmentStatsJSON(row *EquipmentRow) string {
	type attr struct {
		Type      string  `json:"Type"`
		StatName  string  `json:"StatName"`
		Stat      string  `json:"Stat"`
		BaseValue float64 `json:"BaseValue"`
		Level     int     `json:"Level"`
	}
	var list []attr
	for _, id := range row.MainStat {
		st := s.equipmentStats[id]
		if st == nil {
			continue
		}
		code := st.Stat
		if code == "" {
			code = id
		}
		list = append(list, attr{Type: "Main", StatName: code, Stat: code, BaseValue: st.ValueMin, Level: 0})
	}
	if len(list) == 0 {
		return "[]"
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// fixEquipmentStatsJSON 把旧存档里 Stats 的 StatName（EquipmentStat.Id，如 MainHp）改成属性短码（HP）。
// 已经是短码的原样保留；返回改后的 JSON 与是否有变化。
func (s *Server) fixEquipmentStatsJSON(raw string) (string, bool) {
	var list []map[string]any
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list) == 0 {
		return raw, false
	}
	changed := false
	for _, el := range list {
		sn, _ := el["StatName"].(string)
		st := s.equipmentStats[sn]
		if st == nil || st.Stat == "" {
			continue
		}
		el["StatName"] = st.Stat
		el["Stat"] = st.Stat
		changed = true
	}
	if !changed {
		return raw, false
	}
	b, err := json.Marshal(list)
	if err != nil {
		return raw, false
	}
	return string(b), true
}

// FixLegacyEquipmentStats 修正已落盘装备实例（模块 8）的旧数据（幂等）：
//  1. Stats 的 StatName（EquipmentStat.Id，如 MainHp）→ 属性短码（HP）；
//  2. customData "Set" 是套装池名（setDef/setAtk…）→ 合法套装 Id（DefenseRatio/AttackRatio…），
//     客户端 EquipmentSuitAttributeManager 以套装 Id 查表，写池名会抛 KeyNotFoundException。
//
// 返回修改过的装备件数。需在 LoadEquipmentTables 之后调用。
func (s *Server) FixLegacyEquipmentStats() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.equipmentStats) == 0 && len(s.equipmentSetPool) == 0 {
		return 0, nil
	}
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return 0, err
	}
	idx, _, mod, err := loginModule(blocks, 8)
	if err != nil || idx < 0 || len(mod) == 0 {
		return 0, err
	}
	fixed := 0
	var out []byte
	for _, e := range gachaEntriesOf(mod) {
		uid := protoStringField(e.Data, 1)
		st := gachaBytes(e.Data, 2)
		if uid == "" || st == nil {
			out = appendField(out, e)
			continue
		}
		kv := itemCustomDataMap(st)
		changed := false
		if cur := kv["Set"]; cur != "" || len(s.equipmentSetPool) > 0 {
			if nset := s.resolveEquipmentSet(cur, uid); nset != cur {
				kv["Set"] = nset
				changed = true
			}
		}
		raw := kv["Stats"]
		if raw == "" {
			if !changed {
				out = appendField(out, e)
				continue
			}
			if updated, _, serr := setSuitCustomData(st, kv); serr != nil {
				return fixed, serr
			} else {
				out = pbwire.AppendBytes(out, 1, gachaEntry(uid, updated))
				fixed++
			}
			continue
		}
		nraw, statsChanged := s.fixEquipmentStatsJSON(raw)
		if statsChanged {
			kv["Stats"] = nraw
			changed = true
		}
		if !changed {
			out = appendField(out, e)
			continue
		}
		updated, _, serr := setSuitCustomData(st, kv)
		if serr != nil {
			return fixed, serr
		}
		out = pbwire.AppendBytes(out, 1, gachaEntry(uid, updated))
		fixed++
	}
	if fixed == 0 {
		return 0, nil
	}
	if blocks, err = setLoginModule(blocks, idx, 8, out); err != nil {
		return 0, err
	}
	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return fixed, err
	}
	return fixed, nil
}

// newEquipmentState 按静态表造一个装备实例 state（模块 8 条目内层 #2）。
func (s *Server) newEquipmentState(id, uid string, now uint64) ([]byte, error) {
	row := s.equipment[id]
	if row == nil {
		return nil, fmt.Errorf("equipment row %s missing", id)
	}
	state := pbwire.AppendBytes(nil, 1, []byte(uid))
	state = pbwire.AppendBytes(state, 2, []byte(id))
	state = pbwire.AppendUvarint(state, 3, ^uint64(0))
	state = pbwire.AppendBytes(state, 4, []byte("Equipment"))
	for _, kv := range [][2]string{
		{"Liked", "false"},
		{"Level", "1"},
		{"Exp", "0"},
		{"Tier", strconv.Itoa(row.Tier)},
		{"Rarity", strconv.Itoa(row.Rarity)},
		{"Set", s.equipmentSetForPool(row.SetPool, uid)},
		{"BattleSuitId", ""},
		{"Stats", s.equipmentStatsJSON(row)},
	} {
		state = pbwire.AppendBytes(state, 5, gachaEntry(kv[0], []byte(kv[1])))
	}
	state = pbwire.AppendUvarint(state, 7, now)
	return state, nil
}

// newEquipmentUID 生成 24 位 hex 的装备实例 uid。
func newEquipmentUID(existing map[string]bool) (string, error) {
	var raw [12]byte
	for i := 0; i < 16; i++ {
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		uid := hex.EncodeToString(raw[:])
		if !existing[uid] {
			return uid, nil
		}
	}
	return "", errors.New("equipment uid collision")
}
