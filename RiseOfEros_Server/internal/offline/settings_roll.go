package offline

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 活动到期时间自动顺延。
//
// 原版客户端的活动总览卡片倒计时 / 活动详情页时间范围来自静态表 SETTINGS_DATASET
// （msgpack：[tables, schema]），不是登录包模块 21。离线版在 0.1.2 把这批
// 「未来到期」的 EndTime 统一改写成了 1911265140（2030-07-26 10:59:00 +08:00）。
// 为了让时间在 2030 之后继续自动往后走，服务端每次启动时把仍然落在
// [settingsPermanentEnd, +∞) 或历史旧值的活动到期列，原地改写为 now + 10 年，
// 返回给客户端前无需改协议、不改长度（value 仍按原 msgpack 宽度大端写入）。
const (
	settingsPermanentEnd uint64 = 1911265140
	settingsRollSeconds  uint64 = 10 * 365 * 86400
	settingsAnvilRelDir         = "anvil/SETTINGS_DATASET"
)

var settingsOldEventEnds = map[uint64]bool{
	1799117940: true,
	1799117999: true,
	1799722740: true,
	1803265140: true,
}

var settingsEventEndCols = map[string]map[string]bool{
	"AwakenEvent":            {"EndTime": true},
	"BrickEvent":             {"EndTime": true},
	"MissionCalendar":        {"EndTime": true},
	"Survey":                 {"EndTime": true},
	"TrialGroups":            {"EndTime": true},
	"ErosSpotlightRoom":      {"EventEnd": true},
	"ItemExpire":             {"ExpireDate": true},
	"ItemRefill":             {"EndTime": true},
	"SpecialResearchChapter": {"EndTime": true},
	"Tower2Event":            {"EndTime": true},
	"Tower2Chapter":          {"EndTime": true},
}

var errSettingsMP = errors.New("settings msgpack: truncated or malformed")

func mpAdvance(b []byte, i, n int) (int, error) {
	if n < 0 || i < 0 || i+n > len(b) {
		return i, errSettingsMP
	}
	return i + n, nil
}

func mpLen(b []byte, i, width int) (uint64, int, error) {
	if width < 1 || width > 8 || i < 0 || i+width > len(b) {
		return 0, i, errSettingsMP
	}
	var v uint64
	for k := 0; k < width; k++ {
		v = v<<8 | uint64(b[i+k])
	}
	return v, i + width, nil
}

func mpSkipArrN(b []byte, i, n int) (int, error) {
	var err error
	for k := 0; k < n; k++ {
		if i, err = mpSkip(b, i); err != nil {
			return i, err
		}
	}
	return i, nil
}

func mpSkipMapN(b []byte, i, n int) (int, error) {
	return mpSkipArrN(b, i, 2*n)
}

func mpSkip(b []byte, i int) (int, error) {
	if i < 0 || i >= len(b) {
		return i, errSettingsMP
	}
	c := b[i]
	switch {
	case c <= 0x7f || c >= 0xe0:
		return i + 1, nil
	case c >= 0x80 && c <= 0x8f:
		return mpSkipMapN(b, i+1, int(c&0x0f))
	case c >= 0x90 && c <= 0x9f:
		return mpSkipArrN(b, i+1, int(c&0x0f))
	case c >= 0xa0 && c <= 0xbf:
		return mpAdvance(b, i+1, int(c&0x1f))
	}
	switch c {
	case 0xc0, 0xc2, 0xc3:
		return i + 1, nil
	case 0xc1:
		return i, errSettingsMP
	case 0xc4, 0xc5, 0xc6:
		n, j, err := mpLen(b, i+1, 1<<(c-0xc4))
		if err != nil {
			return i, err
		}
		return mpAdvance(b, j, int(n))
	case 0xc7, 0xc8, 0xc9:
		n, j, err := mpLen(b, i+1, 1<<(c-0xc7))
		if err != nil {
			return i, err
		}
		return mpAdvance(b, j+1, int(n))
	case 0xca:
		return mpAdvance(b, i+1, 4)
	case 0xcb:
		return mpAdvance(b, i+1, 8)
	case 0xcc, 0xd0:
		return mpAdvance(b, i+1, 1)
	case 0xcd, 0xd1:
		return mpAdvance(b, i+1, 2)
	case 0xce, 0xd2:
		return mpAdvance(b, i+1, 4)
	case 0xcf, 0xd3:
		return mpAdvance(b, i+1, 8)
	case 0xd4:
		return mpAdvance(b, i+1, 2)
	case 0xd5:
		return mpAdvance(b, i+1, 3)
	case 0xd6:
		return mpAdvance(b, i+1, 5)
	case 0xd7:
		return mpAdvance(b, i+1, 9)
	case 0xd8:
		return mpAdvance(b, i+1, 17)
	case 0xd9, 0xda, 0xdb:
		n, j, err := mpLen(b, i+1, 1<<(c-0xd9))
		if err != nil {
			return i, err
		}
		return mpAdvance(b, j, int(n))
	case 0xdc, 0xdd:
		n, j, err := mpLen(b, i+1, 2<<(c-0xdc))
		if err != nil {
			return i, err
		}
		return mpSkipArrN(b, j, int(n))
	case 0xde, 0xdf:
		n, j, err := mpLen(b, i+1, 2<<(c-0xde))
		if err != nil {
			return i, err
		}
		return mpSkipMapN(b, j, int(n))
	}
	return i, fmt.Errorf("settings msgpack: unexpected tag 0x%02x", c)
}

