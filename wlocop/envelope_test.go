package main

import (
	"bytes"
	"math"
	"testing"
)

// TestEnvelopeBothVariantsLengthRewrite 验证 0x01 / 0x03 信封在改写后, 长度字段都被
// 正确回填为 2 字节 (位于 offset 8), 且变体位 (前缀第 5 字节) 原样保留。
//
// 回归背景: 曾误判 0x03 为 12 字节前缀 + 4 字节长度 (protobuf 从 offset 12 起),
// 而实测 0x03 与 0x01 结构完全相同 (8 字节前缀 + 2 字节长度, protobuf 从 offset 10 起)。
// 旧逻辑让 0x03 响应被多剥 2 字节、回写时长度写错偏移, iOS 拒收整段响应。
func TestEnvelopeBothVariantsLengthRewrite(t *testing.T) {
	// 构造一个真实坐标 (北京) 的 WifiDevice 响应
	realLat := int64(3990870000) // 39.9087
	realLon := int64(1163975000) // 116.3975
	loc := makeLocationBytes(realLat, realLon, 50)
	wd := makeWifiDeviceBytes("aa:bb:cc:dd:ee:ff", loc)
	inner := makeAppleWLocBytes(wd) // 顶层 field 2 包裹 WifiDevice

	fakeLat := int64(math.Round(31.2304 * 1e8))
	fakeLon := int64(math.Round(121.4737 * 1e8))

	for _, variant := range []byte{0x01, 0x03} {
		// 手动组 envelope (8 字节前缀 + 2 字节大端长度)
		prefix := []byte{0x00, 0x01, 0x00, 0x00, 0x00, variant, 0x00, 0x00}
		env := append([]byte{}, prefix...)
		env = append(env, byte(len(inner)>>8), byte(len(inner)&0xff))
		env = append(env, inner...)

		// patchWloc 接收 gzip 流
		gz, err := gzipData(env)
		if err != nil {
			t.Fatalf("variant %#x gzip: %v", variant, err)
		}
		patched, changed, err := patchWloc(gz, 31.2304, 121.4737, 4, 8, 10)
		if err != nil {
			t.Fatalf("variant %#x patchWloc err: %v", variant, err)
		}
		if !changed {
			t.Fatalf("variant %#x 期望改写", variant)
		}
		dec, err := gunzipData(patched)
		if err != nil {
			t.Fatalf("variant %#x gunzip 失败 (信封已损坏?): %v", variant, err)
		}
		// 1) 变体位保留
		if dec[5] != variant {
			t.Fatalf("variant %#x 变体位被改写: %#x", variant, dec[5])
		}
		// 2) 长度字段 (offset 8 的 2 字节) == 实际 inner 长度
		length := int(dec[8])<<8 | int(dec[9])
		inner2 := dec[10:]
		if length != len(inner2) {
			t.Fatalf("variant %#x 信封长度错误: 字段=%d 实际inner=%d", variant, length, len(inner2))
		}
		if 10+length != len(dec) {
			t.Fatalf("variant %#x 总长不一致: got %d want %d", variant, 10+length, len(dec))
		}
		// 3) 真实坐标已被抹掉, 假坐标存在
		if bytes.Contains(dec, writeVarint(uint64(realLat))) {
			t.Fatalf("variant %#x 真实 lat 仍残留", variant)
		}
		if !bytes.Contains(dec, writeVarint(uint64(fakeLat))) {
			t.Fatalf("variant %#x 假 lat 缺失", variant)
		}
		if !bytes.Contains(dec, writeVarint(uint64(fakeLon))) {
			t.Fatalf("variant %#x 假 lon 缺失", variant)
		}
	}
}

// TestStripWrapEnvelope0x03 直接验证 stripEnvelope/wrapEnvelope 对 0x03 的往返:
// 不依赖完整 patchWloc, 单独确认 0x03 也能正确剥除/回装信封且长度一致。
func TestStripWrapEnvelope0x03(t *testing.T) {
	pb := []byte{0x12, 0x03, 0x08, 0x01, 0x10, 0x02} // 一段任意 protobuf
	variant := byte(0x03)
	env := append([]byte{0x00, 0x01, 0x00, 0x00, 0x00, variant, 0x00, 0x00}, byte(len(pb)>>8), byte(len(pb)&0xff))
	env = append(env, pb...)
	inner, prefix := stripEnvelope(env)
	if prefix == nil {
		t.Fatal("0x03 未被识别为信封")
	}
	if !bytes.Equal(inner, pb) {
		t.Fatalf("0x03 内层剥离错误: got %x want %x", inner, pb)
	}
	out := wrapEnvelope(prefix, inner)
	length := int(out[8])<<8 | int(out[9])
	if length != len(pb) {
		t.Fatalf("0x03 回装长度错误: %d != %d", length, len(pb))
	}
	if out[5] != variant {
		t.Fatalf("0x03 变体位丢失: %#x", out[5])
	}
}
