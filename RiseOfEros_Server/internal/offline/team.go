package offline

import (
	"encoding/hex"
	"errors"
	"io"
	"net/http"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// handleTeamSet 处理 /team/set：
//   - 教学阶段（cleared102 之前）回放 1-2 教学抓包（原在线服会在这一步把教学角色加进第 1 队）；
//   - 之后真实落盘：按请求里的队名（#2）或队伍序号（#1）找到队伍模块（登录快照 #2 里的模块 4），
//     用请求的 #3 槽位替换该队槽位，写回 /login 快照并持久化，响应回带新模块 4 的 delta。
func (s *Server) handleTeamSet(w http.ResponseWriter, r *http.Request) {
	reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	if !s.cleared102 && len(s.teamSetEasy0102Body) > 0 {
		if err := s.ensureTutorialAwardLocked(5, s.gachaPlay2Body, "suit_Kart_1"); err != nil {
			s.mu.Unlock()
			writeErr(w, err)
			return
		}
		if err := s.syncGuideDrawsLocked(true); err != nil {
			s.mu.Unlock()
			writeErr(w, err)
			return
		}
		if s.guideStep == 3 {
			s.saveProgressLocked()
		}
		body := s.teamSetEasy0102Body
		s.mu.Unlock()
		s.log.Info("team set (tutorial replay)", "req_bytes", len(reqBody), "resp_bytes", len(body))
		writeProto(w, s.stampDelta(body))
		return
	}
	delta, status, err := s.commitTeamSetLocked(reqBody)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("team set rejected", "status", status, "err", err, "req_hex", hex.EncodeToString(reqBody))
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("team set", "req_bytes", len(reqBody), "resp_bytes", len(delta), "req_hex", hex.EncodeToString(reqBody))
	writeProto(w, delta)
}

// commitTeamSetLocked 把客户端提交的队伍写进登录快照的模块 4 并持久化，返回 delta。
func (s *Server) commitTeamSetLocked(reqBody []byte) ([]byte, int, error) {
	req, err := pbwire.Decode(reqBody)
	if err != nil || len(req) == 0 {
		return nil, http.StatusBadRequest, errors.New("team set: bad request")
	}
	var wantName []byte
	wantIdx := -1
	var slots [][]byte
	for _, f := range req {
		switch {
		case f.Num == 1 && f.Wire == 0:
			wantIdx = int(f.Var)
		case f.Num == 2 && f.Wire == 2:
			wantName = f.Data
		case f.Num == 3 && f.Wire == 2:
			slots = append(slots, f.Data)
		}
	}

	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	modIdx, _, mod4, err := loginModule(blocks, 4)
	if err != nil || modIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("team module missing")
	}
	teams, err := pbwire.Decode(mod4)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	teamFields := teams[:0]
	for _, f := range teams {
		if f.Num == 1 && f.Wire == 2 {
			teamFields = append(teamFields, f)
		}
	}
	if len(teamFields) == 0 {
		return nil, http.StatusInternalServerError, errors.New("team module empty")
	}

	target := -1
	if len(wantName) > 0 {
		for i, t := range teamFields {
			if protoStringField(t.Data, 2) == string(wantName) {
				target = i
				break
			}
		}
	}
	if target < 0 && wantIdx >= 0 && wantIdx < len(teamFields) {
		target = wantIdx
	}
	if target < 0 {
		// 兜底：队名找不到、也没带序号时按 0 号队处理（客户端默认队请求省略 #1）。
		target = 0
	}

	ent, err := pbwire.Decode(teamFields[target].Data)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	newEnt := []byte(nil)
	hasName := false
	for _, f := range ent {
		switch {
		case f.Num == 3:
			// 旧槽位丢弃，用请求里的槽位整体替换。
		case f.Num == 2 && f.Wire == 2:
			hasName = true
			newEnt = pbwire.AppendBytes(newEnt, 2, f.Data)
		default:
			newEnt = appendField(newEnt, f)
		}
	}
	if !hasName && len(wantName) > 0 {
		newEnt = pbwire.AppendBytes(newEnt, 2, wantName)
	}
	for _, sl := range slots {
		newEnt = pbwire.AppendBytes(newEnt, 3, sl)
	}
	teamFields[target].Data = newEnt
	newMod4 := encodeFields(teamFields)
	if blocks, err = setLoginModule(blocks, modIdx, 4, newMod4); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	updated := rebuildBlk2(top, blocks)
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	delta := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 4, newMod4))
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}
