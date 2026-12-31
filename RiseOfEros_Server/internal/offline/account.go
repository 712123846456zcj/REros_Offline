package offline

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 本文件负责在 /login 响应（账号全量快照 protobuf）里定位并修改 GM 需要的数据块：
//   - 背包：top#2（账号快照）→ repeated #2 子块 → 其中子块内容为 #3（repeated 条目）
//     条目：{ 1: itemId, 2: { 1: itemId, 2: itemType, 3: count } }
//   - 邮箱：子块内容为 #10 → repeated #1 邮件条目
//     邮件：{ 1/2: id, 3: sentAt, 4: ?, 5: uid, 7: repeated 附件(同 Item 结构),
//             10: expireAt, 14: created, 15/16: key, 17: 标题, 18: 正文 }

// InvItem 是背包里的一个条目。
type InvItem struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Count uint64 `json:"count"`
}

// MailItem 是邮件里的附件。
type MailItem struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Count uint64 `json:"count"`
}

// Mail 是邮箱里的一封邮件（GM 视角）。
type Mail struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Body     string     `json:"body"`
	Items    []MailItem `json:"items"`
	SentAt   uint64     `json:"sent_at"`
	ExpireAt uint64     `json:"expire_at"`
}

// itemMsg 构造 Item 结构：{1: id, 2: type, 3: count}。
func itemMsg(id, typ string, count uint64) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(id))
	b = pbwire.AppendBytes(b, 2, []byte(typ))
	b = pbwire.AppendUvarint(b, 3, count)
	return b
}

// splitBlk2 取出 /login 顶层 #2（账号快照）并拆成字段列表。
func splitBlk2(login []byte) (top []pbwire.Field, blk2 []pbwire.Field, err error) {
	top, err = pbwire.Decode(login)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range top {
		if f.Num == 2 && f.Wire == 2 {
			blk2, err = pbwire.Decode(f.Data)
			if err != nil {
				return nil, nil, err
			}
			return top, blk2, nil
		}
	}
	return nil, nil, errors.New("login: top field 2 not found")
}

// rebuildBlk2 把修改后的 blk2 字段列表写回 login。
func rebuildBlk2(top []pbwire.Field, blk2 []pbwire.Field) []byte {
	blk2Bytes := encodeFields(blk2)
	var out []byte
	for _, f := range top {
		if f.Num == 2 && f.Wire == 2 {
			out = pbwire.AppendBytes(out, 2, blk2Bytes)
			continue
		}
		out = appendField(out, f)
	}
	return out
}

func encodeFields(fs []pbwire.Field) []byte {
	var out []byte
	for _, f := range fs {
		out = appendField(out, f)
	}
	return out
}

func appendField(out []byte, f pbwire.Field) []byte {
	switch f.Wire {
	case 0:
		return pbwire.AppendUvarint(out, f.Num, f.Var)
	case 1:
		return pbwire.AppendFixed64(out, f.Num, f.Fixed)
	case 2:
		return pbwire.AppendBytes(out, f.Num, f.Data)
	case 5:
		return pbwire.AppendFixed32(out, f.Num, f.Fixed)
	}
	return out
}

// blockFields 把 blk2 里第 i 个 #2 子块（按出现顺序）解码为字段列表。
func blockFields(blk2 []pbwire.Field, idx int) ([]pbwire.Field, error) {
	n := 0
	for _, f := range blk2 {
		if f.Num == 2 && f.Wire == 2 {
			if n == idx {
				return pbwire.Decode(f.Data)
			}
			n++
		}
	}
	return nil, errors.New("block index out of range")
}

func blockCount(blk2 []pbwire.Field) int {
	n := 0
	for _, f := range blk2 {
		if f.Num == 2 && f.Wire == 2 {
			n++
		}
	}
	return n
}

func setBlockFields(blk2 []pbwire.Field, idx int, fields []pbwire.Field) error {
	n := 0
	data := encodeFields(fields)
	for i, f := range blk2 {
		if f.Num == 2 && f.Wire == 2 {
			if n == idx {
				blk2[i].Data = data
				return nil
			}
			n++
		}
	}
	return errors.New("block index out of range")
}