func mpReadStr(b []byte, i int) (string, int, error) {
	if i < 0 || i >= len(b) {
		return "", i, errSettingsMP
	}
	c := b[i]
	switch {
	case c >= 0xa0 && c <= 0xbf:
		n := int(c & 0x1f)
		j, err := mpAdvance(b, i+1, n)
		if err != nil {
			return "", i, err
		}
		return string(b[i+1 : i+1+n]), j, nil
	case c == 0xd9 || c == 0xda || c == 0xdb:
		n, s, err := mpLen(b, i+1, 1<<(c-0xd9))
		if err != nil {
			return "", i, err
		}
		j, err := mpAdvance(b, s, int(n))
		if err != nil {
			return "", i, err
		}
		return string(b[s : s+int(n)]), j, nil
	case c <= 0x7f || c >= 0xe0 || c == 0xc0 || c == 0xc2 || c == 0xc3 || c == 0xcc || c == 0xcd || c == 0xce || c == 0xcf:
		// 非字符串：按原样跳过，调用方按需回退。
		j, err := mpSkip(b, i)
		return "", j, err
	}
	j, err := mpSkip(b, i)
	return "", j, err
}

func mpArrayN(b []byte, i int) (int, int, error) {
	if i < 0 || i >= len(b) {
		return 0, i, errSettingsMP
	}
	c := b[i]
	switch {
	case c >= 0x90 && c <= 0x9f:
		return int(c & 0x0f), i + 1, nil
	case c == 0xdc || c == 0xdd:
		n, j, err := mpLen(b, i+1, 2<<(c-0xdc))
		if err != nil {
			return 0, i, err
		}
		return int(n), j, nil
	}
	return 0, i, fmt.Errorf("settings msgpack: expected array, got 0x%02x", c)
}

func mpMapN(b []byte, i int) (int, int, error) {
	if i < 0 || i >= len(b) {
		return 0, i, errSettingsMP
	}
	c := b[i]
	switch {
	case c >= 0x80 && c <= 0x8f:
		return int(c & 0x0f), i + 1, nil
	case c == 0xde || c == 0xdf:
		n, j, err := mpLen(b, i+1, 2<<(c-0xde))
		if err != nil {
			return 0, i, err
		}
		return int(n), j, nil
	}
	return 0, i, fmt.Errorf("settings msgpack: expected map, got 0x%02x", c)
}

// parseSettingsSchema 读取顶层 [tables, schema] 里 schema 表的列名：
// schema[table] = [列名数组, 类型数组]。
func parseSettingsSchema(b []byte) (map[string][]string, error) {
	n, i, err := mpArrayN(b, 0)
	if err != nil {
		return nil, err
	}
	if n != 2 {
		return nil, fmt.Errorf("settings msgpack: top-level array len %d, want 2", n)
	}
	if i, err = mpSkip(b, i); err != nil {
		return nil, err
	}
	mc, i, err := mpMapN(b, i)
	if err != nil {
		return nil, err
	}
	cols := make(map[string][]string, mc)
	for k := 0; k < mc; k++ {
		name, j, err := mpReadStr(b, i)
		if err != nil {
			return nil, err
		}
		i = j
		an, j, err := mpArrayN(b, i)
		if err != nil {
			return nil, err
		}
		i = j
		if an < 1 {
			continue
		}
		cn, j, err := mpArrayN(b, i)
		if err != nil {
			return nil, err
		}
		i = j
		names := make([]string, 0, cn)
		for c := 0; c < cn; c++ {
			s, np, err := mpReadStr(b, i)
			if err != nil {
				return nil, err
			}
			i = np
			names = append(names, s)
		}
		cols[name] = names
		for e := 1; e < an; e++ {
			if i, err = mpSkip(b, i); err != nil {
				return nil, err
			}
		}
	}
	return cols, nil
}

// mpIntCell 读取一个整数值（unpatchable 表示编码宽度 / 符号不适合原地改写）。
func mpIntCell(b []byte, i int) (val uint64, off, width, next int, patchable bool, err error) {
	if i < 0 || i >= len(b) {
		return 0, 0, 0, i, false, errSettingsMP
	}
	c := b[i]
	switch {
	case c <= 0x7f:
		return uint64(c), i, 1, i + 1, false, nil
	case c >= 0xe0:
		return 0, i, 1, i + 1, false, nil
	case c >= 0xcc && c <= 0xcf:
		w := 1 << (c - 0xcc)
		j, err := mpAdvance(b, i+1, w)
		if err != nil {
			return 0, 0, 0, i, false, err
		}
		var v uint64
		for k := 0; k < w; k++ {
			v = v<<8 | uint64(b[i+1+k])
		}
		return v, i + 1, w, j, true, nil
	case c >= 0xd0 && c <= 0xd3:
		w := 1 << (c - 0xd0)
		j, err := mpAdvance(b, i+1, w)
		if err != nil {
			return 0, 0, 0, i, false, err
		}
		return 0, i + 1, w, j, false, nil
	}
	nx, serr := mpSkip(b, i)
	return 0, 0, 0, nx, false, serr
}

