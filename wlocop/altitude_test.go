package main

// 海拔/水平精度/垂直精度移植的专项测试。
//
// 这三项对应 Apple WLOC 的 Location 字段 5 / 3 / 6，
// 依据是上游 OpenHRTT/wloc 的 BSSIDApp.pb.swift（_protobuf_nameMap）。
//
// 三件最容易出错的地方，各有一个测试盯着：
//  1. 字段号：altitude 是 5 不是 4（4 是 unknown_value4）
//  2. 缩放：海拔是整数米、不乘 1e8；只有经纬度才乘
//  3. 缺失字段：Apple 响应里通常没有 5/6，必须能追加而非只改

import (
	"math"
	"os"
	"testing"
)

// readLocationFields 从改写后的 protobuf 里取出第一个 Location 的全部字段。
func readLocationFields(t *testing.T, pb []byte) map[int]uint64 {
	t.Helper()
	top, err := parseFields(pb)
	if err != nil {
		t.Fatalf("parseFields(顶层): %v", err)
	}
	for _, f := range top {
		if f.no != 2 || f.wt != 2 {
			continue
		}
		wd, err := innerData(f.content)
		if err != nil {
			t.Fatalf("innerData(WifiDevice): %v", err)
		}
		wdf, err := parseFields(wd)
		if err != nil {
			t.Fatalf("parseFields(WifiDevice): %v", err)
		}
		for _, g := range wdf {
			if g.no != 2 || g.wt != 2 {
				continue
			}
			loc, err := innerData(g.content)
			if err != nil {
				t.Fatalf("innerData(Location): %v", err)
			}
			locf, err := parseFields(loc)
			if err != nil {
				t.Fatalf("parseFields(Location): %v", err)
			}
			out := make(map[int]uint64, len(locf))
			for _, lf := range locf {
				if lf.wt != 0 {
					continue
				}
				v, _, err := readVarint(lf.content, 0)
				if err != nil {
					continue
				}
				out[lf.no] = v
			}
			return out
		}
	}
	t.Fatalf("响应里没有找到 wifi_devices[].location")
	return nil
}

func makeWLocEnvelope(t *testing.T, loc []byte) []byte {
	t.Helper()
	wd := makeWifiDeviceBytes("aa:bb:cc:dd:ee:ff", loc)
	wf, err := parseFields(wd)
	if err != nil {
		t.Fatalf("parseFields(wifiDevice): %v", err)
	}
	wdb := serializeFields(wf)
	outer := append([]byte{}, writeVarint(2<<3|2)...)
	outer = append(outer, writeVarint(uint64(len(wdb)))...)
	outer = append(outer, wdb...)
	return outer
}

// 三个新字段应被正确写入，且字段号与上游一致。
func TestAltitudeAndAccuracyFields(t *testing.T) {
	// 原始响应里**只**有字段 1/2/3/4，不含 5 和 6 ——
	// 这正是 Apple 设备的真实情形，也是不用 upsert 就写不进去的原因。
	loc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	pb := makeWLocEnvelope(t, loc)

	// math.Round 不是常量，不能放进 const 块，所以用 var。
	// 一律用 int64 承接，方便跟反序列化出来的值直接比较。
	var (
		wantAlt   int64 = 480
		wantHacc  int64 = 4
		wantVacc  int64 = 10
		wantLatIn int64 = int64(math.Round(39.9042 * 1e8))
	)

	out, changed, err := patchWloc(pb, 39.9042, 116.4074,
		int(wantHacc), float64(wantAlt), int(wantVacc))
	if err != nil || !changed {
		t.Fatalf("patchWloc: changed=%v err=%v", changed, err)
	}

	got := readLocationFields(t, out)

	// 字段号必须是 5（altitude），不是 4
	if v, ok := got[5]; !ok || int64(v) != wantAlt {
		t.Errorf("altitude 应写在字段 5 且为 %d, 实得 存在=%v 值=%d",
			wantAlt, ok, v)
	}
	// 海拔不缩放：写进去的应是整数米本身
	if int64(got[5]) != 480 {
		t.Errorf("altitude 未按整数米写入(不应乘 1e8): %d", got[5])
	}
	// 垂直精度在字段 6
	if v, ok := got[6]; !ok || int64(v) != wantVacc {
		t.Errorf("vertical_accuracy 应写在字段 6 且为 %d, 实得 存在=%v 值=%d",
			wantVacc, ok, v)
	}
	// 水平精度在字段 3，且应被更新为 hacc
	if v, ok := got[3]; !ok || int64(v) != wantHacc {
		t.Errorf("horizontal_accuracy 应为 %d, 实得 %d (存在=%v)", wantHacc, v, ok)
	}
	// 经纬度仍乘 1e8
	if v, ok := got[1]; !ok || int64(v) != wantLatIn {
		t.Errorf("latitude 应为 %d, 实得 %d (存在=%v)", wantLatIn, v, ok)
	}
}

