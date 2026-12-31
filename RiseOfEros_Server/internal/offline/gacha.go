package offline

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mathrand "math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 通用抽卡：池配置全部来自 /login 快照的模块 6（Gacha 模块）。
// 每个池（#1 条目 {1: 池 id, 2: 池配置}）里：
//   #3  unit（{1: 名字, 2: {1: 名字, 2: 抽数, 3: 消耗 itemMsg..., 5: 抽数, 6: 设置}}）
//   #4  保底 promise（{1: 总次数, 2: 剩余次数, 3: {1: "GachaPromise", 2: json}, 4: 展示位}）
//   #5  累计步进奖励（StepAccumulate，暂未实现）
//   #6  抽数计数（varint）
//   #9  保底货币 itemMsg（luck_*）
//   #10 计数键 "池id:N"
//   #11 抽卡货币 itemMsg（gacha_ticket_*）
//   #13 奖池行（{1: itemMsg, 2: float32 权重}）
//   #15 自选池（{3: 占位 id, 4: repeated 可选 itemMsg, 5: ?}）

const (
	residentPool   = "GachaResident"
	residentUnit   = "ResidentBattlesuitUnit01"
	residentTicket = "gacha_ticket_resident"
	residentLuck   = "luck_resident"
)

// gachaReward 是奖池表里的一行（#13）。
type gachaReward struct {
	id, kind string
	count    uint64
	weight   float64
}

// gachaCost 是一条 itemMsg（消耗 / 奖励 / 池内货币）。
type gachaCost struct {
	id, kind string
	count    uint64
}

// gachaUnit 是一次抽卡的规格（#3）：一抽算 mult 次，消耗 costs。
// Pinkcore.Heros.Rest.Gacha.Types.Unit：1 Id、2 Count（抽数）、3 Payments、4 Affordable、5 CostItemQty、6 Meta。
type gachaUnit struct {
	name        string
	mult        uint64
	costItemQty uint64 // #5：按钮上显示的消耗数量（无 #3 Payments 的池按它扣池 #11 的 CostItem）
	costs       []gachaCost
}

// gachaSelection 是自选 UP 的一条当前选择（池 #15 的 #2 CurrentSelections 地图条目）。
type gachaSelection struct {
	slot string // 占位槽位 id（#15.#3 之一）
	id   string
	kind string
}

// gachaPromise 是一条保底（#4）。remain 掉到 1 时下一抽强制 >= level 稀有度。
type gachaPromise struct {
	level      int
	rewardType string
	total      uint64
	remain     uint64
	raw        []byte
}

type gachaPool struct {
	id         string
	fields     []pbwire.Field
	units      []gachaUnit
	rewards    []gachaReward
	luckID     string
	luckKind   string
	luckGain   uint64
	luckAt     int
	ticketID   string
	ticketKind string
	ticketAt   int
	drawAt     int
	draws      uint64
	counterAt  int
	counterID  string
	counter    uint64
	promises   []gachaPromise
	promiseAt  []int
	// 自选 UP（#13 Placeholder 行 + #15 Select）
	placeholders  []gachaReward // 占位行：id=槽位 id，weight=UP 权重
	selectAt      int           // 池字段里 #15 的下标（无自选=-1）
	selectSlots   []string      // #15.#3 PlaceholderIds
	selectOptions []gachaCost   // #15.#4 SelectOptions
	selectCur     []gachaSelection
	selectUnlim   bool   // #15.#5 EnabledUnlimitedSetSelectionTimes
	exchangeID    string // #7 GachaEvent JSON 的 ExchangeID（ItemExchange 表的 Id，票不足时的兑换口径）
}

func parseGachaItem(b []byte) (id, kind string, count uint64) {
	fs, _ := pbwire.Decode(b)
	for _, f := range fs {
		switch f.Num {
		case 1:
			if f.Wire == 2 {
				id = string(f.Data)
			}
		case 2:
			if f.Wire == 2 {
				kind = string(f.Data)
			}
		case 3:
			if f.Wire == 0 {
				count = f.Var
			}
		}
	}
	return
}

func parseGachaUnit(data []byte) (gachaUnit, error) {
	u := gachaUnit{name: protoStringField(data, 1)}
	inner := gachaBytes(data, 2)
	fs, err := pbwire.Decode(inner)
	if err != nil {
		return u, err
	}
	for _, f := range fs {
		switch {
		case f.Num == 2 && f.Wire == 0:
			u.mult = f.Var
		case f.Num == 5 && f.Wire == 0:
			u.costItemQty = f.Var
		case f.Num == 3 && f.Wire == 2:
			id, kind, count := parseGachaItem(f.Data)
			if id == "" || count == 0 {
				continue
			}
			u.costs = append(u.costs, gachaCost{id, kind, count})
		}
	}
	if u.mult == 0 {
		u.mult = 1
	}
	if u.name == "" {
		return u, fmt.Errorf("unit %q has no name", u.name)
	}
	return u, nil
}

// parseGachaSelect 解析池 #15（Pinkcore.Heros.Rest.Gacha.Types.Select）：
// 2 CurrentSelections(map<slot, Item>)、3 PlaceholderIds、4 SelectOptions、5 EnabledUnlimitedSetSelectionTimes。
func parseGachaSelect(data []byte) ([]string, []gachaCost, []gachaSelection, bool, error) {
	fs, err := pbwire.Decode(data)
	if err != nil {
		return nil, nil, nil, false, err
	}
	var slots []string
	var opts []gachaCost
	var cur []gachaSelection
	var unlim bool
	for _, f := range fs {
		switch {
		case f.Num == 2 && f.Wire == 2:
			slot := protoStringField(f.Data, 1)
			itemID, kind, _ := parseGachaItem(gachaBytes(f.Data, 2))
			if slot == "" || itemID == "" {
				continue
			}
			if kind == "" {
				kind = "BattleSuit"
			}
			cur = append(cur, gachaSelection{slot: slot, id: itemID, kind: kind})
		case f.Num == 3 && f.Wire == 2:
			slots = append(slots, string(f.Data))
		case f.Num == 4 && f.Wire == 2:
			id, kind, count := parseGachaItem(f.Data)
			if id != "" {
				opts = append(opts, gachaCost{id: id, kind: kind, count: count})
			}
		case f.Num == 5 && f.Wire == 0:
			unlim = f.Var != 0
		}
	}
	return slots, opts, cur, unlim, nil
}