type settingsTimePatch struct {
	off, width int
	val        uint64
}

// rollSettingsTimes 返回把活动到期时间顺延到 now+10 年后的新字节（原字节不变），
// 以及被改写的格子数。
func rollSettingsTimes(raw []byte, now uint64) ([]byte, int, error) {
	colsByName, err := parseSettingsSchema(raw)
	if err != nil {
		return raw, 0, err
	}
	newEnd := now + settingsRollSeconds
	top, i, err := mpArrayN(raw, 0)
	if err != nil {
		return raw, 0, err
	}
	if top != 2 {
		return raw, 0, fmt.Errorf("settings msgpack: top-level array len %d, want 2", top)
	}
	mc, i, err := mpMapN(raw, i)
	if err != nil {
		return raw, 0, err
	}
	var patches []settingsTimePatch
	for t := 0; t < mc; t++ {
		name, j, err := mpReadStr(raw, i)
		if err != nil {
			return raw, 0, err
		}
		i = j
		target := settingsEventEndCols[name]
		rc, j, err := mpArrayN(raw, i)
		if err != nil {
			return raw, 0, err
		}
		i = j
		names := colsByName[name]
		for r := 0; r < rc; r++ {
			cc, j, err := mpArrayN(raw, i)
			if err != nil {
				return raw, 0, err
			}
			i = j
			for c := 0; c < cc; c++ {
				if target != nil && c < len(names) && target[names[c]] {
					val, off, width, next, patchable, ierr := mpIntCell(raw, i)
					if ierr != nil {
						return raw, 0, ierr
					}
					if patchable && (width == 4 || width == 8) && val != newEnd &&
						(val >= settingsPermanentEnd || settingsOldEventEnds[val]) {
						patches = append(patches, settingsTimePatch{off: off, width: width, val: newEnd})
					}
					i = next
					continue
				}
				if i, err = mpSkip(raw, i); err != nil {
					return raw, 0, err
				}
			}
		}
	}
	if len(patches) == 0 {
		return raw, 0, nil
	}
	out := append([]byte(nil), raw...)
	for _, p := range patches {
		if p.width == 4 {
			if p.val > 0xffffffff {
				return raw, 0, fmt.Errorf("settings: rolled time %d overflows uint32", p.val)
			}
			binary.BigEndian.PutUint32(out[p.off:p.off+4], uint32(p.val))
			continue
		}
		binary.BigEndian.PutUint64(out[p.off:p.off+8], p.val)
	}
	return out, len(patches), nil
}

func offlineSettingsRev(infoJSON []byte) string {
	var info struct {
		Rev struct {
			ST string `json:"st"`
		} `json:"rev"`
	}
	if err := json.Unmarshal(infoJSON, &info); err != nil {
		return ""
	}
	return info.Rev.ST
}

// RollOfflineSettingsTimes 在服务端启动时调用：把服务端 CDN 副本与客户端本地
// anvil 缓存里的 SETTINGS_DATASET 活动到期时间顺延到 now+10 年。客户端启动不请求
// .ds（直接读 anvil 缓存），所以两处都要改；launcher 仅在离线缓存签名变化时才
// 覆盖 anvil，因此改写后的 anvil 在下一次启动仍保留并被再次顺延。
func (s *Server) RollOfflineSettingsTimes(now time.Time) {
	if s == nil || now.Unix() <= 0 {
		return
	}
	nowUnix := uint64(now.Unix())
	var targets []string
	if dir := s.offlineCDNDir(); dir != "" {
		targets = append(targets, filepath.Join(dir, "settings_ds"))
	}
	if st := offlineSettingsRev(s.infoJSON); st != "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			targets = append(targets, filepath.Join(home, "AppData", "LocalLow", "Pinkcore", "Rise of Eros", filepath.FromSlash(settingsAnvilRelDir), st))
		}
	}
	for _, path := range targets {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		out, n, err := rollSettingsTimes(raw, nowUnix)
		if err != nil {
			if s.log != nil {
				s.log.Warn("offline settings time roll failed", "path", path, "err", err)
			}
			continue
		}
		if n == 0 || len(out) != len(raw) {
			continue
		}
		if err := os.WriteFile(path, out, 0o644); err != nil {
			if s.log != nil {
				s.log.Warn("offline settings time write failed", "path", path, "err", err)
			}
			continue
		}
		if s.log != nil {
			s.log.Info("offline settings times rolled", "path", path, "changes", n, "end", nowUnix+settingsRollSeconds)
		}
	}
}
