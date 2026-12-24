package offline

import (
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
//
// 装备实例（模块 8 repeated #1 = {1: uid, 2: state}）的 state 与抽卡实例同构：
//
//	{1: uid, 2: eqptId, 3: uint64.max, 4: "Equipment", 5: customData 地图, 7: createAt}
//
// customData 的键由客户端 `EquipmentEntity::.ctor`（RVA 0xd8b810）实证：Liked / Level / Exp / Tier /
// Rarity / Set / BattleSuitId / Stats。Stats 是 JSON 数组；EquipmentAttributeRaw 与 EquipmentStatus
// 的键名取并集（StatName+Stat），客户端反序列化忽略未知字段。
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

	s.mu.Lock()
	s.equipment = eq
	s.equipmentStats = stats
	s.equipmentSubPool = pool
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
	rd := csv.NewReader(f)
	rd.FieldsPerRecord = -1
	all, err := rd.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(all) < 1 {
		return nil, errors.New("empty csv " + path)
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
		list = append(list, attr{Type: "Main", StatName: id, Stat: id, BaseValue: st.ValueMin, Level: 0})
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
		{"Set", row.SetPool},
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
