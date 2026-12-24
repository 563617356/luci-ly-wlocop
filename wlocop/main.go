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
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	// 随机扰动半径 (m)：每次 WLOC 响应在目标点周围半径内做均匀圆盘随机偏移。
	// 0 = 关闭（默认），2.0 新增（randomRadius，来源于 CVE-2026-114015 公开 PoC）。
	RandomRadius float64 `json:"randomRadius"`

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
	mu      sync.Mutex
	cur     settings
	path    string
	modTime time.Time
	loaded  bool
}

func newStore(path string) *store {
	s := &store{path: path, cur: settings{Accuracy: defaultHorizontalAccuracy, Enabled: false}}
	s.get() // 首次加载并打印日志
	return s
}

// reloadLocked 按 settings.json 的 mtime 判断外部进程（wlocop set / clear）是否改过文件,
// 有变化则重读。这样 LuCI / CLI 保存坐标后运行中的服务无需重启即可生效（2.0 热刷新）。
func (s *store) reloadLocked() {
	if s.path == "" {
		return
	}
	fi, err := os.Stat(s.path)
	if err != nil {
		if s.loaded {
			s.loaded = false
			s.modTime = time.Time{}
			s.cur = settings{Accuracy: defaultHorizontalAccuracy, Enabled: false}
		}
		return
	}
	if s.loaded && fi.ModTime().Equal(s.modTime) {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var s2 settings
	if json.Unmarshal(b, &s2) != nil {
		return
	}
	if s2.Accuracy <= 0 {
		s2.Accuracy = defaultHorizontalAccuracy
	}
	if s2.RandomRadius < 0 || math.IsNaN(s2.RandomRadius) || math.IsInf(s2.RandomRadius, 0) {
		s2.RandomRadius = 0
	}
	s.cur = s2
	s.loaded = true
	s.modTime = fi.ModTime()
	log.Printf("[store] 已加载已保存坐标 lat=%v lon=%v hacc=%v alt=%v vacc=%v radius=%v enabled=%v",
		s2.Latitude, s2.Longitude, s2.horizontalAcc(),
		s2.altitudeOrDefault(), s2.verticalAcc(), s2.RandomRadius, s2.Enabled)
}

func (s *store) get() settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	return s.cur
}

func (s *store) set(lat, lon float64, hacc int, alt float64, vacc int, radius float64) {
	if hacc <= 0 {
		hacc = defaultHorizontalAccuracy
	}
	if vacc < 0 {
		vacc = defaultVerticalAccuracy
	}
	if radius < 0 || math.IsNaN(radius) || math.IsInf(radius, 0) {
		radius = 0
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
		RandomRadius:     radius,
		Enabled:          true,
	}
	b, _ := json.Marshal(s.cur)
	_ = os.WriteFile(s.path, b, 0644)
	if fi, err := os.Stat(s.path); err == nil {
		s.modTime = fi.ModTime()
		s.loaded = true
	}
	s.mu.Unlock()
	log.Printf("[store] 更新坐标 lat=%v lon=%v hacc=%v alt=%v vacc=%v radius=%v",
		lat, lon, hacc, alt, vacc, radius)
}

// clear 停用改写并删除持久化文件 (下次 newStore 默认不生效)
func (s *store) clear() {
	s.mu.Lock()
	s.cur = settings{Accuracy: defaultHorizontalAccuracy, Enabled: false}
	s.loaded = false
	s.modTime = time.Time{}
	_ = os.Remove(s.path)
	s.mu.Unlock()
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
//
// 二者都是: 8 字节前缀 + 2 字节大端长度 → protobuf 裸数据从第 10 字节起。
// (曾误判 0x03 为 12 字节前缀 + 4 字节长度, 导致 0x03 响应被多剥 2 字节、
//
//	回写时长度字段写错偏移, iOS 拒收整段响应, 真实 AP 坐标泄漏。)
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
	lf = upsertVarintField(lf, 3, uint64(hacc))                       // horizontal_accuracy
	lf = upsertVarintField(lf, 6, uint64(vacc))                       // vertical_accuracy
	lf = upsertVarintField(lf, 5, uint64(int64(math.Round(alt))))     // altitude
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
//
// 2.0 起在原有信封解析之外增加两级兜底（通用帧扫描，来源于 CVE-2026-114015 公开 PoC）：
//  1. 先在 0..96 偏移内按「8 字节前缀 + 2 字节大端长度 + payload」扫描可改写的帧；
//  2. 再退化为 0..256 原始偏移扫描，直接找可解析且可改写的 protobuf 载荷。
//
// 这样既能继续处理已验证的 0x01/0x03 信封（快路径完全不变），
// 也能覆盖 Apple 变换信封前缀 / 前导填充 / 仅含基站记录（field 22/24）等响应。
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

	out, changed, err := patchWlocData(data, lat, lon, hacc, alt, vacc)
	if !changed {
		// 未改写：原样返回原始 body（保留 gzip/信封/内容）
		return body, false, err
	}
	if wasGzip {
		gz, gerr := gzipData(out)
		if gerr != nil {
			return nil, false, fmt.Errorf("gzip: %w", gerr)
		}
		out = gz
	}
	return out, true, nil
}