// selection 取某占位槽位当前选中的 UP 物品。
func (p *gachaPool) selection(slot string) (gachaSelection, bool) {
	for _, sel := range p.selectCur {
		if sel.slot == slot {
			return sel, true
		}
	}
	return gachaSelection{}, false
}

// effectiveRewards 把自选占位行替换成选中的 UP 物品（权重沿用占位权重）；未选的槽位不参与抽奖。
func (p *gachaPool) effectiveRewards() []gachaReward {
	out := make([]gachaReward, 0, len(p.rewards)+len(p.placeholders))
	out = append(out, p.rewards...)
	for _, ph := range p.placeholders {
		sel, ok := p.selection(ph.id)
		if !ok {
			continue
		}
		kind := sel.kind
		if kind == "" {
			kind = "BattleSuit"
		}
		out = append(out, gachaReward{id: sel.id, kind: kind, count: 1, weight: ph.weight})
	}
	return out
}

// paymentFor 计算一次抽卡（unit.mult 抽）的实际扣费：
// unit 有 #3 Payments 时按每条 count × 抽数；无 #3 时按池 #11 CostItem × unit.#5 CostItemQty。
func (p *gachaPool) paymentFor(u gachaUnit) []gachaCost {
	if len(u.costs) > 0 {
		out := make([]gachaCost, 0, len(u.costs))
		for _, c := range u.costs {
			out = append(out, gachaCost{id: c.id, kind: c.kind, count: c.count * u.mult})
		}
		return out
	}
	qty := u.costItemQty
	if qty == 0 {
		qty = u.mult
	}
	if p.ticketID == "" || qty == 0 {
		return nil
	}
	return []gachaCost{{id: p.ticketID, kind: p.ticketKind, count: qty}}
}

func parseGachaPromise(data []byte) (gachaPromise, error) {
	p := gachaPromise{raw: data}
	fs, err := pbwire.Decode(data)
	if err != nil {
		return p, err
	}
	for _, f := range fs {
		switch {
		case f.Num == 1 && f.Wire == 0:
			p.total = f.Var
		case f.Num == 2 && f.Wire == 0:
			p.remain = f.Var
		case f.Num == 3 && f.Wire == 2:
			var cfg struct {
				Rarity     string `json:"Rarity"`
				RewardType string `json:"RewardType"`
			}
			if raw := gachaBytes(f.Data, 2); len(raw) > 0 {
				_ = json.Unmarshal(raw, &cfg)
			}
			switch cfg.Rarity {
			case "SSR":
				p.level = 2
			case "SR":
				p.level = 1
			}
			p.rewardType = cfg.RewardType
		}
	}
	if p.total == 0 {
		p.total = p.remain
	}
	if p.remain == 0 {
		p.remain = p.total
	}
	return p, nil
}

func encodeGachaPromise(p gachaPromise) []byte {
	fs, err := pbwire.Decode(p.raw)
	if err != nil {
		return p.raw
	}
	var out []byte
	for _, f := range fs {
		if f.Num == 2 && f.Wire == 0 {
			out = pbwire.AppendUvarint(out, 2, p.remain)
			continue
		}
		out = appendField(out, f)
	}
	return out
}

func parseGachaReward(data []byte) (gachaReward, error) {
	item := gachaBytes(data, 1)
	r := gachaReward{}
	r.id, r.kind, r.count = parseGachaItem(item)
	fs, err := pbwire.Decode(data)
	if err != nil {
		return r, err
	}
	for _, f := range fs {
		if f.Num == 2 && f.Wire == 5 {
			r.weight = float64(math.Float32frombits(binary.LittleEndian.Uint32(f.Fixed)))
		}
	}
	if r.id == "" || r.kind == "" {
		return r, errors.New("gacha reward row missing item")
	}
	if r.count == 0 {
		r.count = 1
	}
	return r, nil
}

func parseGachaCounter(s string) (string, uint64, error) {
	i := strings.LastIndex(s, ":")
	if i <= 0 {
		return "", 0, fmt.Errorf("invalid gacha counter %q", s)
	}
	n, err := strconv.ParseUint(s[i+1:], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("invalid gacha counter %q", s)
	}
	return s[:i], n, nil
}

func parseGachaPool(id string, body []byte) (*gachaPool, error) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return nil, err
	}
	p := &gachaPool{id: id, fields: fields, luckAt: -1, ticketAt: -1, drawAt: -1, counterAt: -1, selectAt: -1}
	var weight, placeholders float64
	for i, f := range fields {
		switch f.Num {
		case 3:
			if f.Wire != 2 {
				continue
			}
			u, err := parseGachaUnit(f.Data)
			if err != nil {
				return nil, fmt.Errorf("pool %s: %w", id, err)
			}
			p.units = append(p.units, u)
		case 4:
			if f.Wire != 2 {
				continue
			}
			pr, err := parseGachaPromise(f.Data)
			if err != nil {
				return nil, fmt.Errorf("pool %s promise: %w", id, err)
			}
			p.promises = append(p.promises, pr)
			p.promiseAt = append(p.promiseAt, i)
		case 6:
			if f.Wire == 0 {
				p.draws, p.drawAt = f.Var, i
			}
		case 7:
			// #7 GachaEvent：{1:"GachaEvent", 2: JSON}，JSON 里的 ExchangeID 指向 ItemExchange 表。
			if f.Wire == 2 {
				if raw := gachaBytes(f.Data, 2); len(raw) > 0 {
					var meta struct {
						ExchangeID string `json:"ExchangeID"`
					}
					if json.Unmarshal(raw, &meta) == nil {
						p.exchangeID = meta.ExchangeID
					}
				}
			}
		case 9:
			if f.Wire == 2 {
				p.luckID, p.luckKind, _ = parseGachaItem(f.Data)
				p.luckAt = i
			}
		case 10:
			if f.Wire == 2 {
				p.counterAt = i
				key, n, err := parseGachaCounter(string(f.Data))
				if err != nil {
					return nil, fmt.Errorf("pool %s: %w", id, err)
				}
				p.counterID, p.counter = key, n
			}
		case 11:
			if f.Wire == 2 {
				p.ticketID, p.ticketKind, _ = parseGachaItem(f.Data)
				p.ticketAt = i
			}
		case 13:
			if f.Wire != 2 {
				continue
			}
			r, err := parseGachaReward(f.Data)
			if err != nil {
				return nil, fmt.Errorf("pool %s reward: %w", id, err)
			}
			switch r.kind {
			case "Luck":
				// 保底货币：权重固定 1.0，数量即每抽获得数；不参与抽奖。
				p.luckGain = r.count
				if p.luckID == "" {
					p.luckID, p.luckKind = r.id, r.kind
				}
				continue
			case "Placeholder":
				// 自选池占位行：权重即该槽位的 UP 权重；选中后 effectiveRewards 把它换成选中物品。
				p.placeholders = append(p.placeholders, r)
				placeholders += r.weight
				continue
			}
			weight += r.weight
			p.rewards = append(p.rewards, r)
		case 15:
			if f.Wire != 2 {
				continue
			}
			slots, opts, cur, unlim, err := parseGachaSelect(f.Data)
			if err != nil {
				return nil, fmt.Errorf("pool %s select: %w", id, err)
			}
			p.selectAt = i
			p.selectSlots = slots
			p.selectOptions = opts
			p.selectCur = cur
			p.selectUnlim = unlim
		}
	}
	if len(p.units) == 0 {
		return nil, fmt.Errorf("pool %s: no unit", id)
	}
	if len(p.rewards) == 0 {
		return nil, fmt.Errorf("pool %s: no reward", id)
	}
	if math.Abs(weight+placeholders-1) > 1e-3 {
		return nil, fmt.Errorf("pool %s: reward weights sum to %g (placeholder %g)", id, weight, placeholders)
	}
	return p, nil
}

