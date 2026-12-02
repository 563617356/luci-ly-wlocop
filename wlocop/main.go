// wlocop — OpenWrt 上的 Apple WLOC 网络定位改写服务
//
// 设计 (精准单域名劫持):
//   1. dnsmasq 把 gs-loc.apple.com / gs-loc-cn.apple.com 劫持到路由器 LAN IP;
//   2. 本服务在该 IP:443 上用路由器 CA 签发的叶子证书终结 TLS;
//   3. 收到手机请求后:
//        - /wloc-settings/save  → 拦截, 存目标坐标 (替代 $persistentStore)
//        - /clls/wloc           → 反向代理到真实 Apple, 改写响应里的坐标
//        - 其它路径             → 原样反向代理
//   4. 上游解析走独立的 upstream-dns, 绕过本机 dnsmasq 劫持, 避免自连。
//
// 仅依赖 Go 标准库, 便于交叉编译到路由器架构 (mips_24kc / arm / aarch64)。

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ===================== 坐标设置 =====================

// 默认值与上游 OpenHRTT/wloc 的 AppWLocLockParameters 保持一致
// (2026-10-06 起上游把水平精度从 39 收到 4、垂直精度从 1000 收到 10)。
const (
	defaultHorizontalAccuracy = 4
	defaultVerticalAccuracy   = 10
	defaultAltitude           = 480.0
)

type settings struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Accuracy  int     `json:"accuracy"` // 水平精度 (m)
	// 海拔 (m)，可为负，也可能就是 0（海平面）。所以用指针区分
	// 「旧文件没有这个字段」与「用户明确要 0」——用 == 0 判默认值
	// 会把海平面高度的合法设置悄悄改回 480。
	Altitude *float64 `json:"altitude,omitempty"`
	// 垂直精度 (m)。同样用指针区分「未设置」与「明确要 0」。
	VerticalAccuracy *int `json:"vertical_accuracy,omitempty"`

	Enabled bool `json:"enabled"` // clear 时为 false, 此时不改写 WLOC
}

// verticalAcc 返回实际使用的垂直精度。
func (st settings) verticalAcc() int {
	if st.VerticalAccuracy == nil {
		return defaultVerticalAccuracy
	}
	return *st.VerticalAccuracy
}

// horizontalAcc 返回实际使用的水平精度。
func (st settings) horizontalAcc() int {
	if st.Accuracy <= 0 {
		return defaultHorizontalAccuracy
	}
	return st.Accuracy
}

// altitudeOrDefault 返回实际使用的海拔。
func (st settings) altitudeOrDefault() float64 {
	if st.Altitude == nil {
		return defaultAltitude
	}
	return *st.Altitude
}

type store struct {
	mu   sync.RWMutex
	cur  settings
	path string
}

func newStore(path string) *store {
	s := &store{path: path, cur: settings{Accuracy: defaultHorizontalAccuracy, Enabled: false}}
	if b, err := os.ReadFile(path); err == nil {
		var s2 settings
		if json.Unmarshal(b, &s2) == nil {
			if s2.Accuracy <= 0 {
				s2.Accuracy = defaultHorizontalAccuracy
			}
			s.cur = s2
			log.Printf("[store] 已加载已保存坐标 lat=%v lon=%v hacc=%v alt=%v vacc=%v enabled=%v",
				s2.Latitude, s2.Longitude, s2.horizontalAcc(),
				s2.altitudeOrDefault(), s2.verticalAcc(), s2.Enabled)
		}
	}
	return s
}

func (s *store) get() settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

func (s *store) set(lat, lon float64, hacc int, alt float64, vacc int) {
	if hacc <= 0 {
		hacc = defaultHorizontalAccuracy
	}
	if vacc < 0 {
		vacc = defaultVerticalAccuracy
	}
	s.mu.Lock()
	v := vacc
	a := alt
	s.cur = settings{
		Latitude:         lat,
		Longitude:        lon,
		Accuracy:         hacc,
		Altitude:         &a,
		VerticalAccuracy: &v,
		Enabled:          true,
	}
	s.mu.Unlock()
	b, _ := json.Marshal(s.cur)
	_ = os.WriteFile(s.path, b, 0644)
	log.Printf("[store] 更新坐标 lat=%v lon=%v hacc=%v alt=%v vacc=%v",
		lat, lon, hacc, alt, vacc)
}

// clear 停用改写并删除持久化文件 (下次 newStore 默认不生效)
func (s *store) clear() {
	s.mu.Lock()
	s.cur = settings{Accuracy: defaultHorizontalAccuracy, Enabled: false}
	s.mu.Unlock()
	_ = os.Remove(s.path)
	log.Printf("[store] 已清除坐标")
}

// ===================== WLOC protobuf 改写 (从 wloc.js 还原) =====================

func readVarint(b []byte, pos int) (uint64, int, error) {
	var a uint64
	var r uint64 = 1
	var n int
	for pos < len(b) {
		i := uint64(b[pos])
		pos++
		// uint64 共 64 位 = 10 字节 varint（ceil(64/7)=10）。
		// 原来的 `if n < 56` 会把第 9、10 字节直接丢掉，于是
		// int64 负数的补码高位丢失——负海拔 -50 读回来变成
		// 72057594037927886（= 2^56-50）。上限只该防溢出，不该截断。
		if n < 64 {
			a += (i & 0x7f) * r
		}
		if i&0x80 == 0 {
			return a, pos, nil
		}
		r *= 128
		n += 7
		if n >= 70 {
			return 0, pos, fmt.Errorf("varint too long at %d", pos)
		}
	}
	return 0, pos, fmt.Errorf("truncated varint")
}

func writeVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			break
		}
	}
	return out
}

// ===================== WLOC protobuf 改写 =====================
//
// Apple WLOC 响应结构 (取自 OpenHRTT/wloc 的 BSSIDApp.pb.swift, 已验证 iOS 17):
//   AppleWLoc {                  // 顶层 message (proto name "AppleWLoc")
//     repeated WifiDevice wifi_devices = 2;
//   }
//   WifiDevice {
//     string bssid      = 1;
//     Location location = 2;     // 嵌套 message
//   }
//   Location {
//     int64 latitude           = 1;  // round(lat * 1e8)
//     int64 longitude          = 2;  // round(lon * 1e8)
//     int64 horizontal_accuracy = 3;
//     // 其余字段原样保留
//   }
// 响应外层还包了一个信封: 8 字节固定前缀 + 2 字节大端长度 + protobuf 裸数据
// (参考 OpenHRTT AppWLocMutator.responsePrefix)。

type pfield struct {
	no      int
	wt      int
	tag     []byte // varint tag (key) 字节
	content []byte // wt==2: varint(len)+data; 其余: 值字节
	raw     []byte // 完整字段字节 = tag + content (用于 round-trip 回写)
}

// parseFields 把一段 protobuf 字节解析为字段列表。
// 每个字段保留 raw (完整 wire 编码), 改写时原样回写, 保证 unknown 字段不丢。
func parseFields(b []byte) ([]pfield, error) {
	var fields []pfield
	pos := 0
	for pos < len(b) {
		start := pos
		key, np, err := readVarint(b, pos)
		if err != nil {
			return nil, err
		}
		pos = np
		no := int(key >> 3)
		wt := int(key & 7)
		if no == 0 {
			return nil, fmt.Errorf("invalid protobuf field 0 at %d", start)
		}
		var content []byte
		switch wt {
		case 0:
			v, np2, err := readVarint(b, pos)
			if err != nil {
				return nil, err
			}
			content = b[pos:np2]
			pos = np2
			_ = v
		case 1:
			if pos+8 > len(b) {
				return nil, fmt.Errorf("fixed64 越界 at %d", pos)
			}
			content = b[pos : pos+8]
			pos += 8
		case 2:
			ln, np2, err := readVarint(b, pos)
			if err != nil {
				return nil, err
			}
			if np2+int(ln) > len(b) {
				return nil, fmt.Errorf("field %d 长度 %d 超出缓冲区 at %d", no, ln, np2)
			}
			content = b[pos : np2+int(ln)]
			pos = np2 + int(ln)
		case 5:
			if pos+4 > len(b) {
				return nil, fmt.Errorf("fixed32 越界 at %d", pos)
			}
			content = b[pos : pos+4]
			pos += 4
		default:
			return nil, fmt.Errorf("unsupported wire type %d at %d", wt, start)
		}
		fields = append(fields, pfield{
			no:      no,
			wt:      wt,
			tag:     append([]byte{}, b[start:np]...),
			content: append([]byte{}, content...),
			raw:     append([]byte{}, b[start:pos]...),
		})
	}
	return fields, nil
}