// findInventoryBlock 找到背包子块：内容是 #3（repeated 条目），条目里含 "gold"/"gem"。
func findInventoryBlock(blk2 []pbwire.Field) int {
	for i := 0; i < blockCount(blk2); i++ {
		fs, err := blockFields(blk2, i)
		if err != nil {
			continue
		}
		for _, f := range fs {
			if f.Num != 3 || f.Wire != 2 {
				continue
			}
			entries, err := pbwire.Decode(f.Data)
			if err != nil {
				continue
			}
			hit := false
			for _, e := range entries {
				if e.Num != 1 || e.Wire != 2 {
					continue
				}
				ef, err := pbwire.Decode(e.Data)
				if err != nil || len(ef) == 0 || ef[0].Num != 1 {
					continue
				}
				switch string(ef[0].Data) {
				case "gold", "gem", "gacha_ticket_resident":
					hit = true
				}
			}
			if hit {
				return i
			}
		}
	}
	return -1
}

// findMailBlock recognizes the replay marker or the metadata-only mailbox
// left after removing all repeated #1 entries.
func findMailBlock(blk2 []pbwire.Field) int {
	for i := 0; i < blockCount(blk2); i++ {
		fs, err := blockFields(blk2, i)
		if err != nil {
			continue
		}
		for _, f := range fs {
			if f.Num != 10 || f.Wire != 2 {
				continue
			}
			entries, err := pbwire.Decode(f.Data)
			if err != nil {
				continue
			}
			var hasEntries, hasMetadata bool
			for _, e := range entries {
				if e.Num == 1 && e.Wire == 2 {
					hasEntries = true
					if bytesContains(e.Data, []byte("_mail:")) || bytesContains(e.Data, []byte("daily_offline:")) {
						return i
					}
				}
				if e.Num == 2 && e.Wire == 0 && e.Var > 0 {
					hasMetadata = true
				}
			}
			if !hasEntries && hasMetadata {
				return i
			}
		}
	}
	return -1
}

func replayMailTemplate(login []byte) []byte {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return nil
	}
	idx := findMailBlock(blocks)
	if idx < 0 {
		return nil
	}
	_, entries, err := mailEntriesField(blocks, idx)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if entry.Num == 1 && entry.Wire == 2 {
			return entry.Data
		}
	}
	return nil
}