// parseGachaPools 解析 /login 模块 6 里的全部池配置（按池 id 索引）。
func parseGachaPools(login []byte) (map[string]*gachaPool, error) {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, err
	}
	_, _, module, err := loginModule(blocks, 6)
	if err != nil {
		return nil, err
	}
	if module == nil {
		return nil, errors.New("gacha module missing")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return nil, err
	}
	pools := make(map[string]*gachaPool, len(entries))
	for _, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		id := protoStringField(e.Data, 1)
		if id == "" {
			continue
		}
		p, err := parseGachaPool(id, gachaBytes(e.Data, 2))
		if err != nil {
			return nil, err
		}
		pools[id] = p
	}
	return pools, nil
}

func (p *gachaPool) findUnit(name string) (gachaUnit, bool) {
	for _, u := range p.units {
		if u.name == name {
			return u, true
		}
	}
	return gachaUnit{}, false
}

// setLoginModule 把模块 num 的数据写回 #2 块列表（该块不存在时追加到末尾）。
func setLoginModule(blocks []pbwire.Field, idx, num int, module []byte) ([]pbwire.Field, error) {
	if idx >= 0 {
		var ok bool
		blocks[idx].Data, ok = pbwire.ReplaceBytes(blocks[idx].Data, num, module)
		if !ok {
			return nil, fmt.Errorf("module %d field missing", num)
		}
		return blocks, nil
	}
	wrapped := pbwire.AppendBytes(nil, num, module)
	return append(blocks, pbwire.Field{Num: 2, Wire: 2, Data: wrapped}), nil
}

// rewardLevel 用物品表（items.csv）的稀有度列：0=R 1=SR 2=SSR。
func (s *Server) rewardLevel(id, kind string) int {
	want := ""
	switch kind {
	case "BattleSuit":
		want = "suit"
	case "Artifact":
		want = "artifact"
	}
	if want == "" {
		return -1
	}
	for _, it := range s.items {
		if it.ID == id && it.Kind == want {
			if n, err := strconv.Atoi(it.Rarity); err == nil && n >= 0 {
				return n
			}
		}
	}
	return -1
}

// pickGachaReward uses the published pool weights; ownership affects only settlement.
func (s *Server) pickGachaReward(pool *gachaPool, draw float64) gachaReward {
	var rewards []gachaReward
	for _, r := range pool.effectiveRewards() {
		if r.weight > 0 {
			rewards = append(rewards, r)
		}
	}
	if len(rewards) == 0 {
		return gachaReward{}
	}
	list := rewards
	best := 0
	for _, pr := range pool.promises {
		if pr.remain > 1 || pr.level <= best {
			continue
		}
		var matches []gachaReward
		for _, r := range rewards {
			if (pr.rewardType == "" || r.kind == pr.rewardType) && s.rewardLevel(r.id, r.kind) >= pr.level {
				matches = append(matches, r)
			}
		}
		if len(matches) > 0 {
			list, best = matches, pr.level
		}
	}
	var total float64
	for _, r := range list {
		total += r.weight
	}
	x := draw * total
	for _, r := range list {
		if x < r.weight {
			return r
		}
		x -= r.weight
	}
	return list[len(list)-1]
}

// updateGachaPromises 根据本抽结果推进保底：抽到 >= 该稀有度重置为 total，否则 remain-1。
func (p *gachaPool) updateGachaPromises(kind string, level int) {
	for i := range p.promises {
		pr := &p.promises[i]
		hit := level >= pr.level && (pr.rewardType == "" || pr.rewardType == kind)
		switch {
		case hit:
			pr.remain = pr.total
		case pr.remain > 1:
			pr.remain--
		default:
			pr.remain = 1
		}
	}
}