// serializeFields 把字段列表拼回 protobuf 字节 (用 raw, 保证 round-trip 安全)。
func serializeFields(fields []pfield) []byte {
	var out []byte
	for _, f := range fields {
		out = append(out, f.raw...)
	}
	return out
}

// setVarintField 把 fields 中 no 号且 wt==0 的字段值改为 v (重编码 raw)。
func setVarintField(fields []pfield, no int, v uint64) []pfield {
	for i := range fields {
		if fields[i].no == no && fields[i].wt == 0 {
			fields[i].content = writeVarint(v)
			fields[i].raw = append(append([]byte{}, fields[i].tag...), fields[i].content...)
		}
	}
	return fields
}

// upsertVarintField 把 no 号 wt==0 字段设为 v；**字段不存在则追加**。
//
// 为什么必须有这个：setVarintField 只改已存在的字段，而 Apple 的
// /clls/wloc 响应里 altitude(5) 与 vertical_accuracy(6) 通常根本不存在
// —— 那正是设备没上报的东西。用 setVarintField 写它们等于什么都没做，
// 而且不报错，最难发现。
//
// 追加时按字段号升序插入。protobuf 不要求有序，但保持有序让
// 输出与上游 SwiftProtobuf 一致，便于逐字节比对调试。
func upsertVarintField(fields []pfield, no int, v uint64) []pfield {
	for i := range fields {
		if fields[i].no == no && fields[i].wt == 0 {
			fields[i].content = writeVarint(v)
			fields[i].raw = append(append([]byte{}, fields[i].tag...), fields[i].content...)
			return fields
		}
	}
	// 该号段不存在（同号不同 wire type 也要避开），构造新字段插入
	tag := writeVarint(uint64(no)<<3 | 0)
	content := writeVarint(v)
	nf := pfield{
		no:      no,
		wt:      0,
		tag:     tag,
		content: content,
		raw:     append(append([]byte{}, tag...), content...),
	}
	// 找第一个字段号大于 no 的位置
	pos := len(fields)
	for i := range fields {
		if fields[i].no > no {
			pos = i
			break
		}
	}
	out := make([]pfield, 0, len(fields)+1)
	out = append(out, fields[:pos]...)
	out = append(out, nf)
	out = append(out, fields[pos:]...)
	return out
}

// innerData 从 wt==2 字段的 content 中剥出内层 message 字节 (跳过长度前缀)。
func innerData(content []byte) ([]byte, error) {
	ln, dp, err := readVarint(content, 0)
	if err != nil {
		return nil, err
	}
	if dp+int(ln) > len(content) {
		return nil, fmt.Errorf("nested message length overflow")
	}
	return content[dp : dp+int(ln)], nil
}

// findProtobufStart 在 body 中定位 protobuf 消息起点, 用于跳过未知帧头。
// 策略: 先试常见帧头长度 (0/4/8/12), 再全扫描兜底; 返回第一个能完整解析的偏移,
// 若某偏移同时含定位相关字段 (AppleWLoc 的 field2=WifiDevice) 则立即采用。
func findProtobufStart(b []byte) int {
	best := -1
	for _, off := range []int{0, 4, 8, 12} {
		if off >= len(b) {
			continue
		}
		fields, err := parseFields(b[off:])
		if err != nil {
			continue
		}
		if hasWifiDevice(fields) {
			return off
		}
		if best == -1 {
			best = off
		}
	}
	for off := 0; off < len(b); off++ {
		fields, err := parseFields(b[off:])
		if err != nil {
			continue
		}
		if hasWifiDevice(fields) {
			return off
		}
		if best == -1 {
			best = off
		}
	}
	return best
}

// hasWifiDevice 判断字段列表是否含 AppleWLoc 的定位载体 (field2=WifiDevice, wire type 2)。
func hasWifiDevice(fields []pfield) bool {
	for _, f := range fields {
		if f.no == 2 && f.wt == 2 {
			return true
		}
	}
	return false
}

// stripEnvelope 去掉 Apple WLOC 响应的信封前缀, 返回 (内层数据, 被剥除的前缀)。
//
// 实测 0x01 / 0x03 两类信封结构完全相同, 仅前缀第 5 字节(索引 5)的变体位不同:
//   - 0x01 变体: 前缀 = 00 01 00 00 00 01 00 00
//   - 0x03 变体: 前缀 = 00 01 00 00 00 03 00 00
// 二者都是: 8 字节前缀 + 2 字节大端长度 → protobuf 裸数据从第 10 字节起。
// (曾误判 0x03 为 12 字节前缀 + 4 字节长度, 导致 0x03 响应被多剥 2 字节、
//  回写时长度字段写错偏移, iOS 拒收整段响应, 真实 AP 坐标泄漏。)
//
// 不匹配任何已知信封时, 自动定位 protobuf 起点 (跳过未知帧头), 保证不报错。
// prefix 为 nil 表示无信封 (裸 protobuf)。
func stripEnvelope(body []byte) ([]byte, []byte) {
	// 前 5 字节固定 00 01 00 00 00; 索引 6/7 固定 00 00; 索引 5 为变体位 (01/03 都接受)。
	if len(body) >= 10 &&
		bytes.Equal(body[:5], []byte{0x00, 0x01, 0x00, 0x00, 0x00}) &&
		body[6] == 0x00 && body[7] == 0x00 {
		length := int(body[8])<<8 | int(body[9])
		if 10+length <= len(body) {
			return body[10 : 10+length], body[:10]
		}
	}
	// 兜底: 自动定位 protobuf 起点, 跳过任何未知帧头
	if off := findProtobufStart(body); off > 0 {
		return body[off:], body[:off]
	}
	return body, nil
}

// wrapEnvelope 把改写后的 protobuf 拼回剥除时记录的前缀。
// prefix 为 nil 表示当初是裸 protobuf (无信封), 直接返回 pb。
//
// ⚠️ 关键修复: 改写可能让 inner (protobuf) 变长 (upsertVarintField 追加了
// 原本不存在的 altitude/vertical_accuracy 字段), 必须把信封里的长度字段回填为
// 实际 inner 长度, 否则 iOS 按旧长度截断/拒收整个响应, 改写形同虚设。
//
// 0x01 / 0x03 信封长度都是 offset 8 的 2 字节 (前缀固定 8 字节, 见 stripEnvelope);
// 仅变体位不同, 此处统一按 2 字节回填。
func wrapEnvelope(prefix, pb []byte) []byte {
	if prefix == nil {
		return pb
	}
	out := make([]byte, 0, len(prefix)+len(pb))
	out = append(out, prefix...)
	out = append(out, pb...)
	if len(out) >= 10 &&
		bytes.Equal(out[:5], []byte{0x00, 0x01, 0x00, 0x00, 0x00}) &&
		out[6] == 0x00 && out[7] == 0x00 {
		binary.BigEndian.PutUint16(out[8:10], uint16(len(pb)))
	}
	return out
}

// rewriteWLoc 改写 AppleWLoc 里所有 wifi_devices[].location 的定位参数。
// 返回 (改写后 protobuf, 是否改动, 错误)。
//
// Location 的字段号取自上游 OpenHRTT/wloc 的 BSSIDApp.pb.swift（权威定义）：
//
//	1 latitude             int64  round(deg * 1e8)
//	2 longitude            int64  round(deg * 1e8)
//	3 horizontal_accuracy  int64  米
//	4 unknown_value4       int64  上游固定写 3
//	5 altitude             int64  round(米)，注意**不乘缩放因子**
//	6 vertical_accuracy    int64  米
//
// 海拔是整数米、不乘 1e8——这是最容易搞错的地方（经纬度才乘）。
// 4 号位是 unknown_value4 而非 altitude，别按顺序猜字段号。

// findFieldMsg 在 fields 中找 no 号且 wt==2 的字段, 返回其内层 message 字节。
func findFieldMsg(fields []pfield, no int) ([]byte, bool) {
	for i := range fields {
		if fields[i].no == no && fields[i].wt == 2 {
			inner, err := innerData(fields[i].content)
			if err != nil {
				return nil, false
			}
			return inner, true
		}
	}
	return nil, false
}

// findVarint 在 fields 中找 no 号且 wt==0 的字段, 返回其 varint 值。
func findVarint(fields []pfield, no int) (uint64, bool) {
	for i := range fields {
		if fields[i].no == no && fields[i].wt == 0 {
			v, _, err := readVarint(fields[i].content, 0)
			if err != nil {
				return 0, false
			}
			return v, true
		}
	}
	return 0, false
}

// setFieldContent 把 no 号 wt==2 字段的内容替换为 newMsg (重算长度与 raw)。
func setFieldContent(fields []pfield, no int, newMsg []byte) []pfield {
	for i := range fields {
		if fields[i].no == no && fields[i].wt == 2 {
			fields[i].content = append(append([]byte{}, writeVarint(uint64(len(newMsg)))...), newMsg...)
			fields[i].raw = append(append([]byte{}, fields[i].tag...), fields[i].content...)
			return fields
		}
	}
	return fields
}

