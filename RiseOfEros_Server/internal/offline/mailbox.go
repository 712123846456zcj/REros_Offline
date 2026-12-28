package offline

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 邮箱领取（POST /player/mailbox/redeem）。
//
// 请求体：repeated #1 string = 邮件 id 列表（「全部领取」会把邮箱里所有邮件 id 一起发过来）。
// Mail proto（Pinkcore.Heros.Rest.Mail）字段号：
//
//	1 Id, 2 Referer, 3 CreatedAt, 4 DeliveredAt, 5 PlayerId, 6 Translations, 7 Items,
//	8 ItemGiven(bool 已领), 9 Read(bool), 10 DestroyAt, 11/12 expire, 13 Comment,
//	14 InsertedAt, 15 UniqueKey, 16 Source, 17 Subject, 18 Content。
//
// 事务：逐封筛选「在请求列表里且 #8 未领」的邮件 → 取出 #7 附件 → 入账（堆叠进背包、
// 实例类进模块 5/7/8）→ 置 #8=1、#9=1 → delta 带 GainItemEvent 记录组 + 背包 +
// 实例模块 + 邮箱模块（10）。重复领取（已领/不存在）幂等回 200，只刷新邮箱模块。

// projectMailboxPartial 把当前登录快照的邮箱模块拼入静态 partial 投影。
// /player/partial?proj=mailbox 使用各模块独立的顶层 #2 包装块；其它回放模块和顶层修订字段保持不变。
func projectMailboxPartial(partial, login []byte) ([]byte, error) {
	mailBlock := loginModuleBlock(login, 10)
	if len(mailBlock) == 0 {
		return nil, errors.New("mail module missing from login snapshot")
	}
	fields, err := pbwire.Decode(partial)
	if err != nil {
		return nil, fmt.Errorf("decode mailbox partial: %w", err)
	}
	out := make([]pbwire.Field, 0, len(fields)+1)
	for _, field := range fields {
		if field.Num == 2 && field.Wire == 2 {
			module, decodeErr := pbwire.Decode(field.Data)
			if decodeErr == nil && len(module) > 0 && module[0].Num == 10 {
				continue
			}
		}
		out = append(out, field)
	}
	out = append(out, pbwire.Field{Num: 2, Wire: 2, Data: mailBlock})
	return encodeFields(out), nil
}

// parseMailboxRedeem 解析请求里的邮件 id 列表。
func parseMailboxRedeem(body []byte) []string {
	var ids []string
	for _, f := range mustFields(body) {
		if f.Num == 1 && f.Wire == 2 {
			if id := string(f.Data); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// mailClaimed 判断一封邮件的 #8 itemGiven 是否已置位。
func mailClaimed(mail []byte) bool {
	for _, f := range mustFields(mail) {
		if f.Num == 8 && f.Wire == 0 {
			return f.Var != 0
		}
	}
	return false
}

// mailRead 判断一封邮件的 #9 read 是否已置位。
func mailRead(mail []byte) bool {
	for _, f := range mustFields(mail) {
		if f.Num == 9 && f.Wire == 0 {
			return f.Var != 0
		}
	}
	return false
}

// markMailClaimed 把邮件标成已领（#8 itemGiven=1）并置已读（#9 read=1）。
func markMailClaimed(mail []byte) []byte {
	msg, _ := setVarintField(mail, 8, 1)
	msg, _ = setVarintField(msg, 9, 1)
	return msg
}

// mailItems 取出一封邮件的附件（#7 itemMsg {1:id,2:type,3:count}）。
func mailItems(mail []byte) []stageRewardItem {
	var out []stageRewardItem
	for _, f := range mustFields(mail) {
		if f.Num != 7 || f.Wire != 2 {
			continue
		}
		it := stageRewardItem{}
		for _, y := range mustFields(f.Data) {
			switch y.Num {
			case 1:
				it.ID = string(y.Data)
			case 2:
				it.Kind = string(y.Data)
			case 3:
				it.Count = y.Var
			}
		}
		if it.ID != "" && it.Count > 0 {
			out = append(out, it)
		}
	}
	return out
}

// mailEntriesField 找到模块 10 里承载邮件条目的字段，返回字段下标与解码后的 repeated 条目。
func mailEntriesField(blocks []pbwire.Field, mailIdx int) (int, []pbwire.Field, error) {
	fs, err := blockFields(blocks, mailIdx)
	if err != nil {
		return -1, nil, err
	}
	for i, f := range fs {
		if f.Num == 10 && f.Wire == 2 {
			entries, derr := pbwire.Decode(f.Data)
			if derr != nil {
				return -1, nil, derr
			}
			return i, entries, nil
		}
	}
	return -1, nil, errors.New("mail entries not found")
}

// refreshMailboxDelta 只回一份邮箱模块刷新（幂等路径用）。
func (s *Server) refreshMailboxDeltaLocked() ([]byte, error) {
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, err
	}
	idx, _, _, lerr := loginModule(blocks, 10)
	if lerr != nil || idx < 0 {
		return nil, errors.New("mail module missing")
	}
	delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 10, mustModule(blocks, idx, 10)))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, nil
}