// 字段 4 是 unknown_value4，不是 altitude：海拔 880 必须落在字段 5，
// 且字段 4 要保持原样透传（不被我们覆盖）。
//
// 上游 Swift 把 4 写成固定值 3，但那是整段构造 Location；我们是改写
// Apple 自己的响应，原则是「只动要改的字段，其余原样保留」。
func TestUnknownValue4NotAltitude(t *testing.T) {
	loc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	pb := makeWLocEnvelope(t, loc)
	out, _, err := patchWloc(pb, 39.9042, 116.4074, 4, 880, 10)
	if err != nil {
		t.Fatalf("patchWloc: %v", err)
	}
	got := readLocationFields(t, out)
	// makeLocationBytes 写的是 999，这里必须仍是 999（透传，不能被覆盖）
	if int64(got[4]) != 999 {
		t.Errorf("字段 4 (unknown_value4) 应原样透传为 999, 实得 %d", got[4])
	}
	// 海拔 880 必须落在字段 5，不能串到 4
	if int64(got[5]) != 880 {
		t.Errorf("altitude=880 应落在字段 5, 实得 %d", got[5])
	}
}

// 负海拔（低于海平面）必须正确编码成 protobuf 变长整数。
func TestNegativeAltitude(t *testing.T) {
	loc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	pb := makeWLocEnvelope(t, loc)
	out, _, err := patchWloc(pb, 39.9042, 116.4074, 4, -50, 10)
	if err != nil {
		t.Fatalf("patchWloc: %v", err)
	}
	got := readLocationFields(t, out)
	// -50 在 int64 补码里是全 1，读回来按 int64 解释应得 -50
	if int64(got[5]) != -50 {
		t.Errorf("负海拔应往返为 -50, 实得 %d", int64(got[5]))
	}
}

// upsertVarintField：字段不存在时必须追加，存在时必须改值。
func TestUpsertVarintField(t *testing.T) {
	// 已有字段 1、3
	fs := []pfield{}
	fs = upsertVarintField(fs, 1, 100)
	fs = upsertVarintField(fs, 3, 25)

	// 不存在的字段 5 应被追加
	fs = upsertVarintField(fs, 5, 480)
	if len(fs) != 3 {
		t.Fatalf("应追加为 3 个字段, 实得 %d", len(fs))
	}
	// 顺序应按字段号升序
	for i, want := range []int{1, 3, 5} {
		if fs[i].no != want {
			t.Errorf("第 %d 个字段号应为 %d, 实得 %d", i, want, fs[i].no)
		}
	}

	// 再设一次应改值而非重复追加
	fs = upsertVarintField(fs, 5, 999)
	if len(fs) != 3 {
		t.Fatalf("重复设置不应追加, 字段数变为 %d", len(fs))
	}
	// 反序列化确认值确实是 999
	raw := serializeFields(fs)
	pf, err := parseFields(raw)
	if err != nil {
		t.Fatalf("parseFields: %v", err)
	}
	var v5 uint64
	for _, f := range pf {
		if f.no == 5 {
			v5, _, _ = readVarint(f.content, 0)
		}
	}
	if v5 != 999 {
		t.Errorf("字段 5 应被改为 999, 实得 %d", v5)
	}
}

// 旧版 settings.json（无 altitude / vertical_accuracy）要能正常加载。
func TestLegacySettingsFile(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/settings.json"
	// 旧格式：只有 latitude/longitude/accuracy/enabled
	if err := os.WriteFile(p,
		[]byte(`{"latitude":31.2304,"longitude":121.4737,"accuracy":25,"enabled":true}`),
		0644); err != nil {
		t.Fatalf("写旧格式文件失败: %v", err)
	}
	s := newStore(p).get()
	if s.horizontalAcc() != 25 {
		t.Errorf("旧文件的水平精度应保留为 25, 实得 %d", s.horizontalAcc())
	}
	if s.verticalAcc() != defaultVerticalAccuracy {
		t.Errorf("旧文件缺垂直精度时应回落默认值 %d, 实得 %d",
			defaultVerticalAccuracy, s.verticalAcc())
	}
	if s.altitudeOrDefault() != defaultAltitude {
		t.Errorf("旧文件缺海拔时应回落默认值 %v, 实得 %v",
			defaultAltitude, s.altitudeOrDefault())
	}
}

// 显式设置 altitude=0 应被尊重（0 是合法海拔，不是"未设置"）。
// 用指针区分「未设置」与「用户明确要 0」。
func TestExplicitZeroAltitude(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/settings.json"
	if err := os.WriteFile(p,
		[]byte(`{"latitude":1,"longitude":2,"accuracy":4,"altitude":0,"vertical_accuracy":0,"enabled":true}`),
		0644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	s := newStore(p).get()
	if s.altitudeOrDefault() != 0 {
		t.Errorf("显式 altitude=0 应被保留, 实得 %v", s.altitudeOrDefault())
	}
	if s.verticalAcc() != 0 {
		t.Errorf("显式 vertical_accuracy=0 应被保留, 实得 %d", s.verticalAcc())
	}
}

// 默认值应与上游 2026-10-06 的 AppWLocLockParameters 一致。
func TestDefaultsMatchUpstream(t *testing.T) {
	if defaultHorizontalAccuracy != 4 {
		t.Errorf("上游默认水平精度为 4, 实得 %d", defaultHorizontalAccuracy)
	}
	if defaultVerticalAccuracy != 10 {
		t.Errorf("上游默认垂直精度为 10, 实得 %d", defaultVerticalAccuracy)
	}
	if defaultAltitude != 480 {
		t.Errorf("上游默认海拔为 480, 实得 %v", defaultAltitude)
	}
}