// rewriteLocationFields 改写单个 Location 的经纬度/精度/海拔 (度*1e8)。
func rewriteLocationFields(lf []pfield, lat, lon float64, hacc int, alt float64, vacc int) []pfield {
	lf = upsertVarintField(lf, 1, uint64(int64(math.Round(lat*1e8)))) // latitude
	lf = upsertVarintField(lf, 2, uint64(int64(math.Round(lon*1e8)))) // longitude
	lf = upsertVarintField(lf, 3, uint64(hacc))                        // horizontal_accuracy
	lf = upsertVarintField(lf, 6, uint64(vacc))                        // vertical_accuracy
	lf = upsertVarintField(lf, 5, uint64(int64(math.Round(alt))))      // altitude
	return lf
}

// rewriteWLoc 把 WLOC 响应里所有 AP 的真实坐标整体平移到假坐标。
//
// Apple 的 /clls/wloc 响应里携带两类"定位容器", 二者都含真实经纬度, iOS 都会
// 用来做三角定位, 必须统统改写, 否则真实位置泄漏:
//   - field 2  = WifiDevice, 内部 field 2 = Location
//   - field 22 = AP 记录,    内部 field 5 = Location (Apple 返回的真实 AP 坐标!)
//
// 旧版只处理 field 2, 漏掉 field 22 => 大量真实 AP 坐标静默透传, 设备算出真实位置。
//
// 平移策略: 先算响应内所有 Location 的真实质心, 再把每个 Location 平移
// (fake + (real - center)), 保留 AP 之间的相对几何, 避免几百个坐标全重合被 iOS 拒算。
func rewriteWLoc(pb []byte, lat, lon float64, hacc int, alt float64, vacc int) ([]byte, bool, error) {
	fields, err := parseFields(pb)
	if err != nil {
		return nil, false, err
	}
	type locRef struct {
		containerIdx int
		locFieldNo   int
	}
	var locs []locRef
	for i := range fields {
		if fields[i].wt != 2 {
			continue
		}
		switch fields[i].no {
		case 2:
			locs = append(locs, locRef{i, 2})
		case 22:
			locs = append(locs, locRef{i, 5})
		}
	}
	if len(locs) == 0 {
		return pb, false, nil
	}
	// 第一遍: 计算真实坐标质心 (平移基准)。
	var sumLat, sumLon float64
	var n int
	for _, lr := range locs {
		inner, err := innerData(fields[lr.containerIdx].content)
		if err != nil {
			return nil, false, err
		}
		cf, err := parseFields(inner)
		if err != nil {
			return nil, false, err
		}
		locMsg, ok := findFieldMsg(cf, lr.locFieldNo)
		if !ok {
			continue
		}
		lf, err := parseFields(locMsg)
		if err != nil {
			return nil, false, err
		}
		vLat, ok1 := findVarint(lf, 1)
		vLon, ok2 := findVarint(lf, 2)
		if !ok1 || !ok2 {
			continue
		}
		sumLat += float64(int64(vLat)) / 1e8
		sumLon += float64(int64(vLon)) / 1e8
		n++
	}
	if n == 0 {
		return pb, false, nil
	}
	centerLat := sumLat / float64(n)
	centerLon := sumLon / float64(n)
	// 第二遍: 平移改写每个 Location。
	changed := false
	for _, lr := range locs {
		inner, err := innerData(fields[lr.containerIdx].content)
		if err != nil {
			return nil, false, err
		}
		cf, err := parseFields(inner)
		if err != nil {
			return nil, false, err
		}
		locMsg, ok := findFieldMsg(cf, lr.locFieldNo)
		if !ok {
			continue
		}
		lf, err := parseFields(locMsg)
		if err != nil {
			return nil, false, err
		}
		vLat, ok1 := findVarint(lf, 1)
		vLon, ok2 := findVarint(lf, 2)
		if !ok1 || !ok2 {
			continue
		}
		realLat := float64(int64(vLat)) / 1e8
		realLon := float64(int64(vLon)) / 1e8
		newLat := lat + (realLat - centerLat)
		newLon := lon + (realLon - centerLon)
		lf = rewriteLocationFields(lf, newLat, newLon, hacc, alt, vacc)
		newLoc := serializeFields(lf)
		cf = setFieldContent(cf, lr.locFieldNo, newLoc)
		newContainer := serializeFields(cf)
		fields[lr.containerIdx].content = append(append([]byte{}, writeVarint(uint64(len(newContainer)))...), newContainer...)
		fields[lr.containerIdx].raw = append(append([]byte{}, fields[lr.containerIdx].tag...), fields[lr.containerIdx].content...)
		changed = true
	}
	if !changed {
		return pb, false, nil
	}
	return serializeFields(fields), true, nil
}

// patchWloc 改写 WLOC 响应坐标。
// Apple 的 /clls/wloc 响应是 gzip 压缩的 (Content-Encoding: gzip), 且可能带信封,
// 内部自动 gunzip → 剥/包信封 → 改写嵌套坐标 → 重新 gzip。
func patchWloc(body []byte, lat, lon float64, hacc int, alt float64, vacc int) ([]byte, bool, error) {
	wasGzip := false
	data := body
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		wasGzip = true
		gz, err := gunzipData(body)
		if err != nil {
			return nil, false, fmt.Errorf("gunzip: %w", err)
		}
		data = gz
	}

	inner, prefix := stripEnvelope(data)
	pb, changed, err := rewriteWLoc(inner, lat, lon, hacc, alt, vacc)
	if err != nil {
		return nil, false, err
	}
	if !changed {
		return body, false, nil
	}
	out := wrapEnvelope(prefix, pb)
	if wasGzip {
		gz, err := gzipData(out)
		if err != nil {
			return nil, false, fmt.Errorf("gzip: %w", err)
		}
		out = gz
	}
	return out, true, nil
}

