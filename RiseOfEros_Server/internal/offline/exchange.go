package offline

import (
	"encoding/csv"
	"errors"
	"os"
	"strconv"
)

// ExchangeRow 是 data/tables/item_exchange.csv 的一行（SETTINGS_DATASET 的 ItemExchange 表，
// 由 docs/tables/export-settings-tables.py 导出，客户端读同一张表）。
// 语义：要获得 SrcType/SrcId × SrcQty，需支付 DstType/DstId × DstQty。
// 池配置 #7 GachaEvent JSON 的 ExchangeID 即该表的 Id（如 GachaPlayGacha313）。
type ExchangeRow struct {
	ID      string
	SrcType string
	SrcID   string
	SrcQty  uint64
	DstType string
	DstID   string
	DstQty  uint64
}

// LoadExchangeTable 读取 data/tables/item_exchange.csv。
func (s *Server) LoadExchangeTable(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	rd := csv.NewReader(f)
	rd.FieldsPerRecord = -1
	rows, err := rd.ReadAll()
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("empty exchange table")
	}
	out := make([]ExchangeRow, 0, len(rows)-1)
	for _, r := range rows[1:] {
		if len(r) < 7 {
			continue
		}
		srcQty, _ := strconv.ParseUint(r[3], 10, 64)
		dstQty, _ := strconv.ParseUint(r[6], 10, 64)
		if srcQty == 0 || dstQty == 0 {
			continue
		}
		out = append(out, ExchangeRow{ID: r[0], SrcType: r[1], SrcID: r[2], SrcQty: srcQty, DstType: r[4], DstID: r[5], DstQty: dstQty})
	}
	s.mu.Lock()
	s.exchange = out
	s.mu.Unlock()
	return nil
}

// ExchangeRows 返回已加载的兑换表（启动日志用）。
func (s *Server) ExchangeRows() []ExchangeRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exchange
}

// exchangeRules 返回某个 ExchangeID 的全部行（调用方已持锁）。
func (s *Server) exchangeRules(exchangeID string) []ExchangeRow {
	if exchangeID == "" {
		return nil
	}
	var out []ExchangeRow
	for _, r := range s.exchange {
		if r.ID == exchangeID {
			out = append(out, r)
		}
	}
	return out
}

// exchangeCost 把 need 个 itemID（itemKind 类型）按兑换表折算成可直接扣的货币。
// 精确 SrcId 优先，其次 SrcId="*"（同 SrcType 通用）；支持链式（如 票→晶→神之玉），
// gem_none 之类占位货币库存为 0 视为不可支付，自然终止。
func exchangeCost(rules []ExchangeRow, itemID, itemKind string, need uint64, have map[string]uint64, depth int) ([]gachaCost, bool) {
	if depth > 3 || need == 0 {
		return nil, false
	}
	var rule *ExchangeRow
	for i := range rules {
		r := &rules[i]
		if r.SrcID == itemID {
			rule = r
			break
		}
		if rule == nil && r.SrcID == "*" && (r.SrcType == "" || r.SrcType == itemKind) {
			rule = r
		}
	}
	if rule == nil {
		return nil, false
	}
	pay := (need*rule.DstQty + rule.SrcQty - 1) / rule.SrcQty
	if have[rule.DstID] >= pay {
		return []gachaCost{{id: rule.DstID, kind: rule.DstType, count: pay}}, true
	}
	return exchangeCost(rules, rule.DstID, rule.DstType, pay, have, depth+1)
}

// costAffordable 判断库存是否够付这组消耗（空消耗视为免费可抽）。
func costAffordable(costs []gachaCost, have map[string]uint64) bool {
	for _, c := range costs {
		if have[c.id] < c.count {
			return false
		}
	}
	return true
}

// gachaPayment 计算一次抽卡（unit.mult 抽）的实际扣费方案（调用方已持锁）：
// 优先按 unit 的 #3 Payments×抽数，或（无 #3 时）池 #11 CostItem × #5 CostItemQty 直接扣；
// 库存不足时按池 meta 的 ExchangeID 走 ItemExchange 折算——如 GachaPlayGacha313：
// 精选票×1 = 神之玉×2，十连 10 票 → 20 神之玉，与客户端「召唤10次 消耗神之玉×20」一致。
func (s *Server) gachaPayment(pool *gachaPool, unit gachaUnit, have map[string]uint64) []gachaCost {
	base := pool.paymentFor(unit)
	// The guided single-pull dialog only previews tickets (0 -> -1), not gems.
	if s.usesFreshStart() && !s.cleared103 && pool.id == residentPool && unit.name == residentUnit {
		return base
	}
	if len(base) == 0 || costAffordable(base, have) {
		return base
	}
	rules := s.exchangeRules(pool.exchangeID)
	if len(rules) == 0 {
		return base
	}
	plan := make([]gachaCost, 0, len(base))
	for _, c := range base {
		if have[c.id] >= c.count {
			plan = append(plan, c)
			continue
		}
		alt, ok := exchangeCost(rules, c.id, c.kind, c.count, have, 0)
		if !ok {
			return base
		}
		plan = append(plan, alt...)
	}
	return plan
}