func bytesContains(b, sub []byte) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		ok := true
		for j := 0; j < len(sub); j++ {
			if b[i+j] != sub[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// Inventory 读取背包条目。
func Inventory(login []byte) ([]InvItem, error) {
	_, blk2, err := splitBlk2(login)
	if err != nil {
		return nil, err
	}
	idx := findInventoryBlock(blk2)
	if idx < 0 {
		return nil, errors.New("inventory block not found")
	}
	fs, err := blockFields(blk2, idx)
	if err != nil {
		return nil, err
	}
	var out []InvItem
	for _, f := range fs {
		if f.Num != 3 || f.Wire != 2 {
			continue
		}
		entries, err := pbwire.Decode(f.Data)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Num != 1 || e.Wire != 2 {
				continue
			}
			ef, err := pbwire.Decode(e.Data)
			if err != nil {
				continue
			}
			var it InvItem
			for _, x := range ef {
				switch x.Num {
				case 1:
					it.ID = string(x.Data)
				case 2:
					sub, err := pbwire.Decode(x.Data)
					if err != nil {
						continue
					}
					for _, y := range sub {
						switch y.Num {
						case 2:
							it.Type = string(y.Data)
						case 3:
							it.Count = y.Var
						}
					}
				}
			}
			if it.ID != "" {
				out = append(out, it)
			}
		}
	}
	return out, nil
}

// GiveItem 在 /login 背包里增减（delta 可为负）一个条目，返回新 login 与结果。
// 条目不存在时用 typ 新建（typ 为空则报错）。
func GiveItem(login []byte, id, typ string, delta int64) ([]byte, InvItem, error) {
	top, blk2, err := splitBlk2(login)
	if err != nil {
		return login, InvItem{}, err
	}
	idx := findInventoryBlock(blk2)
	if idx < 0 {
		return login, InvItem{}, errors.New("inventory block not found")
	}
	fs, err := blockFields(blk2, idx)
	if err != nil {
		return login, InvItem{}, err
	}
	// 找到 #3 字段
	var entriesFieldIdx = -1
	var entries []pbwire.Field
	for i, f := range fs {
		if f.Num == 3 && f.Wire == 2 {
			entries, _ = pbwire.Decode(f.Data)
			entriesFieldIdx = i
			break
		}
	}
	if entriesFieldIdx < 0 {
		return login, InvItem{}, errors.New("inventory entries not found")
	}

	res := InvItem{ID: id}
	found := false
	for ei, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		ef, err := pbwire.Decode(e.Data)
		if err != nil || len(ef) == 0 {
			continue
		}
		// 解析条目
		var cur InvItem
		var itemFs []pbwire.Field
		for _, x := range ef {
			switch x.Num {
			case 1:
				cur.ID = string(x.Data)
			case 2:
				itemFs, _ = pbwire.Decode(x.Data)
				for _, y := range itemFs {
					switch y.Num {
					case 2:
						cur.Type = string(y.Data)
					case 3:
						cur.Count = y.Var
					}
				}
			}
		}
		if cur.ID != id {
			continue
		}
		// 命中：改 count
		newCount := int64(cur.Count) + delta
		if cur.Type == "" {
			cur.Type = typ
		}
		if newCount <= 0 {
			// 归零即从背包移除条目：残留 count=0 的条目会让客户端报
			// `[ItemProperties] Item id [...] not found.`（见 PruneInventory）。
			entries = append(entries[:ei], entries[ei+1:]...)
			res.Type = cur.Type
			res.Count = 0
			found = true
			break
		}
		// 重建 item 字段列表
		var newItem []pbwire.Field
		set := false
		for _, y := range itemFs {
			if y.Num == 3 {
				y.Var = uint64(newCount)
				set = true
			}
			newItem = append(newItem, y)
		}
		if !set {
			newItem = append(newItem, pbwire.Field{Num: 3, Wire: 0, Var: uint64(newCount)})
		}
		// 重建 entry：field1 id + field2 item
		ent := pbwire.AppendBytes(nil, 1, []byte(id))
		ent = pbwire.AppendBytes(ent, 2, encodeFields(newItem))
		entries[ei].Data = ent
		res.Type = cur.Type
		res.Count = uint64(newCount)
		found = true
		break
	}
	if !found {
		if typ == "" {
			return login, InvItem{}, fmt.Errorf("item %q not in inventory and no type given", id)
		}
		if delta <= 0 {
			// 不存在且没增量：不新建空条目（保持背包干净）。
			return login, InvItem{ID: id, Type: typ}, nil
		}
		ent := pbwire.AppendBytes(nil, 1, []byte(id))
		ent = pbwire.AppendBytes(ent, 2, itemMsg(id, typ, uint64(delta)))
		entries = append(entries, pbwire.Field{Num: 1, Wire: 2, Data: ent})
		res.Type = typ
		res.Count = uint64(delta)
	}
	fs[entriesFieldIdx].Data = encodeFields(entries)
	if err := setBlockFields(blk2, idx, fs); err != nil {
		return login, InvItem{}, err
	}
	return rebuildBlk2(top, blk2), res, nil
}