// commitMailboxRedeemLocked 执行一次领取事务。
func (s *Server) commitMailboxRedeemLocked(ids []string, now uint64) ([]byte, int, error) {
	if len(ids) == 0 {
		return nil, http.StatusBadRequest, errors.New("mailbox redeem: empty mail id list")
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	mailIdx := findMailBlock(blocks)
	if mailIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("mail block not found")
	}
	fieldIdx, entries, err := mailEntriesField(blocks, mailIdx)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}

	var items []stageRewardItem
	claimed := map[string]bool{}
	for i, e := range entries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		id := protoStringField(e.Data, 1)
		if id == "" || !wanted[id] || mailClaimed(e.Data) {
			continue
		}
		items = append(items, mailItems(e.Data)...)
		entries[i].Data = markMailClaimed(e.Data)
		claimed[id] = true
	}
	if len(claimed) == 0 {
		// 没有可领的邮件：幂等刷新，客户端不弹错误。
		if delta, derr := s.refreshMailboxDeltaLocked(); derr == nil {
			return delta, http.StatusOK, nil
		}
		return nil, http.StatusConflict, errors.New("mailbox redeem: nothing to claim")
	}

	// 入账附件（堆叠进背包；实例类进模块 5/7/8）。
	login := s.loginBody
	instMods := map[int]bool{}
	if len(items) > 0 {
		var gerr error
		login, instMods, gerr = s.grantStageItemsLocked(login, items, now)
		if gerr != nil {
			return nil, http.StatusInternalServerError, gerr
		}
	}
	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	mailIdx = findMailBlock(blocks)
	if mailIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("mail block not found")
	}
	fs, err := blockFields(blocks, mailIdx)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	// 在最新快照的邮件条目上打标记（id 以最新快照为准）。
	curEntries, derr := pbwire.Decode(fs[fieldIdx].Data)
	if derr != nil {
		return nil, http.StatusInternalServerError, derr
	}
	for i, e := range curEntries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		if claimed[protoStringField(e.Data, 1)] && !mailClaimed(e.Data) {
			curEntries[i].Data = markMailClaimed(e.Data)
		}
	}
	entriesFieldIdx := -1
	for i, f := range fs {
		if f.Num == 10 && f.Wire == 2 {
			entriesFieldIdx = i
			break
		}
	}
	if entriesFieldIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("mail entries not found")
	}
	fs[entriesFieldIdx].Data = encodeFields(curEntries)
	if err := setBlockFields(blocks, mailIdx, fs); err != nil {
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

	// 响应 delta：奖励记录组（只放堆叠类，形态同关卡结算的 GainItemEvent）+ 背包 +
	// 实例模块 + 邮箱模块 + 修订号。
	delta := []byte(nil)
	if shown := stackableRewards(items); len(shown) > 0 {
		delta = pbwire.AppendBytes(delta, 1, stageRewardGroup(shown, ""))
	}
	if envIdx, _, _, e := loginModule(blocks, 3); e == nil && envIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 3, mustModule(blocks, envIdx, 3)))
	}
	delta = appendInstanceModules(delta, blocks, instMods)
	if mIdx, _, _, e := loginModule(blocks, 10); e == nil && mIdx >= 0 {
		delta = pbwire.AppendBytes(delta, 2, pbwire.AppendBytes(nil, 10, mustModule(blocks, mIdx, 10)))
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleMailboxRedeem 处理 POST /player/mailbox/redeem。
func (s *Server) handleMailboxRedeem(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	ids := parseMailboxRedeem(body)
	s.mu.Lock()
	delta, status, err := s.commitMailboxRedeemLocked(ids, uint64(time.Now().Unix()))
	s.mu.Unlock()
	switch status {
	case http.StatusOK:
		s.log.Info("mailbox redeem settled", "mails", len(ids), "req_bytes", len(body), "resp_bytes", len(delta))
		writeProto(w, delta)
	default:
		s.log.Warn("mailbox redeem rejected", "mails", len(ids), "status", status, "err", err)
		http.Error(w, err.Error(), status)
	}
}

// commitMailboxDeleteLocked 执行「删除已读」事务（DELETE /player/mailbox）：
// 删除所有已读（#9 read=1）或已领（#8 itemGiven=1）的邮件，保留未读未领的。
func (s *Server) commitMailboxDeleteLocked() ([]byte, int, error) {
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	mailIdx := findMailBlock(blocks)
	if mailIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("mail block not found")
	}
	fieldIdx, entries, err := mailEntriesField(blocks, mailIdx)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	kept := make([]pbwire.Field, 0, len(entries))
	removed := 0
	for _, e := range entries {
		if e.Num == 1 && e.Wire == 2 && (mailRead(e.Data) || mailClaimed(e.Data)) {
			removed++
			continue
		}
		kept = append(kept, e)
	}
	if removed == 0 {
		if delta, derr := s.refreshMailboxDeltaLocked(); derr == nil {
			return delta, http.StatusOK, nil
		}
		return nil, http.StatusOK, nil
	}
	fs, err := blockFields(blocks, mailIdx)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	fs[fieldIdx].Data = encodeFields(kept)
	if err := setBlockFields(blocks, mailIdx, fs); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 10, mustModule(blocks, mailIdx, 10)))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

// handleMailboxDelete 处理 DELETE /player/mailbox（删除已读邮件）。
func (s *Server) handleMailboxDelete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	delta, status, err := s.commitMailboxDeleteLocked()
	s.mu.Unlock()
	switch status {
	case http.StatusOK:
		s.log.Info("mailbox delete settled", "resp_bytes", len(delta))
		writeProto(w, delta)
	default:
		s.log.Warn("mailbox delete rejected", "status", status, "err", err)
		http.Error(w, err.Error(), status)
	}
}
