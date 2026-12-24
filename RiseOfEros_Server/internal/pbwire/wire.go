// Package pbwire 是 protobuf wire 格式的最小读写实现（不依赖生成代码）。
package pbwire

import "errors"

// ErrMalformed 表示输入不是合法的 protobuf wire 数据。
var ErrMalformed = errors.New("pbwire: malformed varint or field")

// Field 是一个已解码的 protobuf 字段。
type Field struct {
	Num   int
	Wire  int
	Var   uint64 // wire 0
	Data  []byte // wire 2：长度界定字段的内容（不含长度前缀）
	Fixed []byte // wire 1（8 字节）/ wire 5（4 字节）的原始小端字节
}

// Decode 解码顶层字段（嵌套消息不展开）。
func Decode(b []byte) ([]Field, error) {
	var out []Field
	pos := 0
	for pos < len(b) {
		tag, n := readVarint(b[pos:])
		if n <= 0 {
			return nil, ErrMalformed
		}
		pos += n
		f := Field{Num: int(tag >> 3), Wire: int(tag & 7)}
		switch f.Wire {
		case 0:
			v, n := readVarint(b[pos:])
			if n <= 0 {
				return nil, ErrMalformed
			}
			f.Var = v
			pos += n
		case 1:
			if pos+8 > len(b) {
				return nil, ErrMalformed
			}
			f.Fixed = b[pos : pos+8]
			pos += 8
		case 2:
			l, n := readVarint(b[pos:])
			if n <= 0 || l > uint64(len(b)-pos-n) {
				return nil, ErrMalformed
			}
			pos += n
			f.Data = b[pos : pos+int(l)]
			pos += int(l)
		case 5:
			if pos+4 > len(b) {
				return nil, ErrMalformed
			}
			f.Fixed = b[pos : pos+4]
			pos += 4
		default:
			return nil, ErrMalformed
		}
		out = append(out, f)
	}
	return out, nil
}

// AppendVarint 追加一个 varint。
func AppendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

// AppendBytes 追加一个 wire-type 2（长度界定）字段。
func AppendBytes(b []byte, num int, data []byte) []byte {
	b = AppendVarint(b, uint64(num)<<3|2)
	b = AppendVarint(b, uint64(len(data)))
	return append(b, data...)
}

// AppendUvarint 追加一个 wire-type 0 字段。
func AppendUvarint(b []byte, num int, v uint64) []byte {
	b = AppendVarint(b, uint64(num)<<3|0)
	return AppendVarint(b, v)
}

// AppendFixed32 追加一个 wire-type 5 字段（4 字节原始小端数据）。
func AppendFixed32(b []byte, num int, raw []byte) []byte {
	b = AppendVarint(b, uint64(num)<<3|5)
	return append(b, raw...)
}

// AppendFixed64 追加一个 wire-type 1 字段（8 字节原始小端数据）。
func AppendFixed64(b []byte, num int, raw []byte) []byte {
	b = AppendVarint(b, uint64(num)<<3|1)
	return append(b, raw...)
}

func readVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		v |= uint64(c&0x7f) << (7 * uint(i))
		if c < 0x80 {
			return v, i + 1
		}
	}
	return 0, -1
}

// ReplaceBytes 把顶层第一个编号为 num 的长度界定字段替换成 val（其余字段原样拷贝）。
// 找不到时返回原数据与 false。
func ReplaceBytes(b []byte, num int, val []byte) ([]byte, bool) {
	out := make([]byte, 0, len(b))
	pos := 0
	replaced := false
	for pos < len(b) {
		start := pos
		tag, n := readVarint(b[pos:])
		if n <= 0 {
			return b, false
		}
		pos += n
		wire := int(tag & 7)
		fnum := int(tag >> 3)
		switch wire {
		case 0:
			_, n = readVarint(b[pos:])
			if n <= 0 {
				return b, false
			}
			pos += n
		case 1:
			pos += 8
		case 2:
			l, n := readVarint(b[pos:])
			if n <= 0 {
				return b, false
			}
			pos += n + int(l)
		case 5:
			pos += 4
		default:
			return b, false
		}
		if pos > len(b) {
			return b, false
		}
		if !replaced && fnum == num && wire == 2 {
			out = append(out, b[start:start+n]...)
			out = AppendVarint(out, uint64(len(val)))
			out = append(out, val...)
			replaced = true
			continue
		}
		out = append(out, b[start:pos]...)
	}
	if !replaced {
		return b, false
	}
	return out, true
}