// gunzipData 解压 gzip 流。
func gunzipData(b []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// gzipData 压缩为 gzip 流 (默认压缩级别, 含 zlib 头)。
func gzipData(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// dumpWlocResp 把 /clls/wloc 响应（解压后）以 hex 落盘到 /tmp/wloc_dump.log,
// 便于离线分析真实 protobuf / 信封结构 (含偶发的"透传未改写"类型)。
// 仅本地临时诊断用, 不进版本库, 分析完可删除。
var wlocDumpMu sync.Mutex

// dumpWlocResp 把 /clls/wloc 响应 (解压后) 以 hex 落盘到 /tmp/wloc_dump.log,
// 便于离线分析真实 protobuf / 信封结构。
//
// ⚠️ 默认关闭: 每个响应都会追加写盘, 路由器 /tmp 多为受限 tmpfs, 长期运行会撑爆。
// 仅在需要时临时开启: 启动 wlocop 前设 WLOC_DUMP=1 (如 /etc/rc.local 或 procd 环境变量)。
// 调试完务必关闭, 并 `rm -f /tmp/wloc_dump.log` 释放空间。
func dumpWlocResp(tag string, raw []byte) {
	if os.Getenv("WLOC_DUMP") != "1" {
		return
	} // 默认关闭, 避免 /tmp 被持续写满
	gz := len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b
	diag := raw
	if gz {
		if d, err := gunzipData(raw); err == nil {
			diag = d
		}
	}
	wlocDumpMu.Lock()
	defer wlocDumpMu.Unlock()
	f, err := os.OpenFile("/tmp/wloc_dump.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("15:04:05")
	fmt.Fprintf(f, "[%s] %s gzip=%v len=%d\n%s\n", ts, tag, gz, len(diag), hex.EncodeToString(diag))
}

// ===================== 上游 (真实 Apple) 客户端 =====================

// makeUpstreamClient 用独立 upstream-dns 解析 gs-loc.apple.com, 绕过本机劫持。
func makeUpstreamClient(upstreamDNS string) *http.Client {
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "udp", upstreamDNS)
		},
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := resolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("解析 %s 失败: %w", host, err)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSClientConfig: &tls.Config{ServerName: "gs-loc.apple.com"},
	}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

var upstreamHost = "gs-loc.apple.com"

// ===================== 主处理逻辑 =====================

func main() {
	// 子命令分发 (genca 由 init.d 首次启动调用; get/set/clear 由 LuCI / CLI 调用, 单一真相源 = settings.json)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "genca":
			os.Args = os.Args[1:]
			runGenCA()
			return
		case "get":
			runGetCli()
			return
		case "set":
			runSetCli()
			return
		case "clear":
			runClearCli()
			return
		case "elevation":
			runElevationCli()
			return
		case "gpx":
			runGPXCli()
			return
		}
	}

	listen := flag.String("listen", ":443", "手机连接的监听地址 (被 dnsmasq 劫持到此处)")
	certPath := flag.String("cert", "/etc/wlocop/gs-loc.apple.com.crt", "叶子证书 (CA 签发, SAN 含 gs-loc.apple.com / gs-loc-cn.apple.com)")
	keyPath := flag.String("key", "/etc/wlocop/gs-loc.apple.com.key", "叶子证书私钥")
	upstreamDNS := flag.String("upstream-dns", "1.1.1.1:53", "解析真实 Apple 用的上游 DNS, 绕过本机劫持")
	settingsPath := flag.String("settings", "/etc/wlocop/settings.json", "坐标持久化文件路径")
	routePath := flag.String("route", "/etc/wlocop/route.json", "GPX 轨迹持久化文件路径")
	adminListen := flag.String("admin-listen", "127.0.0.1:8080", "管理 API 监听地址")
	adminToken := flag.String("admin-token", "", "管理 API 访问令牌 (建议设置)")
	flag.Parse()

	st := newStore(*settingsPath)
	routes := newRouteStore(*routePath)
	up := makeUpstreamClient(*upstreamDNS)

	// 管理 API (LuCI / 选点页状态查询), 独立监听
	go startAdminAPI(*adminListen, *adminToken, st)

	cert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		log.Fatalf("加载叶子证书失败: %v", err)
	}

	// ClientHello 诊断: iOS 的系统守护进程(locationd)不信证书时, net/http 只会笼统打
	// "TLS handshake error ... EOF", 看不出是 SNI 不符 / 版本不符 / 还是证书被拒。
	//
	// 注意: 这里必须用 GetCertificate 而不是 GetConfigForClient —— 一旦设置了
	// GetConfigForClient, Go 的 net/http 会认为 TLS 配置由用户托管, 从而【不再自动启用 HTTP/2】,
	// 于是 ALPN 只会协商出 http/1.1。而真实的 gs-loc 是支持 h2 的, 少了 h2 会让 iOS 侧的行为
	// 与线上不一致, 正是这类隐蔽差异会让 locationd 直接断链。GetCertificate 既能拿到
	// ClientHello 做诊断, 又能保留 Go 的自动 h2 配置。
	tlsCfg := &tls.Config{
		GetCertificate: func(chi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			log.Printf("[tls] ClientHello from=%s SNI=%q versions=%v alpn=%v sigschemes=%d ciphers=%d",
				chi.Conn.RemoteAddr(), chi.ServerName, chi.SupportedVersions,
				chi.SupportedProtos, len(chi.SignatureSchemes), len(chi.CipherSuites))
			return &cert, nil
		},
	}

	mux := newHandler(st, up, routes)

	// 请求级诊断: 只要能看到 [req] 就说明 TLS 握手【成功】了; 只有 [tls] 没有 [req] 说明被拒。
	// 用 UA 区分访问来源 (Safari vs locationd 这类系统守护进程)。
	var handler http.Handler = logRequests(mux)

	srv := &http.Server{
		Addr:      *listen,
		Handler:   handler,
		TLSConfig: tlsCfg,
	}
	log.Printf("[wlocop] 监听 %s, 上游 DNS=%s", *listen, *upstreamDNS)
	log.Fatal(srv.ListenAndServeTLS("", ""))
}

// logRequests 中间件: 每收到一个 HTTP 请求都打日志。
// 这是判断握手成败的判据 —— 有 [req] = 握手成功; 只有 [tls] 没有 [req] = 客户端验完证书就断。
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ver, cipher := "", ""
		if r.TLS != nil {
			ver = tlsVerName(r.TLS.Version)
			cipher = tls.CipherSuiteName(r.TLS.CipherSuite)
		}
		ua := r.Header.Get("User-Agent")
		if len(ua) > 60 {
			ua = ua[:60]
		}
		log.Printf("[req] from=%s host=%s %s %s proto=%s len=%d tls=%s/%s ua=%q",
			r.RemoteAddr, r.Host, r.Method, r.URL.RequestURI(), r.Proto,
			r.ContentLength, ver, cipher, ua)
		next.ServeHTTP(w, r)
	})
}

func tlsVerName(v uint16) string {
	switch v {
	case tls.VersionTLS10:
		return "TLS1.0"
	case tls.VersionTLS11:
		return "TLS1.1"
	case tls.VersionTLS12:
		return "TLS1.2"
	case tls.VersionTLS13:
		return "TLS1.3"
	}
	return fmt.Sprintf("0x%04x", v)
}

// newHandler 构建 HTTP 处理器:
//   - /wloc-ui/       选点页 (同源托管, 复用原 wloc 前端, fetch /wloc-settings/save)
//   - /wloc-settings/save  写入/查询/清除目标坐标 (兼容原前端 JSON 协议)
//   - /wloc-settings/elevation  查询 WGS-84 坐标的真实地形海拔 (best-effort)
//   - /wloc-settings/gpx/*      GPX 导入 / 轨迹状态 / 播放控制
//   - /clls/wloc     反向代理真实 Apple 并改写 WLOC 响应坐标
//   - 其它路径        原样反向代理
//
// routes 用可变参数是为了兼容既有测试；实际运行始终传入一个 routeStore。
func newHandler(st *store, up *http.Client, routeStores ...*routeStore) http.Handler {
	var routes *routeStore
	if len(routeStores) > 0 {
		routes = routeStores[0]
	}
	mux := http.NewServeMux()

	// 选点页 (同源, 避免 CORS)
	mux.HandleFunc("/wloc-ui", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/wloc-ui/", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/wloc-ui/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(selectPageHTML))
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// 1) 选点页写入坐标 / 查询海拔: 拦截, 不转发
		if strings.HasSuffix(r.URL.Path, "/wloc-settings/save") {
			handleSave(w, r, st)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/wloc-settings/elevation") {
			handleElevation(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/wloc-settings/gpx/import") {
			handleGPXImport(w, r, routes)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/wloc-settings/gpx/status") {
			handleGPXStatus(w, r, routes)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/wloc-settings/gpx/control") {
			handleGPXControl(w, r, routes)
			return
		}

		// 2) 反向代理到真实 Apple
		target := &url.URL{Scheme: "https", Host: upstreamHost, Path: r.URL.Path, RawQuery: r.URL.RawQuery}
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		copyHeaders(outReq.Header, r.Header)
		resp, err := up.Do(outReq)
		if err != nil {
			log.Printf("[proxy] 上游错误 %s: %v", r.URL.Path, err)
			http.Error(w, err.Error(), 502)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}

		// 3) WLOC 响应改写 (仅当已启用)
		if strings.Contains(r.URL.Path, "/clls/wloc") {
			s := st.get()
			if s.Enabled {
				// 轨迹播放中：用当前时刻的插值坐标覆盖静态坐标。这是按需查询模式的关键——
				// 不需要定时器推送，每次 iOS 查询都按真实经过时间取轨迹上的新位置。
				lat, lon, alt, tracing := resolveWlocCoord(s, routes, time.Now())
				dumpWlocResp("orig", body)
				patched, changed, err := patchWloc(body, lat, lon,
					s.horizontalAcc(), alt, s.verticalAcc())
				if err != nil {
					log.Printf("[patch] 改写失败: %v", err)
					// 诊断: 打印响应前若干字节 hex, 确认真实信封/格式
					// body 是 gzip, 解压后再看才有意义
					diag := body
					if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
						if gz, gerr := gunzipData(body); gerr == nil {
							diag = gz
						}
					}
					n := len(diag)
					if n > 48 {
						n = 48
					}
					log.Printf("[patch] body[%d]=%s", len(diag), hex.EncodeToString(diag[:n]))
				} else if changed {
					if tracing {
						log.Printf("[route] 轨迹注入 -> lat=%v lon=%v alt=%v (静态坐标 lat=%v lon=%v)",
							lat, lon, alt, s.Latitude, s.Longitude)
					}
					log.Printf("[patch] 已改写 WLOC 定位 -> lat=%v lon=%v hacc=%d alt=%v vacc=%d",
						lat, lon, s.horizontalAcc(), alt, s.verticalAcc())
					dumpWlocResp("patched", patched)
					body = patched
				} else {
					// 透传未改写: 解析成功但未命中可写字段。这类是真实定位泄漏点。
					// dump 解压后响应, 确认其 protobuf/信封结构为何没被 rewriteWLoc 命中。
					diag := body
					if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
						if gz, gerr := gunzipData(body); gerr == nil {
							diag = gz
						}
					}
					n := len(diag)
					if n > 512 {
						n = 512
					}
					log.Printf("[patch] 透传未改写 gzip=%v len=%d first=%s",
						body[0] == 0x1f && body[1] == 0x8b, len(diag), hex.EncodeToString(diag[:n]))
				}
			}
		}

		// 4) 回写 (去掉 Content-Length, 由 Go 重算)
		copyHeaders(w.Header(), resp.Header)
		w.Header().Del("Content-Length")
		w.Header().Del("Transfer-Encoding")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	})
	return mux
}

