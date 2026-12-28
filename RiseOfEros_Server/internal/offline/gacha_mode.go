package offline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// gachaMode 是 GM 面板设置的卡池抽卡模式（持久化到 state/gacha_modes.json）。
//
//	mode:
//	  "default"    —— 原始权重（默认，无条目即此模式）
//	  "random_ssr" —— 本次抽卡的每一抽都从池内 SSR 中按权重随机
//	  "pick_ssr"   —— 本次抽卡的每一抽都出 target 指定的 SSR（逗号分隔多个则等权重随机）
//	mult: 0=所有按钮（单抽/十连都生效） | 1=仅单抽（unit.mult==1） | 10=仅十连（unit.mult==10）
//	target: pick_ssr 的 SSR 物品 id 列表
type gachaMode struct {
	Mode   string `json:"mode"`
	Target string `json:"target,omitempty"`
	Mult   uint64 `json:"mult,omitempty"`
}

const gachaModeFile = "gacha_modes.json"

func (s *Server) gachaModePath() string {
	if s.offlineStateRoot != "" {
		return filepath.Join(s.offlineStateRoot, gachaModeFile)
	}
	return filepath.Join(s.stateDir, gachaModeFile)
}

// loadGachaModesLocked 读取 state/gacha_modes.json；文件缺失或损坏时退回空表（全默认模式）。
func (s *Server) loadGachaModesLocked() {
	s.gachaModes = map[string]gachaMode{}
	b, err := os.ReadFile(s.gachaModePath())
	if err != nil || len(b) == 0 {
		return
	}
	var raw map[string]gachaMode
	if err := json.Unmarshal(b, &raw); err != nil {
		s.log.Warn("gacha modes load failed", "err", err)
		return
	}
	for k, v := range raw {
		v.Mode = strings.ToLower(strings.TrimSpace(v.Mode))
		v.Target = strings.TrimSpace(v.Target)
		if v.Mode == "" || v.Mode == "default" {
			continue
		}
		s.gachaModes[k] = v
	}
}

// saveGachaModesLocked 把当前模式表写回 state/gacha_modes.json（default 条目不落盘）。
func (s *Server) saveGachaModesLocked() error {
	out := map[string]gachaMode{}
	for k, v := range s.gachaModes {
		if v.Mode == "" || v.Mode == "default" {
			continue
		}
		out[k] = v
	}
	if err := os.MkdirAll(filepath.Dir(s.gachaModePath()), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.gachaModePath(), b, 0o644)
}

// gachaModeForLocked 取池子的生效模式：先精确匹配池 id，再匹配通配 "*"。
func (s *Server) gachaModeForLocked(poolID string) gachaMode {
	if s.gachaModes == nil {
		return gachaMode{}
	}
	if m, ok := s.gachaModes[poolID]; ok && m.Mode != "" && m.Mode != "default" {
		return m
	}
	if m, ok := s.gachaModes["*"]; ok && m.Mode != "" && m.Mode != "default" {
		return m
	}
	return gachaMode{}
}

// gachaModeApplies 判断模式是否作用于本次抽卡（按 unit.mult 过滤单抽/十连）。
func gachaModeApplies(m gachaMode, mult uint64) bool {
	if m.Mode == "" || m.Mode == "default" {
		return false
	}
	return m.Mult == 0 || m.Mult == mult
}

// pickGachaModeReward 按 GM 模式挑一格奖励；返回 false 表示当前池子无法满足该模式（调用方退回默认权重）。
func (s *Server) pickGachaModeReward(pool *gachaPool, m gachaMode, draw float64, ownedSuits map[string]bool) (gachaReward, bool) {
	rewards := pool.effectiveRewards()
	var ssr []gachaReward
	for _, r := range rewards {
		if s.rewardLevel(r.id, r.kind) == 2 {
			ssr = append(ssr, r)
		}
	}
	if len(ssr) == 0 {
		return gachaReward{}, false
	}
	if m.Mode == "pick_ssr" {
		want := map[string]bool{}
		for _, id := range strings.Split(m.Target, ",") {
			if id = strings.TrimSpace(id); id != "" {
				want[id] = true
			}
		}
		if len(want) > 0 {
			var picked []gachaReward
			for _, r := range ssr {
				if want[r.id] {
					picked = append(picked, r)
				}
			}
			if len(picked) > 0 {
				ssr = picked
			}
		}
	}
	// 已有套装先避开，池内 SSR 全持有时再允许重复。
	list := make([]gachaReward, 0, len(ssr))
	for _, r := range ssr {
		if r.kind == "BattleSuit" && ownedSuits[r.id] {
			continue
		}
		list = append(list, r)
	}
	if len(list) == 0 {
		list = ssr
	}
	var total float64
	for _, r := range list {
		total += r.weight
	}
	if total <= 0 {
		return list[0], true
	}
	x := draw * total
	for _, r := range list {
		if x < r.weight {
			return r, true
		}
		x -= r.weight
	}
	return list[len(list)-1], true
}