// PruneInventory 清理背包里的 ProductNode 礼包壳条目：18:23 修礼包发放之前，
// 购买礼包会把壳（如 Vip_Reward17）直接发进背包，而客户端 ItemProperties 查不到，
// 每次启动都会报 `[ItemProperties] Item id [...] not found.`。
// 只删 ProductNode 壳（0 数量但 id 合法的原生存档条目不在此列）。幂等，返回删掉的条目数。
func PruneInventory(login []byte) ([]byte, int, error) {
	top, blk2, err := splitBlk2(login)
	if err != nil {
		return login, 0, err
	}
	idx := findInventoryBlock(blk2)
	if idx < 0 {
		return login, 0, errors.New("inventory block not found")
	}
	fs, err := blockFields(blk2, idx)
	if err != nil {
		return login, 0, err
	}
	entriesFieldIdx := -1
	var entries []pbwire.Field
	for i, f := range fs {
		if f.Num == 3 && f.Wire == 2 {
			entries, _ = pbwire.Decode(f.Data)
			entriesFieldIdx = i
			break
		}
	}
	if entriesFieldIdx < 0 {
		return login, 0, errors.New("inventory entries not found")
	}
	kept := make([]pbwire.Field, 0, len(entries))
	dropped := 0
	for _, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			kept = append(kept, e)
			continue
		}
		ef, derr := pbwire.Decode(e.Data)
		if derr != nil || len(ef) == 0 {
			kept = append(kept, e)
			continue
		}
		var id, typ string
		for _, x := range ef {
			switch x.Num {
			case 1:
				id = string(x.Data)
			case 2:
				if sub, serr := pbwire.Decode(x.Data); serr == nil {
					for _, y := range sub {
						if y.Num == 2 {
							typ = string(y.Data)
						}
					}
				}
			}
		}
		if id != "" && typ == "ProductNode" {
			dropped++
			continue
		}
		kept = append(kept, e)
	}
	if dropped == 0 {
		return login, 0, nil
	}
	fs[entriesFieldIdx].Data = encodeFields(kept)
	if err := setBlockFields(blk2, idx, fs); err != nil {
		return login, 0, err
	}
	return rebuildBlk2(top, blk2), dropped, nil
}

// PruneInventoryLeftovers 启动迁移：清理背包垃圾条目并落盘。
func (s *Server) PruneInventoryLeftovers() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	updated, n, err := PruneInventory(s.loginBody)
	if err != nil || n == 0 {
		return 0, err
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return 0, err
	}
	return n, nil
}

// ensureMailModule 从模板登录快照补入缺失的邮箱模块 10，不改动其他模块。
func ensureMailModule(login, template []byte) ([]byte, bool, error) {
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return login, false, err
	}
	if findMailBlock(blocks) >= 0 {
		return login, false, nil
	}
	_, templateBlocks, err := splitBlk2(template)
	if err != nil {
		return login, false, err
	}
	templateIdx, _, module, err := loginModule(templateBlocks, 10)
	if err != nil {
		return login, false, err
	}
	if templateIdx < 0 || len(module) == 0 {
		return login, false, errors.New("mail module missing from replay template")
	}
	// Formal snapshots can contain an empty/partial #10 field that is not a mailbox.
	// Replace that placeholder in place instead of treating field presence as validity.
	existingIdx, _, _, err := loginModule(blocks, 10)
	if err != nil {
		return login, false, err
	}
	blocks, err = setLoginModule(blocks, existingIdx, 10, module)
	if err != nil {
		return login, false, err
	}
	return rebuildBlk2(top, blocks), true, nil
}