// handleSave 处理 /wloc-settings/save 的 save/query/clear 三种动作 (兼容原 wloc 前端 JSON 协议)
func handleSave(w http.ResponseWriter, r *http.Request, st *store) {
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	switch q.Get("action") {
	case "query":
		s := st.get()
		if s.Enabled {
			writeJSON(w, map[string]any{
				"success":           true,
				"latitude":          s.Latitude,
				"longitude":         s.Longitude,
				"accuracy":          s.horizontalAcc(),
				"altitude":          s.altitudeOrDefault(),
				"vertical_accuracy": s.verticalAcc(),
			})
		} else {
			writeJSON(w, map[string]any{"success": false})
		}
	case "clear":
		st.clear()
		writeJSON(w, map[string]any{"success": true})
	default: // save
		datum, err := ParseDatum(q.Get("datum"))
		if err != nil {
			writeJSON(w, map[string]any{"success": false, "error": err.Error()})
			return
		}
		lat := parseFloat(q.Get("lat"))
		lon := parseFloat(q.Get("lon"))
		hacc := parseInt(q.Get("accuracy"))
		if hacc == nil {
			hacc = parseInt(q.Get("acc")) // 原前端用 acc 作精度别名
		}
		alt := parseFloat(q.Get("altitude"))
		vacc := parseInt(q.Get("vertical_accuracy"))
		if vacc == nil {
			vacc = parseInt(q.Get("vacc")) // 短别名
		}
		if lat == nil || lon == nil {
			writeJSON(w, map[string]any{"success": false, "error": "missing lat/lon"})
			return
		}
		// WLOC 响应中的经纬度按 WGS-84 解释，落盘前统一归一化。
		wLat, wLon, err := ToWGS84(*lat, *lon, datum)
		if err != nil {
			writeJSON(w, map[string]any{"success": false, "error": err.Error()})
			return
		}
		if hacc == nil {
			hacc = intPtr(defaultHorizontalAccuracy)
		}
		if alt == nil {
			alt = float64Ptr(defaultAltitude)
		}
		// 负海拔合法（低于海平面），只拒 NaN/Inf —— parseFloat 已经滤掉了。
		if *alt > 1e7 || *alt < -1e7 {
			writeJSON(w, map[string]any{"success": false,
				"error": "altitude out of range (-10000000..10000000)"})
			return
		}
		if vacc == nil {
			vacc = intPtr(defaultVerticalAccuracy)
		}
		if *vacc < 0 || *vacc > 100000 {
			writeJSON(w, map[string]any{"success": false,
				"error": "vertical_accuracy out of range (0..100000)"})
			return
		}
		if *hacc < 0 || *hacc > 100000 {
			writeJSON(w, map[string]any{"success": false,
				"error": "accuracy out of range (0..100000)"})
			return
		}
		st.set(wLat, wLon, *hacc, *alt, *vacc)
		writeJSON(w, map[string]any{"success": true})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.WriteHeader(200)
	_ = json.NewEncoder(w).Encode(v)
}

// startAdminAPI 管理 API (LuCI / 选点页状态查询), 由 main 以 goroutine 运行
func startAdminAPI(adminListen, adminToken string, st *store) {
	admin := http.NewServeMux()
	admin.HandleFunc("/admin/set", func(w http.ResponseWriter, r *http.Request) {
		if !checkToken(r, adminToken) {
			http.Error(w, "forbidden", 403)
			return
		}
		q := r.URL.Query()
		lat := parseFloat(q.Get("lat"))
		lon := parseFloat(q.Get("lon"))
		hacc := parseInt(q.Get("accuracy"))
		if hacc == nil {
			hacc = parseInt(q.Get("acc"))
		}
		alt := parseFloat(q.Get("altitude"))
		vacc := parseInt(q.Get("vertical_accuracy"))
		if vacc == nil {
			vacc = parseInt(q.Get("vacc"))
		}
		if lat == nil || lon == nil {
			http.Error(w, "missing lat/lon", 400)
			return
		}
		if hacc == nil {
			hacc = intPtr(defaultHorizontalAccuracy)
		}
		if alt == nil {
			alt = float64Ptr(defaultAltitude)
		}
		if *alt > 1e7 || *alt < -1e7 {
			http.Error(w, "altitude out of range", 400)
			return
		}
		if vacc == nil {
			vacc = intPtr(defaultVerticalAccuracy)
		}
		if *vacc < 0 || *vacc > 100000 {
			http.Error(w, "vertical_accuracy out of range", 400)
			return
		}
		st.set(*lat, *lon, *hacc, *alt, *vacc)
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	})
	admin.HandleFunc("/admin/status", func(w http.ResponseWriter, r *http.Request) {
		if !checkToken(r, adminToken) {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st.get())
	})
	log.Printf("[admin] 管理 API 监听 %s", adminListen)
	if err := http.ListenAndServe(adminListen, admin); err != nil {
		log.Printf("[admin] 退出: %v", err)
	}
}

// ===================== CLI 子命令: 坐标读写 (供 LuCI / 脚本调用) =====================
// 单一真相源 = settings.json, 与选点页 /wloc-settings/save 共用同一文件。

func runGetCli() {
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	path := fs.String("settings", "/etc/wlocop/settings.json", "坐标文件路径")
	_ = fs.Parse(os.Args[2:])
	s := newStore(*path)
	b, _ := json.MarshalIndent(s.get(), "", "  ")
	fmt.Println(string(b))
}

func runSetCli() {
	fs := flag.NewFlagSet("set", flag.ExitOnError)
	lat := fs.Float64("lat", 0, "纬度")
	lon := fs.Float64("lon", 0, "经度")
	hacc := fs.Int("acc", defaultHorizontalAccuracy, "水平精度(米)")
	alt := fs.Float64("altitude", defaultAltitude, "海拔(米，可为负)")
	vacc := fs.Int("vacc", defaultVerticalAccuracy, "垂直精度(米)")
	datumStr := fs.String("datum", "wgs84", "输入坐标系: wgs84 / gcj02 / auto")
	path := fs.String("settings", "/etc/wlocop/settings.json", "坐标文件路径")
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("解析参数失败: %v", err)
	}
	datum, err := ParseDatum(*datumStr)
	if err != nil {
		log.Fatalf("坐标系参数错误: %v", err)
	}
	wLat, wLon, err := ToWGS84(*lat, *lon, datum)
	if err != nil {
		log.Fatalf("坐标转换失败: %v", err)
	}
	if *alt > 1e7 || *alt < -1e7 {
		log.Fatalf("海拔超出范围 (-10000000..10000000): %v", *alt)
	}
	if *vacc < 0 || *vacc > 100000 {
		log.Fatalf("垂直精度超出范围 (0..100000): %v", *vacc)
	}
	if *hacc < 0 || *hacc > 100000 {
		log.Fatalf("水平精度超出范围 (0..100000): %v", *hacc)
	}
	s := newStore(*path)
	s.set(wLat, wLon, *hacc, *alt, *vacc)
	fmt.Printf("ok lat=%v lon=%v hacc=%v alt=%v vacc=%v (input datum=%s, stored as wgs84)\n",
		wLat, wLon, *hacc, *alt, *vacc, datum)
}

func runClearCli() {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	path := fs.String("settings", "/etc/wlocop/settings.json", "坐标文件路径")
	_ = fs.Parse(os.Args[2:])
	s := newStore(*path)
	s.clear()
	fmt.Println("cleared")
}

// ===================== 自签 CA / 叶子证书生成 (供 init.d 首次启动调用) =====================