// makeGachaInstance 用抓包得到的真实实例模板（gacha_play / gacha_play2 的奖励记录）造一个新实例。
func makeGachaInstance(template []byte, r gachaReward, uid, rarity string, now uint64) (owned, revealed []byte, err error) {
	// Delta #1 -> #1 -> first #1 -> #2 -> #2: observed instance template.
	state := gachaBytes(gachaBytes(gachaBytes(gachaBytes(gachaBytes(template, 1), 1), 1), 2), 2)
	fs, err := pbwire.Decode(state)
	if err != nil || protoStringField(state, 4) != r.kind {
		return nil, nil, errors.New("missing gacha instance template")
	}
	var hasRarity bool
	for _, f := range fs {
		switch {
		case f.Num == 1 && f.Wire == 2:
			f.Data = []byte(uid)
		case f.Num == 2 && f.Wire == 2:
			f.Data = []byte(r.id)
		case f.Num == 5 && f.Wire == 2 && protoStringField(f.Data, 1) == "Rarity":
			f.Data = gachaEntry("Rarity", []byte(rarity))
			hasRarity = true
		case f.Num == 6 && f.Wire == 0:
			continue
		case f.Num == 7 && f.Wire == 0:
			f.Var = now
		}
		owned = appendField(owned, f)
	}
	if !hasRarity {
		return nil, nil, errors.New("missing gacha template rarity")
	}
	if r.kind == "BattleSuit" {
		kv := itemCustomDataMap(owned)
		if normalizeSuitSlots(kv) {
			owned, _, err = setSuitCustomData(owned, kv)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	revealed = pbwire.AppendUvarint(append([]byte(nil), owned...), 6, 1)
	return owned, revealed, nil
}

// gachaRewardRecord 构造一条抽卡奖励记录（#1 物品 + #2 新实例状态；Luck 等没有实例）。
func gachaRewardRecord(id, kind string, state []byte) []byte {
	item := pbwire.AppendBytes(nil, 1, itemMsg(id, kind, 1))
	out := pbwire.AppendBytes(nil, 1, item)
	if state != nil {
		item = pbwire.AppendBytes(nil, 2, state)
	}
	return pbwire.AppendBytes(out, 2, item)
}

// syncAllPoolBalances 把背包里 #9（保底货币）/ #11（抽卡货币）的真实余额回写到全部池配置。
func syncAllPoolBalances(login []byte) ([]byte, error) {
	inv, err := Inventory(login)
	if err != nil {
		return login, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, err
	}
	idx, _, module, err := loginModule(blocks, 6)
	if err != nil {
		return login, err
	}
	if idx < 0 {
		return login, errors.New("gacha module missing")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return login, err
	}
	changed := false
	for i := range entries {
		if entries[i].Num != 1 || entries[i].Wire != 2 {
			continue
		}
		id := protoStringField(entries[i].Data, 1)
		p, err := parseGachaPool(id, gachaBytes(entries[i].Data, 2))
		if err != nil {
			continue
		}
		poolChanged := false
		if p.luckAt >= 0 && p.luckID != "" {
			if _, _, cur := parseGachaItem(p.fields[p.luckAt].Data); cur != have[p.luckID] {
				p.fields[p.luckAt].Data = itemMsg(p.luckID, p.luckKind, have[p.luckID])
				poolChanged = true
			}
		}
		if p.ticketAt >= 0 && p.ticketID != "" {
			if _, _, cur := parseGachaItem(p.fields[p.ticketAt].Data); cur != have[p.ticketID] {
				p.fields[p.ticketAt].Data = itemMsg(p.ticketID, p.ticketKind, have[p.ticketID])
				poolChanged = true
			}
		}
		if poolChanged {
			entries[i].Data = gachaEntry(id, encodeFields(p.fields))
			changed = true
		}
	}
	if !changed {
		return login, nil
	}
	if blocks, err = setLoginModule(blocks, idx, 6, encodeFields(entries)); err != nil {
		return login, err
	}
	return rebuildBlk2(top, blocks), nil
}

// refreshGachaAffordable 按当前背包重算模块 6 各池 unit 的 #4 Affordable。
// 协议（Pinkcore.Heros.Rest.Gacha.Types.Unit）：#1 id、#2 count（抽数）、#3 payments（每抽消耗）、
// #4 affordable（bool）、#5 costItemQty、#6 meta。客户端 GachaPlayUtility.ClickGachaUnit 用
// #4 判断能否抽卡：false 直接弹「资源不足/是否前往商店」，请求根本不会发出。
// 抓包快照里只有当时买得起的 unit 带 #4=1（GachaResident unit01），其余缺省（false），
// 所以库存变动后按 s.gachaPayment（payments×抽数 / CostItem×CostItemQty / ExchangeID 折算）重算。
func (s *Server) refreshGachaAffordable(login []byte) ([]byte, error) {
	inv, err := Inventory(login)
	if err != nil {
		return login, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, err
	}
	idx, _, module, err := loginModule(blocks, 6)
	if err != nil {
		return login, err
	}
	if idx < 0 {
		return login, errors.New("gacha module missing")
	}
	entries, err := pbwire.Decode(module)
	if err != nil {
		return login, err
	}
	changed := false
	for i := range entries {
		if entries[i].Num != 1 || entries[i].Wire != 2 {
			continue
		}
		id := protoStringField(entries[i].Data, 1)
		pool, err := parseGachaPool(id, gachaBytes(entries[i].Data, 2))
		if err != nil {
			continue
		}
		poolChanged := false
		for j := range pool.fields {
			if pool.fields[j].Num != 3 || pool.fields[j].Wire != 2 {
				continue
			}
			u, ok := pool.findUnit(protoStringField(pool.fields[j].Data, 1))
			if !ok {
				continue
			}
			afford := uint64(0)
			if costAffordable(s.gachaPayment(pool, u, have), have) {
				afford = 1
			}
			if ub, ch := setUnitAffordable(pool.fields[j].Data, afford); ch {
				pool.fields[j].Data = ub
				poolChanged = true
			}
		}
		if poolChanged {
			entries[i].Data = gachaEntry(id, encodeFields(pool.fields))
			changed = true
		}
	}
	if !changed {
		return login, nil
	}
	if blocks, err = setLoginModule(blocks, idx, 6, encodeFields(entries)); err != nil {
		return login, err
	}
	return rebuildBlk2(top, blocks), nil
}

// setUnitAffordable 重写一个 unit 包装（{1: name, 2: Unit}）里的 #4 Affordable；无变化返回 ok=false。
func setUnitAffordable(wrapper []byte, afford uint64) ([]byte, bool) {
	inner := gachaBytes(wrapper, 2)
	fs, err := pbwire.Decode(inner)
	if err != nil || len(fs) == 0 {
		return nil, false
	}
	has := false
	cur := uint64(0)
	out := make([]pbwire.Field, 0, len(fs)+1)
	for _, f := range fs {
		if f.Num == 4 && f.Wire == 0 {
			has = true
			cur = f.Var
			f.Var = afford
		}
		out = append(out, f)
	}
	if has && cur == afford {
		return nil, false
	}
	if !has {
		if afford == 0 {
			return nil, false // bool 缺省即 false，保持原样
		}
		out = append(out, pbwire.Field{Num: 4, Wire: 0, Var: afford})
	}
	outerFs, err := pbwire.Decode(wrapper)
	if err != nil {
		return nil, false
	}
	newInner := encodeFields(out)
	var rebuilt []byte
	for _, f := range outerFs {
		if f.Num == 2 && f.Wire == 2 {
			f.Data = newInner
		}
		rebuilt = appendField(rebuilt, f)
	}
	return rebuilt, true
}

// handleGachaPlay 处理所有抽卡入口：/gacha/play、/gacha/play/{pool}、/gacha_accessory/play/{pool}。
// 教学阶段（cleared102 之前）仍回放抓包；之后一律走真实事务（模块 6 池配置）。
func (s *Server) handleGachaPlay(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	poolID := protoStringField(reqBody, 1)
	if poolID == "" {
		for _, prefix := range []string{"/gacha/play/", "/gacha_accessory/play/"} {
			if strings.HasPrefix(r.URL.Path, prefix) {
				poolID = strings.TrimPrefix(r.URL.Path, prefix)
				break
			}
		}
	}
	unitName := protoStringField(reqBody, 2)

	s.mu.Lock()
	if s.isAccessoryPoolLocked(poolID) {
		delta, status, err := s.commitAccessoryDrawLocked(poolID, mathrand.Float64)
		s.mu.Unlock()
		if err != nil {
			s.log.Warn("gacha accessory draw rejected", "pool", poolID, "status", status, "err", err)
		}
		if status != http.StatusOK {
			http.Error(w, err.Error(), status)
			return
		}
		s.log.Info("gacha accessory draw", "pool", poolID, "resp_bytes", len(delta))
		writeProto(w, delta)
		return
	}
	if !s.cleared102 {
		// 教学引导抽卡：仍回放抓包（真实事务只从 1-2 通关之后开始）。
		if s.usesFreshStart() && s.gachaCount >= 2 {
			s.mu.Unlock()
			http.Error(w, "tutorial summons already completed", http.StatusConflict)
			return
		}
		s.gachaCount++
		if err := s.syncGuideDrawsLocked(false); err != nil {
			s.gachaCount--
			s.mu.Unlock()
			writeErr(w, err)
			return
		}
		body := s.gachaPlayBody
		if s.gachaCount > 1 && len(s.gachaPlay2Body) > 0 {
			body = s.gachaPlay2Body
		}
		merged := s.storageState
		if len(s.postGachaStorage) > 0 {
			merged = mergeStorage(s.storageState, s.postGachaStorage)
			s.storageState = merged
		}
		if len(s.postGachaStorage) > 0 {
			s.saveState(merged)
		}
		s.saveProgressLocked()
		s.mu.Unlock()
		body = s.stampDelta(s.projectTutorialDelta(body))
		s.log.Info("gacha play (tutorial replay)", "path", r.URL.Path, "req_bytes", len(reqBody), "resp_bytes", len(body))
		writeProto(w, body)
		return
	}
	delta, status, err := s.commitGachaDrawLocked(poolID, unitName, mathrand.Float64)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("gacha draw rejected", "pool", poolID, "unit", unitName, "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("gacha draw", "pool", poolID, "unit", unitName, "resp_bytes", len(delta))
	writeProto(w, delta)
}

// commitGachaDrawLocked 负责一次完整抽卡事务：校验消耗 → 抽奖 → 落实例/发货币 → 回写池配置与存档。
func (s *Server) commitGachaDrawLocked(poolID, unitName string, rng func() float64) ([]byte, int, error) {
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	pool := pools[poolID]
	if pool == nil {
		return nil, http.StatusNotImplemented, fmt.Errorf("gacha pool %q not configured", poolID)
	}
	unit, ok := pool.findUnit(unitName)
	if !ok {
		return nil, http.StatusBadRequest, fmt.Errorf("gacha unit %q not in %s", unitName, poolID)
	}
	inv, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := make(map[string]uint64, len(inv))
	for _, it := range inv {
		have[it.ID] = it.Count
	}
	payment := s.gachaPayment(pool, unit, have)
	for _, c := range payment {
		if have[c.id] < c.count {
			return nil, http.StatusConflict, fmt.Errorf("not enough %s (%d < %d)", c.id, have[c.id], c.count)
		}
	}

	// 现有实例：套装按 uid 判重，神器每次新生成 uid。
	_, baseBlocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_, _, suitModule, err := loginModule(baseBlocks, 5)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	_, _, artModule, err := loginModule(baseBlocks, 7)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	owned := map[string]bool{}
	suitStates := ownedSuitStates(suitModule)
	for _, e := range gachaEntriesOf(suitModule) {
		uid := protoStringField(e.Data, 1)
		if uid == "" {
			continue
		}
		owned[uid] = true
		if inner := gachaBytes(e.Data, 2); inner != nil {
			if id := protoStringField(inner, 2); id != "" {
				owned[id] = true
			}
		}
	}
	artUIDs := map[string]bool{}
	for _, e := range gachaEntriesOf(artModule) {
		if uid := protoStringField(e.Data, 1); uid != "" {
			artUIDs[uid] = true
		}
	}

	now := uint64(time.Now().Unix())
	suitAdd, artAdd := []byte(nil), []byte(nil)
	var records [][]byte
	var gains []gachaCost
	mode := s.gachaModeForLocked(poolID)
	modeOn := gachaModeApplies(mode, unit.mult)
	for n := uint64(0); n < unit.mult; n++ {
		var r gachaReward
		picked := false
		if modeOn {
			r, picked = s.pickGachaModeReward(pool, mode, rng(), owned)
		}
		if !picked {
			r = s.pickGachaReward(pool, rng())
			if r.id == "" {
				return nil, http.StatusConflict, errors.New("gacha pool has no positive-weight reward")
			}
		}
		level := s.rewardLevel(r.id, r.kind)
		rlevel := 0
		if level > 0 {
			rlevel = level
		}
		pool.updateGachaPromises(r.kind, rlevel)
		switch r.kind {
		case "BattleSuit":
			// 重复角色：不新增实例，按觉醒规则自动折算为铭印。
			if ownedState, dup := suitStates[r.id]; dup {
				itemID, qty, err := s.duplicateSuitInscription(r.id, ownedState, gachaSuitEnergyPerDup)
				if err != nil {
					return nil, http.StatusServiceUnavailable, err
				}
				gains = append(gains, gachaCost{itemID, suitEnergyKind, qty})
				// 客户端（ReceiveBackendReward._GetPlayGachaEvents）只按 source 物品决定结果卡/演出；
				// 重复战装必须把 BattleSuit 作为 source，真正入账的铭印放在 items 里，
				// 否则 source 是非实例物品会被整条丢弃 → GachaFlowEvent[] 为空 → 抽卡流程越界回退。
				records = append(records, gachaGainRecord(r.id, r.kind, 1, itemID, suitEnergyKind, qty))
				continue
			}
			uid := r.id
			ownedState, popup, err := makeGachaInstance(s.gachaPlay2Body, r, uid, strconv.Itoa(rlevel), now)
			if err != nil {
				return nil, http.StatusServiceUnavailable, err
			}
			suitAdd = pbwire.AppendBytes(suitAdd, 1, gachaEntry(uid, ownedState))
			owned[uid] = true
			suitStates[r.id] = ownedState
			records = append(records, gachaRewardRecord(r.id, r.kind, popup))
		case "Artifact":
			uid, err := newArtifactUID(artUIDs)
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
			ownedState, popup, err := makeGachaInstance(s.gachaPlayBody, r, uid, strconv.Itoa(rlevel), now)
			if err != nil {
				return nil, http.StatusServiceUnavailable, err
			}
			artAdd = pbwire.AppendBytes(artAdd, 1, gachaEntry(uid, ownedState))
			artUIDs[uid] = true
			records = append(records, gachaRewardRecord(r.id, r.kind, popup))
		case "Luck":
			// 理论上不会进到这里（Luck 行已在解析阶段剔除）。
		default:
			// 其他 kind（非实例物品）直接进背包。
			gains = append(gains, gachaCost{r.id, r.kind, r.count})
			records = append(records, gachaRewardRecord(r.id, r.kind, nil))
		}
	}
	// 保底货币：每抽 pool.luckGain 个。
	var luckGain uint64
	if pool.luckID != "" && pool.luckGain > 0 {
		luckGain = pool.luckGain * unit.mult
		for n := uint64(0); n < unit.mult; n++ {
			records = append(records, gachaRewardRecord(pool.luckID, "Luck", nil))
		}
	}

	// 背包改动：消耗、非实例奖励、保底货币。
	login := s.loginBody
	for _, c := range payment {
		if login, _, err = GiveItem(login, c.id, c.kind, -int64(c.count)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		have[c.id] -= c.count
	}
	for _, g := range gains {
		if login, _, err = GiveItem(login, g.id, g.kind, int64(g.count)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		have[g.id] += g.count
	}
	if luckGain > 0 {
		if login, _, err = GiveItem(login, pool.luckID, pool.luckKind, int64(luckGain)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		have[pool.luckID] += luckGain
	}

	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	suitIdx, _, _, _ := loginModule(blocks, 5)
	artIdx, _, _, _ := loginModule(blocks, 7)
	// 池状态回写：保底计数、抽数、计数键、余额。
	for i := range pool.promises {
		pool.fields[pool.promiseAt[i]].Data = encodeGachaPromise(pool.promises[i])
	}
	if pool.drawAt >= 0 {
		pool.fields[pool.drawAt].Var = pool.draws + unit.mult
	} else {
		// 原抓包该池没有 #6（累计抽数），首次抽卡时补一个。
		pool.fields = append(pool.fields, pbwire.Field{Num: 6, Wire: 0, Var: pool.draws + unit.mult})
		pool.drawAt = len(pool.fields) - 1
	}
	if pool.counterAt >= 0 {
		key := pool.counterID
		if key == "" {
			key = poolID
		}
		pool.fields[pool.counterAt].Data = []byte(fmt.Sprintf("%s:%d", key, pool.counter+unit.mult))
	}
	if pool.luckAt >= 0 && pool.luckID != "" {
		pool.fields[pool.luckAt].Data = itemMsg(pool.luckID, pool.luckKind, have[pool.luckID])
	}
	if pool.ticketAt >= 0 && pool.ticketID != "" {
		pool.fields[pool.ticketAt].Data = itemMsg(pool.ticketID, pool.ticketKind, have[pool.ticketID])
	}
	newPoolBody := gachaEntry(poolID, encodeFields(pool.fields))

	// 模块 6 整块重建（只替换本池条目）。
	modIdx, _, poolModule, err := loginModule(blocks, 6)
	if err != nil || modIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("gacha module missing")
	}
	poolEntries, err := pbwire.Decode(poolModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	replaced := false
	for i := range poolEntries {
		if poolEntries[i].Num == 1 && poolEntries[i].Wire == 2 && protoStringField(poolEntries[i].Data, 1) == poolID {
			poolEntries[i].Data = newPoolBody
			replaced = true
		}
	}
	if !replaced {
		poolEntries = append(poolEntries, pbwire.Field{Num: 1, Wire: 2, Data: newPoolBody})
	}
	if blocks, err = setLoginModule(blocks, modIdx, 6, encodeFields(poolEntries)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if len(suitAdd) > 0 {
		if blocks, err = setLoginModule(blocks, suitIdx, 5, append(append([]byte(nil), mustModule(blocks, suitIdx, 5)...), suitAdd...)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	if len(artAdd) > 0 {
		if blocks, err = setLoginModule(blocks, artIdx, 7, append(append([]byte(nil), mustModule(blocks, artIdx, 7)...), artAdd...)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	updated := rebuildBlk2(top, blocks)
	// 抽卡改变了库存：重算所有 unit 的 #4 Affordable，让下一次登录/增量里的池配置与余额一致。
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	// 蜜室（Eros）人物解锁：新抽到的战装对应人物在模块 22 置 unlock=1。
	erosChanged := false
	if synced, b2, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated = synced
		blocks = b2
		erosChanged = true
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	// 响应 delta：奖励记录组 + 背包 + 新增实例模块 + 池模块 + 修订号。
	group := []byte(nil)
	for _, rec := range records {
		group = pbwire.AppendBytes(group, 1, rec)
	}
	delta := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 1, group))
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	if len(suitAdd) > 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 5, mustModule(blocks, suitIdx, 5)))
	}
	if len(artAdd) > 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 7, mustModule(blocks, artIdx, 7)))
	}
	delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 6, mustModule(blocks, modIdx, 6)))
	if erosChanged {
		delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleGachaSelect 处理自选 UP 卡池的选择保存：POST /gacha/select。
func (s *Server) handleGachaSelect(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitGachaSelectLocked(reqBody)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("gacha select rejected", "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("gacha select", "req_bytes", len(reqBody), "resp_bytes", len(delta))
	writeProto(w, delta)
}

// commitGachaSelectLocked 把请求里的自选槽位写回池 #15.#2 CurrentSelections，返回模块 6 增量。
func (s *Server) commitGachaSelectLocked(reqBody []byte) ([]byte, int, error) {
	poolID := protoStringField(reqBody, 1)
	var sels []gachaSelection
	if fs, err := pbwire.Decode(reqBody); err == nil {
		for _, f := range fs {
			if f.Num != 2 || f.Wire != 2 {
				continue
			}
			slot := protoStringField(f.Data, 1)
			itemID, kind, _ := parseGachaItem(gachaBytes(f.Data, 2))
			if slot == "" || itemID == "" {
				continue
			}
			if kind == "" {
				kind = "BattleSuit"
			}
			sels = append(sels, gachaSelection{slot: slot, id: itemID, kind: kind})
		}
	}
	if poolID == "" || len(sels) == 0 {
		return nil, http.StatusBadRequest, errors.New("gacha select: missing eventId or selections")
	}
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	pool := pools[poolID]
	if pool == nil {
		return nil, http.StatusNotImplemented, fmt.Errorf("gacha pool %q not configured", poolID)
	}
	if pool.selectAt < 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("gacha pool %q has no select", poolID)
	}
	slotOK := map[string]bool{}
	for _, sl := range pool.selectSlots {
		slotOK[sl] = true
	}
	optOK := map[string]bool{}
	for _, o := range pool.selectOptions {
		optOK[o.id] = true
	}
	for _, sel := range sels {
		if !slotOK[sel.slot] {
			return nil, http.StatusBadRequest, fmt.Errorf("gacha select: unknown placeholder %q", sel.slot)
		}
		if len(optOK) > 0 && !optOK[sel.id] {
			return nil, http.StatusBadRequest, fmt.Errorf("gacha select: item %q not selectable in %s", sel.id, poolID)
		}
	}
	// 重写 #15：保留 #1/#3/#4/#5，把本次选择与已有选择合并后整体重写 #2 CurrentSelections 地图。
	merged := map[string]gachaSelection{}
	var order []string
	for _, cur := range pool.selectCur {
		if _, ok := merged[cur.slot]; !ok {
			order = append(order, cur.slot)
		}
		merged[cur.slot] = cur
	}
	for _, sel := range sels {
		if _, ok := merged[sel.slot]; !ok {
			order = append(order, sel.slot)
		}
		merged[sel.slot] = sel
	}
	selFields, err := pbwire.Decode(pool.fields[pool.selectAt].Data)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var out []pbwire.Field
	for _, f := range selFields {
		if f.Num == 2 && f.Wire == 2 {
			continue
		}
		out = append(out, f)
	}
	for _, slot := range order {
		sel := merged[slot]
		item := itemMsg(sel.id, sel.kind, 1)
		entry := pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(sel.slot)), 2, item)
		out = append(out, pbwire.Field{Num: 2, Wire: 2, Data: entry})
	}
	pool.fields[pool.selectAt].Data = encodeFields(out)

	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	modIdx, _, poolModule, err := loginModule(blocks, 6)
	if err != nil || modIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("gacha module missing")
	}
	poolEntries, err := pbwire.Decode(poolModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	newPoolBody := gachaEntry(poolID, encodeFields(pool.fields))
	replaced := false
	for i := range poolEntries {
		if poolEntries[i].Num == 1 && poolEntries[i].Wire == 2 && protoStringField(poolEntries[i].Data, 1) == poolID {
			poolEntries[i].Data = newPoolBody
			replaced = true
		}
	}
	if !replaced {
		return nil, http.StatusInternalServerError, fmt.Errorf("gacha pool %q entry not found in module 6", poolID)
	}
	if blocks, err = setLoginModule(blocks, modIdx, 6, encodeFields(poolEntries)); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 6, mustModule(blocks, modIdx, 6)))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// gachaEntriesOf 把「#1 条目列表」模块数据解成条目字段。
