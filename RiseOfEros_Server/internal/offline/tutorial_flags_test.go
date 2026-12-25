package offline

import (
	"strings"
	"testing"
)

// 真实存档里 TUTORIAL_FLAG_DATA 的值（2026-12-24 实测，'!C' + base64(FastLZ1)）。
const goldenTutorialValue = "!CDFsiMS0wX1N0YXJ0IixgCwlSZXN1bHRfRW5kIBAFQVZHMDFf4AQSAjEtMeAALwhUZWFtQnVpbGQgKkAX4AQoCEdhY2hhT25jZeAALgIxLTLgBAvgBC5AagAy4AoSEUV4aXR+TWlzc2lvblJld2FyZCBs4AQPCH5Fcm9zTHZVcCAYAEUgChRtZW51dHV0b3JpYWxGaW5fQmVnaW7gDhsgHwJpc2ggHAMxLTVFQGkOUmVzb3VyY2UgKHRlbXAp4AoZASJd"

func TestTutorialFlagListGolden(t *testing.T) {
	flags, ok := tutorialFlagList([]byte(goldenTutorialValue))
	if !ok {
		t.Fatalf("golden value decode failed")
	}
	if len(flags) != 16 {
		t.Fatalf("want 16 flags, got %d: %v", len(flags), flags)
	}
	for i, want := range []string{"1-0_Start", "GachaOnce_Start", "ErosmenututorialFin_Finish", "1-5Exit~Resource"} {
		found := false
		for _, f := range flags {
			if f == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("flag %q missing (idx %d): %v", want, i, flags)
		}
	}
}

func TestTutorialFlagsRoundTrip(t *testing.T) {
	flags, ok := tutorialFlagList([]byte(goldenTutorialValue))
	if !ok {
		t.Fatalf("golden decode failed")
	}
	flags = append(flags, "GachaOnce_Result_End")
	enc, ok := encodeTutorialFlags(flags)
	if !ok {
		t.Fatalf("encode failed")
	}
	dec, ok := tutorialFlagList(enc)
	if !ok {
		t.Fatalf("decode of our own encoding failed: %s", enc)
	}
	if strings.Join(dec, ",") != strings.Join(flags, ",") {
		t.Fatalf("roundtrip mismatch:\n got %v\nwant %v", dec, flags)
	}
}

func TestMergeTutorialFlagsUnion(t *testing.T) {
	old, ok := encodeTutorialFlags([]string{"A", "B", "GachaOnce_Start"})
	if !ok {
		t.Fatal("encode old")
	}
	// 客户端带回更旧的子集：不能把 B/GachaOnce_Start 冲掉。
	older, ok := encodeTutorialFlags([]string{"A"})
	if !ok {
		t.Fatal("encode older")
	}
	merged, ok := mergeTutorialFlags(old, older)
	if !ok {
		t.Fatal("merge failed")
	}
	flags, ok := tutorialFlagList(merged)
	if !ok {
		t.Fatal("decode merged")
	}
	if strings.Join(flags, ",") != "A,B,GachaOnce_Start" {
		t.Fatalf("union lost flags: %v", flags)
	}
	// 客户端带来新旗标：要能加进来（旧实现按压缩长度比较可能丢掉）。
	newer, ok := encodeTutorialFlags([]string{"A", "C_Result_End"})
	if !ok {
		t.Fatal("encode newer")
	}
	merged2, ok := mergeTutorialFlags(old, newer)
	if !ok {
		t.Fatal("merge2 failed")
	}
	flags2, ok := tutorialFlagList(merged2)
	if !ok {
		t.Fatal("decode merged2")
	}
	if strings.Join(flags2, ",") != "A,B,GachaOnce_Start,C_Result_End" {
		t.Fatalf("union missed new flags: %v", flags2)
	}
}

func TestFastLZLiteralsOnlyInternal(t *testing.T) {
	// 超过 32 字节，覆盖多块字面量编码。
	in := `["1-0_Start","1-0_Result_End","GachaOnce_Start","GachaOnce_Result_End","AVG01_Result_End"]`
	enc := fastlz1CompressLiterals([]byte(in))
	dec, ok := fastlz1Decompress(enc)
	if !ok || string(dec) != in {
		t.Fatalf("literal roundtrip failed ok=%v got=%q", ok, dec)
	}
}