func runGenCA() {
	fs := flag.NewFlagSet("genca", flag.ExitOnError)
	outDir := fs.String("out", "/etc/wlocop", "证书输出目录 (默认 /etc/wlocop)")
	wwwDir := fs.String("www", "/www", "mobileconfig 安装档输出目录 (iOS 一键装 CA)")
	leafCN := fs.String("cn", "gs-loc.apple.com", "叶子证书 Common Name")
	domains := fs.String("domains", "gs-loc.apple.com,gs-loc-cn.apple.com", "叶子证书 SAN 域名 (逗号分隔)")
	serverIP := fs.String("server", "192.168.5.2", "路由器 LAN IP, 作为 IKEv2 VPN 服务端地址")
	localIP := fs.String("local-ip", "", "当前路由器 LAN IP, 仅用于识别是否需要迁移旧的'两台都要上传'界面")
	reuse := fs.Bool("reuse", false, "复用磁盘上已有的 CA/叶子证书, 仅重新生成 mobileconfig (幂等重装 Profile, 不推翻已信任的 CA)")
	leafOnly := fs.Bool("leaf-only", false, "强制只重签叶子证书(沿用磁盘上已有的 CA)。用于修叶子证书本身的问题(如有效期超过 825 天), iPhone 上已信任的描述文件无需重装")
	newCA := fs.Bool("new-ca", false, "强制重新签发 CA。换 CA 会让 iPhone 上已信任的旧根失效、必须重装描述文件, 默认有可用 CA 就复用")
	caYears := fs.Int("ca-years", 10, "CA 证书有效期(年)")
	leafYears := fs.Int("leaf-years", 5, "叶子证书有效期(年)")
	caDays := fs.Int("ca-days", 0, "CA 证书有效期(天), 非 0 时优先于 -ca-years")
	leafDays := fs.Int("leaf-days", 800, "叶子证书有效期(天), 优先于 -leaf-years。默认 800 天 <= iOS 硬性上限 825 天")
	// 注意这里必须剥掉子命令名 "genca" 本身: Go 的 flag 包一旦遇到非 flag 参数就会
	// 【停止解析】并把其余参数当操作数丢弃。若直接 Parse(os.Args[1:]), 生产环境里
	// "genca" 是第一个参数, 后面所有 flag 会被静默忽略、全部走默认值; 而单元测试通常
	// 不传子命令名, 反而能通过 —— 这类 bug 只会在线上爆发, 务必在这里剥离。
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "genca" {
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		log.Fatalf("解析参数失败: %v", err)
	}
	if err := os.MkdirAll(*outDir, 0755); err != nil {
		log.Fatalf("创建目录失败: %v", err)
	}

	sans := strings.Split(*domains, ",")
	for i := range sans {
		sans[i] = strings.TrimSpace(sans[i])
	}

	caCrtPath := *outDir + "/ca.crt"
	caKeyPath := *outDir + "/ca.key"
	leafCrtPath := *outDir + "/gs-loc.apple.com.crt"
	leafKeyPath := *outDir + "/gs-loc.apple.com.key"

	var (
		caDER, leafDER []byte
		caKey, leafKey *rsa.PrivateKey
		caCert         *x509.Certificate
		err            error
	)

	// 有效期后缀: 天数优先, 未指定时回落到年
	caNotAfter := time.Now().AddDate(*caYears, 0, 0)
	if *caDays > 0 {
		caNotAfter = time.Now().AddDate(0, 0, *caDays)
	}
	leafNotAfter := time.Now().AddDate(*leafYears, 0, 0)
	if *leafDays > 0 {
		leafNotAfter = time.Now().AddDate(0, 0, *leafDays)
	}

	// 默认策略 = 智能复用: 磁盘上有能用且合规的证书就直接用, 只在明确违反 iOS 规则
	// 时才重签。换 CA 代价最大(iPhone 上的旧根失效 → 必须重装描述文件), 所以 CA
	// 默认永不重建, 除非磁盘上没有或用户显式 -new-ca。
	leafIPs := []net.IP{}
	if ip := net.ParseIP(*serverIP); ip != nil {
		leafIPs = append(leafIPs, ip)
	}

	needLeaf := true
	caLoaded := false

	if !*newCA {
		if cD, cC, cK, e1 := loadExistingCertKey(caCrtPath, caKeyPath); e1 == nil {
			caDER, caCert, caKey = cD, cC, cK
			caLoaded = true
		} else if *leafOnly {
			log.Fatalf("[genca] -leaf-only 依赖已存在的 CA, 加载失败: %v", e1)
		} else {
			// 不能静默吞掉: 换成新 CA 意味着 iPhone 上的旧根失效、必须重装描述文件,
			// 这么重的后果必须能在日志里追到原因。
			log.Printf("[genca] 无法复用现有 CA, 将签发新 CA (iPhone 需重装描述文件), 原因: %v", e1)
		}
	}

	if caLoaded && !*leafOnly {
		if lD, lC, lK, e2 := loadExistingCertKey(leafCrtPath, leafKeyPath); e2 == nil {
			// -reuse: 用户明确要求原样复用, 跳过合规检查
			var verr error
			if !*reuse {
				verr = checkLeafCompliance(lC, sans, leafIPs)
			}
			if verr != nil {
				log.Printf("[genca] 现有叶子证书违反 iOS 规则, 将自动重签: %v", verr)
			} else {
				leafDER, leafKey = lD, lK
				needLeaf = false
				log.Printf("[genca] 复用现有 CA/叶子证书, 无需重装描述文件 (有效期至 %s)",
					lC.NotAfter.Format("2006-01-02"))
			}
		} else {
			log.Printf("[genca] 叶子证书不可用, 将重新签发: %v", e2)
		}
	}

	if !caLoaded {
		// --- 1) 生成 CA ---
		caDER, caCert, caKey, err = newCAKeyPair(caNotAfter)
		if err != nil {
			log.Fatalf("签发 CA 失败: %v", err)
		}
		writePEM(caCrtPath, "CERTIFICATE", caDER)
		writePEM(caKeyPath, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(caKey))
		_ = os.Chmod(caKeyPath, 0600)
		log.Printf("[genca] 已签发 CA: %s (有效期至 %s)", caCrtPath, caNotAfter.Format("2006-01-02"))
	}

	if needLeaf {
		// --- 2) 生成叶子证书 (CA 签发, 含 SAN) ---
		if days := int(leafNotAfter.Sub(time.Now().Add(-time.Hour)).Hours() / 24); days > iOSMaxLeafDays {
			log.Fatalf("[genca] 叶子有效期 %d 天超过 iOS 硬性上限 %d 天, 请调小 -leaf-days", days, iOSMaxLeafDays)
		}
		leafDER, leafKey, err = newLeafCert(caCert, caKey, *leafCN, sans, leafIPs, leafNotAfter)
		if err != nil {
			log.Fatalf("签发叶子证书失败: %v", err)
		}

		// --- 3) 写盘 ---
		writePEM(leafCrtPath, "CERTIFICATE", leafDER)
		writePEM(leafKeyPath, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(leafKey))
		_ = os.Chmod(leafKeyPath, 0600)
		log.Printf("[genca] 已签发叶子证书: %s SAN=%v 有效期至 %s",
			leafCrtPath, sans, leafNotAfter.Format("2006-01-02"))
		if caLoaded {
			log.Printf("[genca] 沿用已信任的 CA, 仅重签叶子 —— iPhone 端描述文件无需重装")
		}
	}

	// --- 3.5) 自动迁移: LAN IP 换网段后清掉旧描述文件 ---
	// 初始 License 条款等 payload 内容无关紧要, 关键是 ServerCertificateIssuer 里写死的 LAN IP。
	// 换网段后若不清理, 用户会下到「看起来一样、旧症状照旧」的残留文件, 陷入循环。
	// 用服务器 CA 指纹做旁观。
	if *localIP != "" {
		migrateDir := filepath.Join(*wwwDir, "wlocop")
		migratePort := "80"
		if p := os.Getenv("WLOCOP_MIGRATE_PORT"); p != "" {
			migratePort = p
		}
		fp := caFingerprint(caDER)
		if err := migrateStaleMobileconfig(migrateDir, migratePort, fp); err != nil {
			log.Printf("[genca] 迁移旧描述文件失败(不影响本次安装): %v", err)
		}
	}

	// --- 4) 生成 iOS 一键安装 mobileconfig (内嵌 CA) ---
	if err := writeMobileConfig(*wwwDir, caDER, *serverIP); err != nil {
		log.Printf("[genca] 生成 mobileconfig 失败(可忽略, 手动装 CA 亦可): %v", err)
	} else {
		log.Printf("[genca] 已生成 iOS 安装档: %s/wlocop-ca.mobileconfig", *wwwDir)
	}
}

// newCAKeyPair 签发根 CA。
// 字段对齐 iOS 的硬性信任规则:
//   - requires RCT (roots are not affected by the 398/825 policy) —— 所以 CA 长期有效是允许的
//     (参考实现 OpenHRTT/wloc 的 generate_apple_wloc_p12.sh 里 Root CA 也是 -days 3650);
//   - 但 leaf 必须 <= 825 天 (见 newLeafCert)。
// basicConstraints / keyUsage / SKI+AKI 必须与标准 CA 一致, 否则 iOS 会拒绝建链。
func newCAKeyPair(notAfter time.Time) ([]byte, *x509.Certificate, *rsa.PrivateKey, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, nil, err
	}
	ski, err := computeSKI(&k.PublicKey)
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "wlocop Root CA", Organization: []string{"wlocop"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		// 对齐参考实现: keyUsage = critical, digitalSignature, keyCertSign, cRLSign
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		SubjectKeyId:          ski,
		AuthorityKeyId:        ski,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		return nil, nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	return der, cert, k, nil
}