func gachaEntriesOf(module []byte) []pbwire.Field {
	if len(module) == 0 {
		return nil
	}
	fs, err := pbwire.Decode(module)
	if err != nil {
		return nil
	}
	out := fs[:0]
	for _, f := range fs {
		if f.Num == 1 && f.Wire == 2 {
			out = append(out, f)
		}
	}
	return out
}

// mustModule 取 blocks[idx] 里模块 num 的最新数据（写回后重新解出）。
func mustModule(blocks []pbwire.Field, idx, num int) []byte {
	if idx >= 0 && idx < len(blocks) {
		if b := gachaBytes(blocks[idx].Data, num); b != nil {
			return b
		}
	}
	// 模块原先不存在（已追加到末尾）：从最后一块找。
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Num == 2 && blocks[i].Wire == 2 {
			if b := gachaBytes(blocks[i].Data, num); b != nil {
				return b
			}
		}
	}
	return nil
}

// loginModule locates an independent player module inside the login snapshot.
func loginModule(blocks []pbwire.Field, num int) (int, []pbwire.Field, []byte, error) {
	for i, block := range blocks {
		if block.Num != 2 || block.Wire != 2 {
			continue
		}
		fs, err := pbwire.Decode(block.Data)
		if err != nil {
			return -1, nil, nil, err
		}
		for _, f := range fs {
			if f.Num == num && f.Wire == 2 {
				return i, fs, f.Data, nil
			}
		}
	}
	return -1, nil, nil, nil
}