// patchWlocData 对解压后的数据执行改写：快路径（已知信封）→ 通用帧扫描 → raw 扫描。
func patchWlocData(data []byte, lat, lon float64, hacc int, alt float64, vacc int) ([]byte, bool, error) {
	inner, prefix := stripEnvelope(data)
	pb, changed, err := rewriteWLoc(inner, lat, lon, hacc, alt, vacc)
	if err == nil && changed {
		return wrapEnvelope(prefix, pb), true, nil
	}

	// 兜底 1：通用帧扫描（8 字节前缀 + 2 字节大端长度 + payload）
	if out, ok := scanPatchFrames(data, lat, lon, hacc, alt, vacc); ok {
		return out, true, nil
	}
	// 兜底 2：原始偏移扫描，找可直接改写的 protobuf 载荷
	if out, ok := scanPatchRaw(data, lat, lon, hacc, alt, vacc); ok {
		return out, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}

// scanPatchFrames 按通用帧格式扫描前 96 字节（来源于 CVE-2026-114015 公开 PoC）：长度字段位于 off+8 (大端 uint16)，
// payload 从 off+10 开始；命中则重写为实际长度并保留前后字节。
func scanPatchFrames(data []byte, lat, lon float64, hacc int, alt float64, vacc int) ([]byte, bool) {
	if len(data) < 10 {
		return nil, false
	}
	limit := len(data) - 10
	if limit > 96 {
		limit = 96
	}
	for off := 0; off <= limit; off++ {
		n := int(data[off+8])<<8 | int(data[off+9])
		if n <= 0 || off+10+n > len(data) {
			continue
		}
		payload := data[off+10 : off+10+n]
		patched, changed, err := rewriteWLoc(payload, lat, lon, hacc, alt, vacc)
		if err != nil || !changed || len(patched) > 65535 {
			continue
		}
		out := make([]byte, 0, len(data)-n+len(patched))
		out = append(out, data[:off+8]...)
		out = append(out, byte(len(patched)>>8), byte(len(patched)))
		out = append(out, patched...)
		out = append(out, data[off+10+n:]...)
		return out, true
	}
	return nil, false
}

// scanPatchRaw 原始偏移扫描：在前 256 字节内找能直接解析并改写坐标的 protobuf 载荷。
func scanPatchRaw(data []byte, lat, lon float64, hacc int, alt float64, vacc int) ([]byte, bool) {
	limit := len(data)
	if limit > 256 {
		limit = 256
	}
	for off := 0; off < limit; off++ {
		patched, changed, err := rewriteWLoc(data[off:], lat, lon, hacc, alt, vacc)
		if err != nil || !changed {
			continue
		}
		out := make([]byte, 0, off+len(patched))
		out = append(out, data[:off]...)
		out = append(out, patched...)
		return out, true
	}
	return nil, false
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

// ===================== 主入口 =====================

func main() {
	// 子命令分发 (get/set/clear 供 LuCI / 脚本调用; 单一真相源 = settings.json)
	if len(os.Args) > 1 {
		switch os.Args[1] {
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

	listen := flag.String("listen", ":443", "TLS 拦截监听地址 (dnsmasq 把 5 个定位域名劫持到本机; SNI 命中才 MITM, 其余按 SNI 直通)")
	proxyListen := flag.String("proxy-listen", "", "可选 HTTP CONNECT 代理监听地址 (如 0.0.0.0:8463; 留空关闭)")
	adminListen := flag.String("admin-listen", "0.0.0.0:8080", "选点页 / 设置 API 监听地址 (留空关闭)")
	adminToken := flag.String("admin-token", "", "管理 API (/admin/*) 访问令牌")
	settingsPath := flag.String("settings", "/etc/wlocop/settings.json", "坐标持久化文件路径")
	routePath := flag.String("route", "/etc/wlocop/route.json", "GPX 轨迹持久化文件路径")
	upstreamDNS := flag.String("upstream-dns", "1.1.1.1:53", "解析真实源站用的上游 DNS, 绕过本机劫持")
	control := flag.Bool("control", false, "对照调试: 发送可解析的自签证书 (正常系统会拒绝, 仅排障)")
	lanIP := flag.String("lan-ip", "", "手动覆盖 LAN IP (日志提示与页面域名识别)")
	flag.Parse()

	st := newStore(*settingsPath)
	routes := newRouteStore(*routePath)

	eng, err := newMitmEngine(mitmConfig{
		upstreamDNS: *upstreamDNS,
		control:     *control,
		lanIP:       *lanIP,
	}, st, routes)
	if err != nil {
		log.Fatalf("初始化引擎失败: %v", err)
	}

	// 1) 选点页 / 设置 API (admin 端口)
	if *adminListen != "" {
		mux := newAdminMux(st, *adminToken, routes)
		adminSrv := &http.Server{Addr: *adminListen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			log.Printf("[admin] 选点页 / 设置 API 监听 http://%s/", *adminListen)
			if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("[admin] 退出: %v", err)
			}
		}()
	}

	// 2) :443 SNI 拦截监听 (dnsmasq 劫持入口)
	if *listen != "" {
		ln, err := net.Listen("tcp", *listen)
		if err != nil {
			log.Fatalf("监听 %s 失败: %v", *listen, err)
		}
		go eng.serveListener(ln)
		log.Printf("[mitm] TLS 拦截监听 %s (上游 DNS=%s, 拦截 %d 个域名)", *listen, *upstreamDNS, len(defaultInterceptHosts))
	}

	// 3) 可选 HTTP CONNECT 代理监听（Wi-Fi 手动代理 / Surge / Tailscale 链式代理）
	if *proxyListen != "" {
		pLn, err := net.Listen("tcp", *proxyListen)
		if err != nil {
			log.Fatalf("代理监听 %s 失败: %v", *proxyListen, err)
		}
		go eng.serveProxyListener(pLn)
		log.Printf("[proxy] HTTP CONNECT 代理监听 %s", *proxyListen)
	}

	if *listen == "" && *proxyListen == "" && *adminListen == "" {
		log.Fatalf("至少需要开启 -listen / -proxy-listen / -admin-listen 之一")
	}

	printStartupBanner(eng, *listen, *proxyListen, *adminListen, *control)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	log.Printf("[wlocop] 收到退出信号，关闭")
}

func printStartupBanner(eng *mitmEngine, listen, proxyListen, adminListen string, control bool) {
	ip := eng.lanIP
	if ip == "" {
		ip = "127.0.0.1"
	}
	log.Printf("========================================================")
	log.Printf(" wlocop 2.0 — Apple WLOC 网络定位改写 (路由器端, 免装 CA)")
	log.Printf(" 依赖 CVE-2026-114015 畸形叶证书绕过; 已修复版本不可用")
	log.Printf(" 拦截域名: %v", defaultInterceptHosts)
	if control {
		log.Printf(" [调试] 当前为对照组: 发送可解析的自签证书, 正常客户端会拒绝")
	}
	if listen != "" {
		log.Printf(" DNS 劫持模式: iPhone 无需任何代理设置; 确认 dnsmasq 已把 5 个域名指向 %s", ip)
	}
	if proxyListen != "" {
		log.Printf(" HTTP 代理模式: iPhone Wi-Fi 手动代理 服务器=%s 端口=%s (认证关闭)", ip, portOfAddr(proxyListen))
	}
	if adminListen != "" {
		log.Printf(" 选点页面: http://%s/  (或 http://%s:%s/)", ip, ip, portOfAddr(adminListen))
	}
	log.Printf("========================================================")
}

func portOfAddr(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return port
}

// handleSave 处理 /wloc-settings/save（及 /reloc-settings/save 别名）的
// save / query / clear 三种动作，兼容原 wloc 前端 JSON 协议与通用参数名（来源于 CVE-2026-114015 公开 PoC）。
func handleSave(w http.ResponseWriter, r *http.Request, st *store) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	q := r.URL.Query()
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
				"randomRadius":      s.RandomRadius,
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
		lat := parseFloat(firstQuery(q, "lat", "latitude"))
		lon := parseFloat(firstQuery(q, "lon", "longitude"))
		hacc := parseInt(firstQuery(q, "accuracy", "acc")) // 兼容 accuracy / acc 短别名
		alt := parseFloat(q.Get("altitude"))
		vacc := parseInt(firstQuery(q, "vertical_accuracy", "vacc"))
		radius := parseFloat(firstQuery(q, "randomRadius", "radius"))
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
		rad := st.get().RandomRadius // 省略 randomRadius 时保留原值（与 CVE-2026-114015 PoC 一致）
		if radius != nil {
			if *radius < 0 || *radius > 100000 {
				writeJSON(w, map[string]any{"success": false,
					"error": "randomRadius out of range (0..100000)"})
				return
			}
			rad = *radius
		}
		st.set(wLat, wLon, *hacc, *alt, *vacc, rad)
		writeJSON(w, map[string]any{
			"success":           true,
			"latitude":          wLat,
			"longitude":         wLon,
			"accuracy":          *hacc,
			"altitude":          *alt,
			"vertical_accuracy": *vacc,
			"randomRadius":      rad,
		})
	}
}

// firstQuery 返回第一个非空的查询参数值（用于短别名兼容）。
func firstQuery(q url.Values, keys ...string) string {
	for _, k := range keys {
		if v := q.Get(k); v != "" {
			return v
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, v any) {
	w.WriteHeader(200)
	_ = json.NewEncoder(w).Encode(v)
}

// handleAdminSet 处理 /admin/set（旧版管理 API，令牌校验在 mux 层）。
func handleAdminSet(w http.ResponseWriter, r *http.Request, st *store) {
	q := r.URL.Query()
	lat := parseFloat(q.Get("lat"))
	lon := parseFloat(q.Get("lon"))
	hacc := parseInt(firstQuery(q, "accuracy", "acc"))
	alt := parseFloat(q.Get("altitude"))
	vacc := parseInt(firstQuery(q, "vertical_accuracy", "vacc"))
	radius := parseFloat(firstQuery(q, "randomRadius", "radius"))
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
	rad := st.get().RandomRadius
	if radius != nil {
		if *radius < 0 || *radius > 100000 {
			http.Error(w, "randomRadius out of range", 400)
			return
		}
		rad = *radius
	}
	st.set(*lat, *lon, *hacc, *alt, *vacc, rad)
	w.WriteHeader(200)
	_, _ = w.Write([]byte("ok"))
}

// newHandler 构建本机 HTTP 路由（选点页 / 设置 API / 海拔 / GPX / 健康检查 / 管理 API），
// 供 admin 端口与 MITM 链路本地应答共用。
func newHandler(st *store, routeStores ...*routeStore) http.Handler {
	return newAdminMux(st, "", routeStores...)
}

// newAdminMux 构建完整本机 mux。adminToken 只约束 /admin/*（兼容旧管理 API）。
func newAdminMux(st *store, adminToken string, routeStores ...*routeStore) http.Handler {
	var routes *routeStore
	if len(routeStores) > 0 {
		routes = routeStores[0]
	}
	mux := http.NewServeMux()

	servePage := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(selectPageHTML))
	}

	mux.HandleFunc("/wloc-ui", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/wloc-ui/", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/wloc-ui/", servePage)

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			servePage(w, r)
			return
		}
		http.NotFound(w, r)
	})

	// 设置 API（wloc 原路径 + 兼容别名）
	mux.HandleFunc("/wloc-settings/save", func(w http.ResponseWriter, r *http.Request) { handleSave(w, r, st) })
	mux.HandleFunc("/reloc-settings/save", func(w http.ResponseWriter, r *http.Request) { handleSave(w, r, st) })
	mux.HandleFunc("/wloc-settings/elevation", func(w http.ResponseWriter, r *http.Request) { handleElevation(w, r) })
	mux.HandleFunc("/wloc-settings/gpx/import", func(w http.ResponseWriter, r *http.Request) { handleGPXImport(w, r, routes) })
	mux.HandleFunc("/wloc-settings/gpx/status", func(w http.ResponseWriter, r *http.Request) { handleGPXStatus(w, r, routes) })
	mux.HandleFunc("/wloc-settings/gpx/control", func(w http.ResponseWriter, r *http.Request) { handleGPXControl(w, r, routes) })

	// 管理 API（可选令牌）
	mux.HandleFunc("/admin/set", func(w http.ResponseWriter, r *http.Request) {
		if !checkToken(r, adminToken) {
			http.Error(w, "forbidden", 403)
			return
		}
		handleAdminSet(w, r, st)
	})
	mux.HandleFunc("/admin/status", func(w http.ResponseWriter, r *http.Request) {
		if !checkToken(r, adminToken) {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st.get())
	})
	return mux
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
	radius := 0.0
	fs.Float64Var(&radius, "random-radius", 0, "随机扰动半径(米, 0=关闭)")
	fs.Float64Var(&radius, "radius", 0, "同 -random-radius")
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
	if radius < 0 || radius > 100000 {
		log.Fatalf("随机扰动半径超出范围 (0..100000): %v", radius)
	}
	s := newStore(*path)
	s.set(wLat, wLon, *hacc, *alt, *vacc, radius)
	fmt.Printf("ok lat=%v lon=%v hacc=%v alt=%v vacc=%v radius=%v (input datum=%s, stored as wgs84)\n",
		wLat, wLon, *hacc, *alt, *vacc, radius, datum)
}

func runClearCli() {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	path := fs.String("settings", "/etc/wlocop/settings.json", "坐标文件路径")
	_ = fs.Parse(os.Args[2:])
	s := newStore(*path)
	s.clear()
	fmt.Println("cleared")
}

// ===================== 工具 =====================

func parseFloat(s string) *float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func parseInt(s string) *int {
	f := parseFloat(s)
	if f == nil {
		return nil
	}
	i := int(math.Round(*f))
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