// iOS 硬性规则: TLS server certificate 的有效期必须 <= 825 天。
// 超期不会报 alert, 而是收到证书后立刻断链 —— 服务端只能看到 "EOF", 极难排查。
const iOSMaxLeafDays = 825

// newLeafCert 用 CA 签一张服务端叶子证书。
// 关键约束:
//   - NotAfter-NotBefore <= 825 天 (iOS 硬性限制, 超了连alert都没有直接断链)
//   - basicConstraints = critical, CA:false (参考实现显式声明, 缺失会被部分策略拒绝)
//   - extendedKeyUsage = serverAuth
//   - RSA >= 2048 位 + SHA256 签名
func newLeafCert(caCert *x509.Certificate, caKey *rsa.PrivateKey, cn string, sans []string, ips []net.IP, notAfter time.Time) ([]byte, *rsa.PrivateKey, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}
	ski, err := computeSKI(&k.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().Unix()),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"wlocop"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     sans,
		// iOS IKEv2 会校验证书 SAN 是否与 VPN RemoteAddress 匹配;
		// mobileconfig 里 RemoteAddress 写的是 LAN IP, 故必须带上对应 IP SAN,
		// 否则 iPhone 连接时报服务器证书不可信。
		IPAddresses:           ips,
		BasicConstraintsValid: true,
		IsCA:                  false,
		SubjectKeyId:          ski,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	return der, k, nil
}

// computeSKI 与 OpenSSL 的 subjectKeyIdentifier=hash 一致: SHA-1(pubkey SubjectPublicKey BIT STRING)。
func computeSKI(pub *rsa.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	var spki struct {
		Algo pkix.AlgorithmIdentifier
		Bits asn1.BitString
	}
	if _, err := asn1.Unmarshal(der, &spki); err != nil {
		return nil, err
	}
	sum := sha1.Sum(spki.Bits.Bytes)
	return sum[:], nil
}

// loadExistingCertKey 读回已有的 PEM 证书与 PKCS1 私钥, 供 genca -reuse / -leaf-only 幂等复用。
// 任一步失败都返回 error, 调用方据此回退到重新签发。
func loadExistingCertKey(crtPath, keyPath string) ([]byte, *x509.Certificate, *rsa.PrivateKey, error) {
	crtPEM, err := os.ReadFile(crtPath)
	if err != nil {
		return nil, nil, nil, err
	}
	crtBlk, _ := pem.Decode(crtPEM)
	if crtBlk == nil {
		return nil, nil, nil, fmt.Errorf("%s 不是合法 PEM", crtPath)
	}
	cert, err := x509.ParseCertificate(crtBlk.Bytes)
	if err != nil {
		return nil, nil, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, nil, err
	}
	keyBlk, _ := pem.Decode(keyPEM)
	if keyBlk == nil {
		return nil, nil, nil, fmt.Errorf("%s 不是合法 PEM", keyPath)
	}
	key, err := x509.ParsePKCS1PrivateKey(keyBlk.Bytes)
	if err != nil {
		return nil, nil, nil, err
	}
	return crtBlk.Bytes, cert, key, nil
}

func writePEM(path, typ string, der []byte) {
	f, err := os.Create(path)
	if err != nil {
		log.Fatalf("写 %s 失败: %v", path, err)
	}
	defer f.Close()
	if err := pem.Encode(f, &pem.Block{Type: typ, Bytes: der}); err != nil {
		log.Fatalf("PEM 编码 %s 失败: %v", path, err)
	}
}

// checkLeafCompliance 校验现有叶子证书是否满足 iOS 的硬性信任规则。
// 返回非 nil 表示不合规, 调用方据此重签。这里每一条都对应一个已经踩过的坑:
//
//  1. 有效期 <= 825 天 —— 超了 iOS 收到证书后【直接断链且不发 TLS alert】, 服务端只能
//     看到 "EOF", 而 Safari 还能手动继续, 极易误判成"CA 没信任"。
//  2. SAN 必须覆盖请求的域名 —— 少了也会同样表现为无 alert 断链。
//  3. IP SAN 必须覆盖 IKEv2 的 RemoteAddress —— 少了 VPN 连不上(与 WLOC 是两条独立链路)。
//  4. EKU 必须含 serverAuth / basicConstraints CA:FALSE —— iOS 的部分策略会校验。
func checkLeafCompliance(leaf *x509.Certificate, sans []string, ips []net.IP) error {
	now := time.Now()
	if leaf.NotAfter.Before(now) {
		return fmt.Errorf("证书已过期 (%s)", leaf.NotAfter.Format("2006-01-02"))
	}
	if days := int(leaf.NotAfter.Sub(leaf.NotBefore).Hours() / 24); days > iOSMaxLeafDays {
		return fmt.Errorf("有效期 %d 天超过 iOS 上限 %d 天", days, iOSMaxLeafDays)
	}
	names := map[string]bool{}
	for _, n := range leaf.DNSNames {
		names[n] = true
	}
	for _, want := range sans {
		if !names[want] {
			return fmt.Errorf("SAN 缺少域名 %s", want)
		}
	}
	for _, want := range ips {
		found := false
		for _, have := range leaf.IPAddresses {
			if have.Equal(want) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("SAN 缺少 IP %s (IKEv2 需要匹配 RemoteAddress)", want)
		}
	}
	hasServerAuth := false
	for _, eku := range leaf.ExtKeyUsage {
		if eku == x509.ExtKeyUsageServerAuth {
			hasServerAuth = true
		}
	}
	if !hasServerAuth {
		return fmt.Errorf("EKU 缺少 serverAuth")
	}
	if leaf.IsCA {
		return fmt.Errorf("basicConstraints 不能是 CA:TRUE")
	}
	if leaf.PublicKeyAlgorithm != x509.RSA {
		return fmt.Errorf("密钥算法应为 RSA")
	}
	if rsaPub, ok := leaf.PublicKey.(*rsa.PublicKey); ok && rsaPub.N.BitLen() < 2048 {
		return fmt.Errorf("RSA 密钥长度 %d 位不足 2048 位", rsaPub.N.BitLen())
	}
	return nil
}

// caFingerprint 返回 DER 的 SHA-256 指纹, 格式 "ab:cd:ef:..."。用于安装页展示,
// 让用户在 iPhone 上肉眼确认装的就是本机 CA, 而不是残留/伪造文件。
func caFingerprint(caDER []byte) string {
	sum := sha256.Sum256(caDER)
	var b strings.Builder
	for i, v := range sum {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(hex.EncodeToString([]byte{v}))
	}
	return b.String()
}

// migrateStaleMobileconfig 清理历史遗留的 /www/wlocop/<port>/wlocop-ca.mobileconfig。
//
// 为什么必须要清: 早期版本按 uhttpd 监听端口分目录存放描述文件。用户换网段后路由器
// 端口可能变化, 而旧 IP 对新 IP 段是不可达的, 且内容相同难辨新旧, 于是 Safari 可能
// 拿到旧版(证书 IP SAN 与当前 LAN 不匹配), 用户看到的是同一个 URL 却永远是旧版本。
// 清掉旧IP专属文件并留下引导页, 用户安装时就必然下载到当前有效的版本。
func migrateStaleMobileconfig(dir, excludePort, fingerprint string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 新版本自带目录, 没有历史残留很正常
		}
		return err
	}
	guide := mobileconfigGuideHTML(excludePort, fingerprint)
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || e.Name() == excludePort {
			continue
		}
		old := filepath.Join(dir, e.Name(), "wlocop-ca.mobileconfig")
		if _, err := os.Stat(old); err != nil {
			continue
		}
		if err := os.Remove(old); err != nil {
			log.Printf("[genca] 迁移: 删除 %s 失败: %v", old, err)
			continue
		}
		removed++
		log.Printf("[genca] 迁移: 已删除旧端口 %s 的残留描述文件 %s", e.Name(), old)
		// 原位置留一张引导页: 明确告知旧 URL 已失效, 并指向当前有效地址。
		if err := os.WriteFile(filepath.Join(dir, e.Name(), "index.html"), []byte(guide), 0644); err != nil {
			log.Printf("[genca] 迁移: 写入引导页失败: %v", err)
		}
	}
	if removed > 0 {
		log.Printf("[genca] 迁移: 共清理 %d 个历史端口的描述文件", removed)
	}
	return nil
}