func gachaBytes(body []byte, num int) []byte {
	fs, _ := pbwire.Decode(body)
	for _, f := range fs {
		if f.Num == num && f.Wire == 2 {
			return f.Data
		}
	}
	return nil
}

func gachaEntry(id string, value []byte) []byte {
	return pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte(id)), 2, value)
}

// newArtifactUID 生成 24 位 hex（12 字节随机，抓包里的神器 uid 形态）。
func newArtifactUID(existing map[string]bool) (string, error) {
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
	return "", errors.New("artifact uid collision")
}

// gachaGainRecord 构造一条「展示物品 source + 实际入账物品 items」的抽卡获得记录
// （GainItemInfo{ #1: ItemOutput{Item source}, #2: repeated ItemOutput{Item real} }）。
// 用于重复战装折算铭印：source 仍是原战装（客户端据此决定结果卡与演出），
// items 是真正入账的铭印。实测：若 source 直接填铭印，客户端会丢弃整条记录。
func gachaGainRecord(sourceID, sourceKind string, sourceQty uint64, realID, realKind string, realQty uint64) []byte {
	out := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 1, itemMsg(sourceID, sourceKind, sourceQty)))
	out = pbwire.AppendBytes(out, 2, pbwire.AppendBytes(nil, 1, itemMsg(realID, realKind, realQty)))
	return out
}

