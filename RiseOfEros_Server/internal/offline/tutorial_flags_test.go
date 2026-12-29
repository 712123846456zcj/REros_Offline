package offline

import (
	"bytes"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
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

func TestCompleteBlockedErosTutorialForEveryIncompleteGuide(t *testing.T) {
	for _, tc := range []struct {
		name          string
		flags         []string
		wantChanged   bool
		wantHasFinish bool
	}{
		{name: "started guide is skipped", flags: []string{"A", "ErosmenututorialFin_Begin", "B"}, wantChanged: true, wantHasFinish: true},
		{name: "finished guide is unchanged", flags: []string{"A", "ErosmenututorialFin_Begin", "ErosmenututorialFin_Finish", "B"}, wantHasFinish: true},
		{name: "unstarted legacy guide is skipped", flags: []string{"A", "B"}, wantChanged: true, wantHasFinish: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, ok := encodeTutorialFlags(tc.flags)
			if !ok {
				t.Fatal("encode flags")
			}
			entry := pbwire.AppendBytes(nil, 1, []byte("TUTORIAL_FLAG_DATA"))
			entry = pbwire.AppendBytes(entry, 2, value)
			storage := pbwire.AppendBytes(nil, 1, entry)
			got, changed := completeBlockedErosTutorial(storage)
			if changed != tc.wantChanged {
				t.Fatalf("changed=%t want=%t", changed, tc.wantChanged)
			}
			values, _, err := decodeStorageEntries(got)
			if err != nil {
				t.Fatal(err)
			}
			flags, ok := tutorialFlagList(values["TUTORIAL_FLAG_DATA"])
			if !ok {
				t.Fatal("decode result flags")
			}
			hasFinish := false
			for _, flag := range flags {
				if flag == "ErosmenututorialFin_Finish" {
					hasFinish = true
				}
			}
			if hasFinish != tc.wantHasFinish {
				t.Fatalf("finish=%t flags=%v", hasFinish, flags)
			}
			if !tc.wantChanged && !bytes.Equal(got, storage) {
				t.Fatal("unchanged tutorial flags changed storage")
			}
			if tc.wantChanged {
				if len(flags) != len(tc.flags)+1 || flags[len(flags)-2] != "B" {
					t.Fatalf("existing flag order changed: %v", flags)
				}
				again, changed := completeBlockedErosTutorial(got)
				if changed || !bytes.Equal(again, got) {
					t.Fatal("migration is not idempotent")
				}
			}
		})
	}
}

func TestFreshAccountTutorialStorageEnablesGentlemanMode(t *testing.T) {
	storage := freshAccountTutorialStorage()
	vals, _, err := decodeStorageEntries(storage)
	if err != nil {
		t.Fatalf("decode fresh storage: %v", err)
	}
	if diff := tutorialFlagsDebug(vals["TUTORIAL_FLAG_DATA"]); !strings.Contains(diff, "ErosmenututorialFin_Finish") {
		t.Fatalf("fresh tutorial flags = %q", diff)
	}
	flags, ok := tutorialFlagList(vals["TUTORIAL_FLAG_DATA"])
	if !ok {
		t.Fatalf("decode fresh tutorial flags failed: %q", tutorialFlagsDebug(vals["TUTORIAL_FLAG_DATA"]))
	}
	if len(flags) != 1 {
		t.Fatalf("fresh tutorial initialization must not seed story tutorial flags, got %v", flags)
	}
	if got := string(vals["IS_GENTLEMAN_MODE_ON"]); got != "true" {
		t.Fatalf("fresh gentleman mode = %q", got)
	}
}