// mobileconfigGuideHTML 生成引导页内容
func mobileconfigGuideHTML(port, fingerprint string) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>wlocop 描述文件地址已更新</title>
<style>
body{font-family:-apple-system,sans-serif;max-width:32rem;margin:2rem auto;padding:0 1rem;line-height:1.6}
.box{background:#fff3cd;border:1px solid #ffc107;border-radius:8px;padding:1rem}
code{background:#f1f1f1;padding:.15rem .4rem;border-radius:4px;word-break:break-all}
.btn{display:inline-block;background:#007aff;color:#fff;padding:.7rem 1.2rem;
    border-radius:8px;text-decoration:none;font-weight:600}
</style></head><body>
<h2>请安装新版描述文件</h2>
<div class="box"><strong>旧地址已失效</strong>，请直接安装当前版本。</div>
<p>CA 指纹（安装前请核对）：<br><code>%s</code></p>
<p><a class="btn" href="/wlocop/%s/wlocop-ca.mobileconfig">安装当前版本</a></p>
</body></html>`, fingerprint, port)
}

// writeMobileConfig 生成 Apple 配置描述文件, 内嵌 CA 证书, 供 iPhone Safari 一键安装。
//
// ⚠️ 坑: 下面 plist 模板里 %s 的**出现顺序**是
//     data(caDER) → CA payload UUID → vpnPayload → 根 PayloadUUID
//   而 vpnPayload 又是一个多行的 <dict> 块。一旦实参顺序写错, vpnPayload 会被
//   拼进某个 <string>...</string> 里, 产出结构非法的 plist —— iOS 安装时只会笼统
//   报「描述文件安装失败」, 很难排查。改动模板或增删 key 时必须同步核对顺序。
func writeMobileConfig(wwwDir string, caDER []byte, serverIP string) error {
	_ = os.MkdirAll(wwwDir, 0755)
	uuid1 := randUUID()  // CA payload UUID（VPN payload 通过 PayloadCertificateUUID 引用它）
	uuid2 := randUUID()  // 根 Configuration payload UUID
	vpnUUID := randUUID()
	// 把 CA payload 的 UUID 关联到 VPN payload: iOS 用这份 CA 验证 IKEv2 服务器证书,
	// 避免连接时弹「服务器证书不受信任」。
	// 不再把 CA payload 的 UUID 绑到 VPN payload(PayloadCertificateUUID=None):
	// 与参考实现 wloc8 一致。去掉绑定后, iOS 校验 IKEv2 服务器证书时改走系统信任库,
	// 因此 wlocop Root CA 必须在「设置→通用→关于本机→证书信任设置」里设为完全信任。
	// (这恰好也是 locationd 信任假证书的前提, 去掉绑定逼出了正确终态。)
	vpnPayload := fmt.Sprintf(vpnPayloadFmt, vpnUUID, serverIP, serverIP)
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array>
		<dict>
			<key>PayloadCertificateFileName</key>
			<string>wlocop-ca.crt</string>
			<key>PayloadContent</key>
			<data>%s</data>
			<key>PayloadDescription</key>
			<string>wlocop Root CA</string>
			<key>PayloadDisplayName</key>
			<string>wlocop Root CA</string>
			<key>PayloadIdentifier</key>
			<string>com.wlocop.ca</string>
			<key>PayloadType</key>
			<string>com.apple.security.root</string>
			<key>PayloadUUID</key>
			<string>%s</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
		</dict>
		%s
	</array>
	<key>PayloadDisplayName</key>
	<string>wlocop Root CA</string>
	<key>PayloadIdentifier</key>
	<string>com.wlocop.profile</string>
	<key>PayloadRemovalDisallowed</key>
	<false/>
	<key>PayloadType</key>
	<string>Configuration</string>
	<key>PayloadUUID</key>
	<string>%s</string>
	<key>PayloadVersion</key>
	<integer>1</integer>
</dict>
</plist>
`, b64(caDER), uuid1, vpnPayload, uuid2)
	out := wwwDir + "/wlocop-ca.mobileconfig"
	return os.WriteFile(out, []byte(plist), 0644)
}

// vpnPayloadFmt: iOS IKEv2 VPN payload (原生 VPN, 无需 App)。
// 插入 mobileconfig 的 PayloadContent 数组, 与 CA payload 并列。
// 占位符顺序: %s=PayloadUUID, %s=RemoteAddress(路由器 LAN IP), %s=RemoteIdentifier(同)。
// ⚠️ 不再含 PayloadCertificateUUID: IKEv2 服务器证书校验改走系统信任库,
//    故 wlocop Root CA 必须设为「完全信任」(见上方 writeMobileConfig 注释)。
// 仅当 DNS 匹配 gs-loc.apple.com/gs-loc-cn.apple.com 时按需连接(OnDemand), 其他流量不走 VPN。
// 兜底规则用 Ignore 而非 Disconnect: 后者会在用户手动连上 VPN 后又被自动断开,
// Ignore 表示"不匹配时不改变当前连接状态", 便于手动保持常连。
// ExtendedAuthEnabled=true 是 EAP 认证的必需开关: 缺失时 iOS 不套用 EAP 账号密码,
// 而在安装/连接阶段弹出"输入共享密钥"输入框, 表现为 VPN 连不上。
// ⚠️ 第二处坑: EAP 账号密码必须放在 IKEv2 dict 下的 AuthName / AuthPassword,
//    不能写成 EAP 子字典里的 Username / Password —— EAP dict 的合法键只有
//    NumberOfAuthenticationAttempts / TTLSInnerAuthentication / OuterIdentity,
//    其他键 Apple 一律忽略。写成 EAP.Username 时 Apple 拿不到凭据, 于是 iOS 在
//    安装描述文件时就反过来弹「输入用户名和密码」要求用户现填。
//    PromptForPassword=false 显式关闭该弹窗。
const vpnPayloadFmt = `	<dict>
		<key>PayloadType</key>
		<string>com.apple.vpn.managed</string>
		<key>PayloadIdentifier</key>
		<string>com.wlocop.vpn</string>
		<key>PayloadUUID</key>
		<string>%s</string>
		<key>PayloadDisplayName</key>
		<string>wlocop VPN</string>
		<key>PayloadVersion</key>
		<integer>1</integer>
		<key>UserDefinedName</key>
		<string>wlocop VPN</string>
		<key>VPNType</key>
		<string>IKEv2</string>
		<key>IncludeAllNetworks</key>
		<false/>
		<key>IKEv2</key>
		<dict>
			<key>RemoteAddress</key>
			<string>%s</string>
			<key>RemoteIdentifier</key>
			<string>%s</string>
			<key>LocalIdentifier</key>
			<string>wlocop</string>
			<key>AuthenticationMethod</key>
			<string>None</string>
			<key>ExtendedAuthEnabled</key>
			<true/>
			<key>AuthName</key>
			<string>wlocop</string>
			<key>AuthPassword</key>
			<string>wlocop</string>
			<key>PromptForPassword</key>
			<false/>
			<key>DeadPeerDetectionRate</key>
			<string>Medium</string>
			<key>OnDemandEnabled</key>
			<integer>1</integer>
			<key>OnDemandRules</key>
			<array>
				<dict>
					<key>Action</key>
					<string>Connect</string>
					<key>DNSDomainMatch</key>
					<array>
						<string>gs-loc.apple.com</string>
						<string>gs-loc-cn.apple.com</string>
					</array>
				</dict>
				<dict>
					<key>Action</key>
					<string>Ignore</string>
				</dict>
			</array>
		</dict>
	</dict>
`

func b64(b []byte) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var sb strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n int
		var k int
		for j := 0; j < 3; j++ {
			if i+j < len(b) {
				n = n<<8 | int(b[i+j])
				k += 8
			}
		}
		for j := 0; j < 4; j++ {
			if k >= 6*(4-j) {
				sb.WriteByte(enc[(n>>uint(6*(3-j)))&0x3f])
			} else {
				sb.WriteByte('=')
			}
		}
	}
	return sb.String()
}

func randUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ===================== 工具 =====================

func copyHeaders(dst, src http.Header) {
	for k, vv := range src {
		if strings.EqualFold(k, "Connection") || strings.EqualFold(k, "Transfer-Encoding") {
			continue
		}
		dst[k] = vv
	}
}

func parseFloat(s string) *float64 {
	if s == "" {
		return nil
	}
	var f float64
	if _, err := fmt.Sscanf(s, "%g", &f); err != nil {
		return nil
	}
	return &f
}

func parseInt(s string) *int {
	if s == "" {
		return nil
	}
	var i int
	if _, err := fmt.Sscanf(s, "%d", &i); err != nil {
		return nil
	}
	return &i
}

func intPtr(i int) *int { return &i }

func float64Ptr(f float64) *float64 { return &f }

func checkToken(r *http.Request, token string) bool {
	if token == "" {
		return true // 未设置令牌则放行 (建议在生产环境设置)
	}
	if r.URL.Query().Get("token") == token {
		return true
	}
	return r.Header.Get("X-Token") == token
}