// gachaRewardRecordCount 同 gachaRewardRecord，但物品数量可指定（累计抽卡奖励用）。
func gachaRewardRecordCount(id, kind string, count uint64, state []byte) []byte {
	item := pbwire.AppendBytes(nil, 1, itemMsg(id, kind, count))
	out := pbwire.AppendBytes(nil, 1, item)
	second := item
	if state != nil {
		second = pbwire.AppendBytes(nil, 2, state)
	}
	return pbwire.AppendBytes(out, 2, second)
}

// gachaRefreshDeltaLocked 只回传 gacha 模块（模块 6）的状态刷新，用于幂等的「已领取 / 未达标」响应。
func (s *Server) gachaRefreshDeltaLocked() ([]byte, error) {
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, err
	}
	modIdx, _, _, err := loginModule(blocks, 6)
	if err != nil || modIdx < 0 {
		return nil, errors.New("gacha module missing")
	}
	delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 6, mustModule(blocks, modIdx, 6)))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, nil
}

// commitGachaRewardLocked 领取累计抽卡奖励（POST /gacha/reward）：请求 {1:eventId, 2:accuId}。
// 池字段 #5 = repeated AccumulateReward{1:Id, 2:Target, 3:Rewarded, 4:Rewards, 5:Meta}。
func (s *Server) commitGachaRewardLocked(reqBody []byte) ([]byte, int, error) {
	poolID := protoStringField(reqBody, 1)
	accuID := protoStringField(reqBody, 2)
	if poolID == "" || accuID == "" {
		return nil, http.StatusBadRequest, errors.New("gacha reward: missing eventId or accuId")
	}
	pools, err := parseGachaPools(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	pool := pools[poolID]
	if pool == nil {
		return nil, http.StatusNotImplemented, fmt.Errorf("gacha pool %q not configured", poolID)
	}
	accuIdx := -1
	for i, f := range pool.fields {
		if f.Num == 5 && f.Wire == 2 && protoStringField(f.Data, 1) == accuID {
			accuIdx = i
			break
		}
	}
	if accuIdx < 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("gacha reward %q not in pool %s", accuID, poolID)
	}
	entry, err := pbwire.Decode(pool.fields[accuIdx].Data)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var target uint64
	var rewarded bool
	var items []gachaCost
	for _, f := range entry {
		switch {
		case f.Num == 2 && f.Wire == 0:
			target = f.Var
		case f.Num == 3 && f.Wire == 0:
			rewarded = f.Var != 0
		case f.Num == 4 && f.Wire == 2:
			if id, kind, count := parseGachaItem(f.Data); id != "" {
				items = append(items, gachaCost{id: id, kind: kind, count: count})
			}
		}
	}
	// 已领取 / 未达标：客户端把非 2xx 当网络错误弹「UNKNOWN_CLIENT_ERROR (NET-RFT3)」，
	// 这里改为幂等 200，只回传 gacha 模块刷新（已领取标记/抽数），不发奖、不触发奖励展示。
	if rewarded {
		if delta, derr := s.gachaRefreshDeltaLocked(); derr == nil {
			return delta, http.StatusOK, nil
		}
		return nil, http.StatusConflict, fmt.Errorf("gacha reward %q already rewarded", accuID)
	}
	if pool.draws < target {
		if delta, derr := s.gachaRefreshDeltaLocked(); derr == nil {
			return delta, http.StatusOK, nil
		}
		return nil, http.StatusConflict, fmt.Errorf("gacha reward %q not reached (%d < %d)", accuID, pool.draws, target)
	}
	if len(items) == 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("gacha reward %q has no items", accuID)
	}

	login := s.loginBody
	var records [][]byte
	for _, it := range items {
		count := it.count
		if count == 0 {
			count = 1
		}
		if login, _, err = GiveItem(login, it.id, it.kind, int64(count)); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		records = append(records, gachaRewardRecordCount(it.id, it.kind, count, nil))
	}

	// 标记 #3 Rewarded = true 并重写该条 AccumulateReward。
	var out []pbwire.Field
	marked := false
	for _, f := range entry {
		if f.Num == 3 && f.Wire == 0 {
			f.Var = 1
			marked = true
		}
		out = append(out, f)
	}
	if !marked {
		out = append(out, pbwire.Field{Num: 3, Wire: 0, Var: 1})
	}
	pool.fields[accuIdx].Data = encodeFields(out)

	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	modIdx, _, poolModule, err := loginModule(blocks, 6)
	if err != nil || modIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("gacha module missing")
	}
	poolEntries, err := pbwire.Decode(poolModule)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	newPoolBody := gachaEntry(poolID, encodeFields(pool.fields))
	replaced := false
	for i := range poolEntries {
		if poolEntries[i].Num == 1 && poolEntries[i].Wire == 2 && protoStringField(poolEntries[i].Data, 1) == poolID {
			poolEntries[i].Data = newPoolBody
			replaced = true
		}
	}
	if !replaced {
		return nil, http.StatusInternalServerError, fmt.Errorf("gacha pool %q entry not found in module 6", poolID)
	}
	if blocks, err = setLoginModule(blocks, modIdx, 6, encodeFields(poolEntries)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	updated := rebuildBlk2(top, blocks)
	if refreshed, rerr := s.refreshGachaAffordable(updated); rerr == nil {
		updated = refreshed
		if _, b2, serr := splitBlk2(updated); serr == nil {
			blocks = b2
		}
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	group := []byte(nil)
	for _, rec := range records {
		group = pbwire.AppendBytes(group, 1, rec)
	}
	// 奖励展示走 PlayerUniversalResponse.Event.GainItemEvent（字段 4），不是 PlayGachaEvent（字段 1）；
	// 用 PlayGachaEvent 时客户端「获得奖励」条目为空。
	delta := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 6, mustModule(blocks, modIdx, 6)))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleGachaReward 处理累计抽卡奖励领取：POST /gacha/reward。
func (s *Server) handleGachaReward(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitGachaRewardLocked(reqBody)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("gacha reward rejected", "status", status, "err", err)
	}
	if status != http.StatusOK {
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("gacha reward claimed", "req_bytes", len(reqBody), "resp_bytes", len(delta))
	writeProto(w, delta)
}
