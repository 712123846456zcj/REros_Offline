package offline

import (
	"bytes"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 商店页与商品的长期时限。原版常驻页/商品统一使用 {1:10800, 2:2019697200}
// （2034-01-01）；客户端据此判定为常驻，不显示下架倒计时。
const (
	shopPermanentStart uint64 = 10800
	shopPermanentEnd   uint64 = 2019697200
)

func shopPermanentDuration() []byte {
	return pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, shopPermanentStart), 2, shopPermanentEnd)
}

// applyPermanentShopTimes 处理 /player/partial?proj=shops 形态：
// top #2 → block #17 → 模块 17。
func applyPermanentShopTimes(raw []byte) []byte {
	out, _ := rewriteProjectionChildren(raw, 2, func(block []byte) ([]byte, bool) {
		return rewriteProjectionChildren(block, 17, rewriteShopModuleTimes)
	})
	return out
}

// applyPermanentShopLoginTimes 处理 /login 快照形态：
// top #2 → 快照容器 #2 → block #17 → 模块 17。
func applyPermanentShopLoginTimes(login []byte) []byte {
	out, _ := rewriteProjectionChildren(login, 2, func(blk2 []byte) ([]byte, bool) {
		return rewriteProjectionChildren(blk2, 2, func(block []byte) ([]byte, bool) {
			return rewriteProjectionChildren(block, 17, rewriteShopModuleTimes)
		})
	})
	return out
}

// rewriteShopModuleTimes 遍历模块 17：repeated #1 商店条目 → #2 商店 → #2 页 → #2 页 body；
// 同时把 Shops 顶层 #2 ExpireAt 写成常驻终点，避免客户端判定商店已过期而反复重建全部商品对象。
func rewriteShopModuleTimes(module []byte) ([]byte, bool) {
	out, changed := rewriteProjectionChildren(module, 1, rewriteShopEntryTimes)
	fields, err := pbwire.Decode(out)
	if err != nil {
		return out, changed
	}
	hasExpire := false
	expireChanged := false
	for _, f := range fields {
		if f.Num == 2 && f.Wire == 0 {
			hasExpire = true
			if f.Var != shopPermanentEnd {
				expireChanged = true
			}
		}
	}
	if !hasExpire {
		out = pbwire.AppendUvarint(out, 2, shopPermanentEnd)
		return out, true
	}
	if !expireChanged {
		return out, changed
	}
	rebuilt := make([]byte, 0, len(out)+10)
	for _, f := range fields {
		if f.Num == 2 && f.Wire == 0 {
			rebuilt = pbwire.AppendUvarint(rebuilt, 2, shopPermanentEnd)
			continue
		}
		rebuilt = appendField(rebuilt, f)
	}
	return rebuilt, true
}

// rewriteShopEntryTimes 处理单个商店条目：条目 #2 商店 → 商店 #2 页 → 页 #2 body。
func rewriteShopEntryTimes(entry []byte) ([]byte, bool) {
	return rewriteProjectionChildren(entry, 2, func(shop []byte) ([]byte, bool) {
		return rewriteProjectionChildren(shop, 2, func(page []byte) ([]byte, bool) {
			return rewriteProjectionChildren(page, 2, rewriteShopPageTimes)
		})
	})
}

// rewriteShopPageTimes 把页 body 的 #2 页时限与 repeated #4 商品的 #5 时限
// 统一写成常驻时限。商品内容 (#6/#7/#11 等) 原样保留。
func rewriteShopPageTimes(body []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(body)
	if err != nil {
		return body, false
	}
	dur := shopPermanentDuration()
	changed := false
	hasDuration := false
	out := make([]byte, 0, len(body)+len(dur))
	for _, f := range fields {
		if f.Num == 2 && f.Wire == 2 {
			hasDuration = true
			if !bytes.Equal(f.Data, dur) {
				changed = true
				out = pbwire.AppendBytes(out, 2, dur)
				continue
			}
			out = appendField(out, f)
			continue
		}
		if f.Num == 4 && f.Wire == 2 {
			if updated, ok := rewriteShopCommodityTime(f.Data); ok {
				changed = true
				out = pbwire.AppendBytes(out, 4, updated)
				continue
			}
		}
		out = appendField(out, f)
	}
	if !hasDuration {
		changed = true
		out = pbwire.AppendBytes(out, 2, dur)
	}
	if !changed {
		return body, false
	}
	return out, true
}

// rewriteShopCommodityTime 把单个商品的 #5 时限写成常驻时限。
func rewriteShopCommodityTime(commodity []byte) ([]byte, bool) {
	fields, err := pbwire.Decode(commodity)
	if err != nil {
		return commodity, false
	}
	dur := shopPermanentDuration()
	changed := false
	found := false
	out := make([]byte, 0, len(commodity)+len(dur))
	for _, f := range fields {
		if f.Num == 5 && f.Wire == 2 {
			found = true
			if !bytes.Equal(f.Data, dur) {
				changed = true
				out = pbwire.AppendBytes(out, 5, dur)
				continue
			}
			out = appendField(out, f)
			continue
		}
		out = appendField(out, f)
	}
	if !found {
		changed = true
		out = pbwire.AppendBytes(out, 5, dur)
	}
	if !changed {
		return commodity, false
	}
	return out, true
}
