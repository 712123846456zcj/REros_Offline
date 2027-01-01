package offline

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func testMPStr(s string) []byte {
	if len(s) < 32 {
		return append([]byte{byte(0xa0 | len(s))}, s...)
	}
	return append([]byte{0xd9, byte(len(s))}, s...)
}

func testMPArray(n int, items ...[]byte) []byte {
	out := []byte{byte(0x90 | n)}
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

func testMPUint32(v uint32) []byte {
	b := make([]byte, 5)
	b[0] = 0xce
	binary.BigEndian.PutUint32(b[1:], v)
	return b
}

// buildTestSettings 构造一个最小 [tables, schema] msgpack 文档。
func buildTestSettings(tableName string, cols []string, rows ...[]byte) []byte {
	var tables []byte
	tables = append(tables, testMPStr(tableName)...)
	tables = append(tables, testMPArray(len(rows), rows...)...)

	colBytes := make([][]byte, 0, len(cols))
	types := make([][]byte, 0, len(cols))
	for _, c := range cols {
		colBytes = append(colBytes, testMPStr(c))
		types = append(types, testMPStr("Timestamp"))
	}
	var schema []byte
	schema = append(schema, testMPStr(tableName)...)
	schema = append(schema, testMPArray(2, testMPArray(len(cols), colBytes...), testMPArray(len(cols), types...))...)

	top := []byte{0x92, 0x81}
	top = append(top, tables...)
	top = append(top, 0x81)
	top = append(top, schema...)
	return top
}

func TestRollSettingsTimesExtendsFutureEnd(t *testing.T) {
	row := testMPArray(3,
		testMPStr("AwakenEvent029"),
		testMPUint32(1799118000),
		testMPUint32(uint32(settingsPermanentEnd)),
	)
	raw := buildTestSettings("AwakenEvent", []string{"Id", "StartTime", "EndTime"}, row)
	now := uint64(1798732800)
	out, n, err := rollSettingsTimes(raw, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("changes = %d, want 1", n)
	}
	if len(out) != len(raw) {
		t.Fatalf("len changed: %d -> %d", len(raw), len(out))
	}
	want := make([]byte, 4)
	binary.BigEndian.PutUint32(want, uint32(now+settingsRollSeconds))
	if bytes.Count(out, want) != 1 {
		t.Fatal("rolled EndTime not found")
	}
	// StartTime 不变
	start := make([]byte, 4)
	binary.BigEndian.PutUint32(start, 1799118000)
	if !bytes.Contains(out, start) {
		t.Fatal("StartTime was modified")
	}
	// 再次以同一 now 滚动应无变化（新值 == now+10y 且不再匹配旧值集合）
	if _, again, err := rollSettingsTimes(out, now); err != nil || again != 0 {
		t.Fatalf("second roll changes=%d err=%v, want 0", again, err)
	}
	// 之后每次启动 now 增大 → 时间继续往后顺延
	out2, n2, err := rollSettingsTimes(out, now+86400)
	if err != nil || n2 != 1 {
		t.Fatalf("next roll changes=%d err=%v, want 1", n2, err)
	}
	if !bytes.Contains(out2, func() []byte {
		b := make([]byte, 4)
		binary.BigEndian.PutUint32(b, uint32(now+86400+settingsRollSeconds))
		return b
	}()) {
		t.Fatal("rolled EndTime not advanced on next launch")
	}
}

func TestRollSettingsTimesSkipsOtherColumns(t *testing.T) {
	row := testMPArray(3,
		testMPStr("x"),
		testMPUint32(uint32(settingsPermanentEnd)),
		testMPArray(1, testMPStr("hello")),
	)
	raw := buildTestSettings("UnrelatedTable", []string{"Name", "EndTime", "Note"}, row)
	out, n, err := rollSettingsTimes(raw, 1798732800)
	if err != nil || n != 0 {
		t.Fatalf("changes=%d err=%v, want 0", n, err)
	}
	if !bytes.Equal(out, raw) {
		t.Fatal("unrelated table modified")
	}
}

// 真实 settings_ds 自检：可解析、可滚动、长度不变；滚动后同一 now 再滚动无变化。
func TestRollRealSettingsDataset(t *testing.T) {
	path := filepath.Join("..", "..", "data", "offline_cdn", "settings_ds")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("settings_ds 缺失，跳过: %v", err)
	}
	now := uint64(1798732800)
	out, n, err := rollSettingsTimes(raw, now)
	if err != nil {
		t.Fatalf("roll real settings: %v", err)
	}
	if n == 0 {
		t.Fatal("no event end timestamps rolled in real settings_ds")
	}
	if len(out) != len(raw) {
		t.Fatalf("len changed: %d -> %d", len(raw), len(out))
	}
	if _, again, err := rollSettingsTimes(out, now); err != nil || again != 0 {
		t.Fatalf("second roll changes=%d err=%v, want 0", again, err)
	}
	// 原文件里 1911265140 出现次数 = 被替换次数（新 now+10y ≠ 1911265140）
	old := make([]byte, 4)
	binary.BigEndian.PutUint32(old, uint32(settingsPermanentEnd))
	if got := bytes.Count(out, old); got != 0 {
		t.Fatalf("settings still contain permanent marker x%d", got)
	}
}
