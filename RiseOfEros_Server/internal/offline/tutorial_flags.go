package offline

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// 本文件处理 storage 里 TUTORIAL_FLAG_DATA 的合并。
//
// 值格式（E21/E22 实测）：'!' + 1 个标记字节（'C' = FastLZ level1 压缩的 JSON 数组）+ base64 文本。
// 客户端会把整批教学旗标 PUT 回来，有时带回的是更旧的子集；教学进度只增不减，因此合并采用
// 「并集」而不是比较压缩后长度（压缩长度和旗标数量不成单调关系，实测会误判丢新旗标）。
//
// 注：FastLZ 解码出自 fastlz.c fastlz1_decompress：首字节取低 5 位，之后每轮的 ctrl 为原始字节
// （不能 &31，否则 0x60 这类匹配控制字会被当成字面量长度，解出乱码）。

// fastlz1Decompress 解码 FastLZ level-1 流。
func fastlz1Decompress(src []byte) ([]byte, bool) {
	if len(src) == 0 {
		return nil, false
	}
	out := make([]byte, 0, len(src)*2)
	ip := 0
	ctrl := uint32(src[ip] & 31)
	ip++
	for {
		if ctrl >= 32 {
			length := int(ctrl>>5) - 1
			ofs := int((ctrl & 31) << 8)
			ref := len(out) - ofs - 1
			if length == 6 {
				if ip >= len(src) {
					return nil, false
				}
				length += int(src[ip])
				ip++
			}
			if ip >= len(src) {
				return nil, false
			}
			ref -= int(src[ip])
			ip++
			length += 3
			if ref < 0 {
				return nil, false
			}
			for i := 0; i < length; i++ {
				if ref >= len(out) {
					return nil, false
				}
				out = append(out, out[ref])
				ref++
			}
		} else {
			n := int(ctrl) + 1
			if ip+n > len(src) {
				return nil, false
			}
			out = append(out, src[ip:ip+n]...)
			ip += n
		}
		if ip >= len(src) {
			break
		}
		ctrl = uint32(src[ip])
		ip++
	}
	return out, true
}

// fastlz1CompressLiterals 把 data 编成合法 FastLZ level-1 流（纯字面量块，每块 ≤32 字节）。
// 客户端 fastlz1_decompress 对字面量块直接拷贝，因此无需实现匹配压缩。
func fastlz1CompressLiterals(data []byte) []byte {
	out := make([]byte, 0, len(data)+len(data)/32+1)
	for i := 0; i < len(data); i += 32 {
		n := len(data) - i
		if n > 32 {
			n = 32
		}
		out = append(out, byte(n-1))
		out = append(out, data[i:i+n]...)
	}
	return out
}

// tutorialFlagList 解出 TUTORIAL_FLAG_DATA 的旗标列表（保持顺序）。
func tutorialFlagList(v []byte) ([]string, bool) {
	if len(v) < 3 || v[0] != '!' {
		return nil, false
	}
	s := string(v[2:])
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return nil, false
		}
	}
	tryParse := func(b []byte) ([]string, bool) {
		var flags []string
		if err := json.Unmarshal(b, &flags); err != nil {
			return nil, false
		}
		return flags, true
	}
	if flags, ok := tryParse(raw); ok {
		return flags, true
	}
	if dec, ok := fastlz1Decompress(raw); ok {
		if flags, ok := tryParse(dec); ok {
			return flags, true
		}
	}
	return nil, false
}

// encodeTutorialFlags 把旗标列表编码回 '!C' + base64(FastLZ level1 JSON)。
func encodeTutorialFlags(flags []string) ([]byte, bool) {
	js, err := json.Marshal(flags)
	if err != nil {
		return nil, false
	}
	comp := fastlz1CompressLiterals(js)
	return []byte("!C" + base64.StdEncoding.EncodeToString(comp)), true
}

// mergeTutorialFlags 合并新旧 TUTORIAL_FLAG_DATA：以旧为底、补上新的缺失旗标（并集、保序）。
// 任一方解不出来时返回 nil,false，调用方回退到原有策略。
func mergeTutorialFlags(old, nw []byte) ([]byte, bool) {
	oldFlags, okOld := tutorialFlagList(old)
	newFlags, okNew := tutorialFlagList(nw)
	if !okOld || !okNew {
		return nil, false
	}
	seen := make(map[string]bool, len(oldFlags)+len(newFlags))
	merged := make([]string, 0, len(oldFlags)+len(newFlags))
	for _, f := range oldFlags {
		if !seen[f] {
			seen[f] = true
			merged = append(merged, f)
		}
	}
	changed := false
	for _, f := range newFlags {
		if !seen[f] {
			seen[f] = true
			merged = append(merged, f)
			changed = true
		}
	}
	if !changed {
		// 新值没有带来任何新旗标：保留旧压缩串原样（避免无意义改写触发客户端重同步）。
		return old, true
	}
	enc, ok := encodeTutorialFlags(merged)
	if !ok {
		return nil, false
	}
	return enc, true
}

// tutorialFlagsDebug 返回旗标列表（日志/诊断用）。
func tutorialFlagsDebug(v []byte) string {
	flags, ok := tutorialFlagList(v)
	if !ok {
		return ""
	}
	return strings.Join(flags, ",")
}

// completeBlockedErosTutorial marks the known stuck Eros menu tutorial as
// completed for every existing account that lacks its Finish flag, including
// saves created before the tutorial ever recorded its Begin marker.
func completeBlockedErosTutorial(storage []byte) ([]byte, bool) {
	const key = "TUTORIAL_FLAG_DATA"
	const finish = "ErosmenututorialFin_Finish"
	values, _, err := decodeStorageEntries(storage)
	if err != nil {
		return storage, false
	}
	flags, ok := tutorialFlagList(values[key])
	if !ok {
		return storage, false
	}
	for _, flag := range flags {
		if flag == finish {
			return storage, false
		}
	}
	flags = append(flags, finish)
	encoded, ok := encodeTutorialFlags(flags)
	if !ok {
		return storage, false
	}
	entry := pbwire.AppendBytes(nil, 1, []byte(key))
	entry = pbwire.AppendBytes(entry, 2, encoded)
	return mergeStorage(storage, pbwire.AppendBytes(nil, 1, entry)), true
}

// freshAccountTutorialStorage marks the known stuck Eros menu tutorial as
// completed for newly-created accounts, and enables Gentleman Mode so the
// Eros film scene renders instead of the censored/blank placeholder. It
// intentionally seeds no other progress.
//
// 2026-12-29 note: seeding the earlier canonical flag chain (1-0 ... 1-2) makes
// an empty-progress new account replay the 1-1 story tutorial and fall back to
// the login page, so only the trailing Finish flag is seeded here.
func freshAccountTutorialStorage() []byte {
	value, ok := encodeTutorialFlags([]string{"ErosmenututorialFin_Finish"})
	if !ok {
		return nil
	}
	out := pbwire.AppendBytes(nil, 1, storageEntryBytes("TUTORIAL_FLAG_DATA", value))
	return pbwire.AppendBytes(out, 1, storageEntryBytes("IS_GENTLEMAN_MODE_ON", []byte("true")))
}

func storageEntryBytes(key string, value []byte) []byte {
	entry := pbwire.AppendBytes(nil, 1, []byte(key))
	return pbwire.AppendBytes(entry, 2, value)
}