// Mails 读取 /login 邮箱里的邮件。
func Mails(login []byte) ([]Mail, error) {
	_, blk2, err := splitBlk2(login)
	if err != nil {
		return nil, err
	}
	idx := findMailBlock(blk2)
	if idx < 0 {
		return nil, errors.New("mail block not found")
	}
	fs, err := blockFields(blk2, idx)
	if err != nil {
		return nil, err
	}
	var out []Mail
	for _, f := range fs {
		if f.Num != 10 || f.Wire != 2 {
			continue
		}
		entries, err := pbwire.Decode(f.Data)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Num != 1 || e.Wire != 2 {
				continue
			}
			m := parseMail(e.Data)
			if m.ID != "" {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func parseMail(b []byte) Mail {
	fs, err := pbwire.Decode(b)
	if err != nil {
		return Mail{}
	}
	var m Mail
	for _, f := range fs {
		switch f.Num {
		case 1:
			m.ID = string(f.Data)
		case 3:
			m.SentAt = f.Var
		case 7:
			sub, err := pbwire.Decode(f.Data)
			if err != nil {
				continue
			}
			mi := MailItem{}
			for _, y := range sub {
				switch y.Num {
				case 1:
					mi.ID = string(y.Data)
				case 2:
					mi.Type = string(y.Data)
				case 3:
					mi.Count = y.Var
				}
			}
			if mi.ID != "" {
				m.Items = append(m.Items, mi)
			}
		case 10:
			m.ExpireAt = f.Var
		case 17:
			m.Title = string(f.Data)
		case 18:
			m.Body = string(f.Data)
		}
	}
	return m
}

const (
	offlineMailNotice = "【离线服务端】本邮件由本地离线服务端自动发放。"
	offlineMailFooter = "by LLMwithAiMaoster\n项目完全免费开源,请勿上当受骗.\n开源地址:https://github.com/712123846456zcj/REros_Offline"
)

// decorateOfflineMailBody 统一给所有邮件正文加离线服务端声明与项目约定落款。
// 已含落款的正文原样返回，避免重复追加（例如 GM 手工粘贴带落款的正文）。
func decorateOfflineMailBody(body string) string {
	body = strings.TrimSpace(body)
	if strings.Contains(body, offlineMailFooter) {
		if strings.Contains(body, offlineMailNotice) {
			return body
		}
		return offlineMailNotice + "\n\n" + body
	}
	if body == "" {
		return offlineMailNotice + "\n\n" + offlineMailFooter
	}
	return offlineMailNotice + "\n\n" + body + "\n\n" + offlineMailFooter
}

// AddMail 在 /login 邮箱子块追加一封邮件（克隆模板邮件并改写字段）。
func AddMail(login []byte, title, body string, items []MailItem, expireDays int) ([]byte, Mail, error) {
	return addMail(login, nil, title, body, items, expireDays)
}

func addMail(login, fallbackTemplate []byte, title, body string, items []MailItem, expireDays int) ([]byte, Mail, error) {
	return addMailWithMeta(login, fallbackTemplate, title, body, items, expireDays, "", "")
}

// addMailWithMeta appends a cloned template mail. When uniqueKey/sender are
// non-empty they replace the default GM dedupe key and sender so system mail
// (daily offline supply) can be recognized idempotently across restarts.
func addMailWithMeta(login, fallbackTemplate []byte, title, body string, items []MailItem, expireDays int, uniqueKey, sender string) ([]byte, Mail, error) {
	body = decorateOfflineMailBody(body)
	top, blk2, err := splitBlk2(login)
	if err != nil {
		return login, Mail{}, err
	}
	idx := findMailBlock(blk2)
	if idx < 0 {
		return login, Mail{}, errors.New("mail block not found")
	}
	fs, err := blockFields(blk2, idx)
	if err != nil {
		return login, Mail{}, err
	}
	var fieldIdx = -1
	var entries []pbwire.Field
	for i, f := range fs {
		if f.Num == 10 && f.Wire == 2 {
			entries, _ = pbwire.Decode(f.Data)
			fieldIdx = i
			break
		}
	}
	tpl := fallbackTemplate
	for _, entry := range entries {
		if entry.Num == 1 && entry.Wire == 2 {
			tpl = entry.Data
			break
		}
	}
	now := uint64(time.Now().Unix())
	if expireDays <= 0 {
		expireDays = 30
	}
	expire := now + uint64(expireDays)*86400

	rid := make([]byte, 12)
	if _, err := rand.Read(rid); err != nil {
		return login, Mail{}, err
	}
	id := hex.EncodeToString(rid)

	var out []byte
	wroteItems := false
	wroteTitle := false
	wroteBody := false
	if len(tpl) > 0 {
		tfs, err := pbwire.Decode(tpl)
		if err != nil {
			return login, Mail{}, err
		}
		for _, f := range tfs {
			switch f.Num {
			case 1:
				out = pbwire.AppendBytes(out, 1, []byte(id))
			case 2:
				out = pbwire.AppendBytes(out, 2, []byte(id))
			case 3:
				out = pbwire.AppendUvarint(out, 3, now)
			case 4:
				out = pbwire.AppendUvarint(out, 4, now)
			case 7:
				if !wroteItems {
					for _, it := range items {
						out = pbwire.AppendBytes(out, 7, itemMsg(it.ID, it.Type, it.Count))
					}
					wroteItems = true
				}
			case 10:
				out = pbwire.AppendUvarint(out, 10, expire)
			case 14:
				out = pbwire.AppendUvarint(out, 14, now)
			case 17:
				out = pbwire.AppendBytes(out, 17, []byte(title))
				wroteTitle = true
			case 18:
				out = pbwire.AppendBytes(out, 18, []byte(body))
				wroteBody = true
			case 15:
				key := uniqueKey
				if key == "" {
					key = "gm_mail:" + id + ":true:all:" + templateUID(login)
				}
				out = pbwire.AppendBytes(out, 15, []byte(key))
			case 16:
				from := sender
				if from == "" {
					from = "gm:" + id
				}
				out = pbwire.AppendBytes(out, 16, []byte(from))
			case 8, 9:
				// 每封新邮件都必须从未领取、未读开始；不能继承模板邮件的状态。
				out = pbwire.AppendUvarint(out, f.Num, 0)
			default:
				out = appendField(out, f)
			}
		}
	} else {
		// 新账号邮箱为空，没有模板邮件可克隆；直接构造最小合法 Mail 条目。
		out = pbwire.AppendBytes(out, 1, []byte(id))
		out = pbwire.AppendBytes(out, 2, []byte(id))
		out = pbwire.AppendUvarint(out, 3, now)
		out = pbwire.AppendUvarint(out, 4, now)
		out = pbwire.AppendBytes(out, 5, []byte(templateUID(login)))
		for _, it := range items {
			out = pbwire.AppendBytes(out, 7, itemMsg(it.ID, it.Type, it.Count))
		}
		wroteItems = true
		out = pbwire.AppendUvarint(out, 8, 0)
		out = pbwire.AppendUvarint(out, 9, 0)
		out = pbwire.AppendUvarint(out, 10, expire)
		out = pbwire.AppendUvarint(out, 14, now)
		key := uniqueKey
		if key == "" {
			key = "gm_mail:" + id + ":true:all:" + templateUID(login)
		}
		out = pbwire.AppendBytes(out, 15, []byte(key))
		from := sender
		if from == "" {
			from = "gm:" + id
		}
		out = pbwire.AppendBytes(out, 16, []byte(from))
		out = pbwire.AppendBytes(out, 17, []byte(title))
		out = pbwire.AppendBytes(out, 18, []byte(body))
		wroteTitle = true
		wroteBody = true
	}
	if !wroteTitle {
		out = pbwire.AppendBytes(out, 17, []byte(title))
	}
	if !wroteBody {
		out = pbwire.AppendBytes(out, 18, []byte(body))
	}
	if !wroteItems {
		for _, it := range items {
			out = pbwire.AppendBytes(out, 7, itemMsg(it.ID, it.Type, it.Count))
		}
	}
	entries = append([]pbwire.Field{{Num: 1, Wire: 2, Data: out}}, entries...)
	if fieldIdx >= 0 {
		fs[fieldIdx].Data = encodeFields(entries)
	} else {
		fs = append(fs, pbwire.Field{Num: 10, Wire: 2, Data: encodeFields(entries)})
	}
	if err := setBlockFields(blk2, idx, fs); err != nil {
		return login, Mail{}, err
	}
	m := Mail{ID: id, Title: title, Body: body, Items: items, SentAt: now, ExpireAt: expire}
	return rebuildBlk2(top, blk2), m, nil
}
