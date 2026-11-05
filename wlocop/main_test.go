package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// ===================== WLOC protobuf 改写测试 (嵌套 message + 信封, 结构取自 OpenHRTT/wloc BSSIDApp.pb.swift) =====================

func makeLocationBytes(lat, lon int64, acc int) []byte {
	var out []byte
	out = append(out, writeVarint(1<<3|0)...) // field 1 latitude
	out = append(out, writeVarint(uint64(lat))...)
	out = append(out, writeVarint(2<<3|0)...) // field 2 longitude
	out = append(out, writeVarint(uint64(lon))...)
	out = append(out, writeVarint(3<<3|0)...) // field 3 horizontal_accuracy
	out = append(out, writeVarint(uint64(acc))...)
	out = append(out, writeVarint(4<<3|0)...) // field 4 unknown_value4 (透传校验)
	out = append(out, writeVarint(999)...)
	return out
}

func makeWifiDeviceBytes(bssid string, loc []byte) []byte {
	var out []byte
	out = append(out, writeVarint(1<<3|2)...) // field 1 bssid string
	out = append(out, writeVarint(uint64(len(bssid)))...)
	out = append(out, []byte(bssid)...)
	out = append(out, writeVarint(2<<3|2)...) // field 2 location message
	out = append(out, writeVarint(uint64(len(loc)))...)
	out = append(out, loc...)
	return out
}

func makeAppleWLocBytes(wds ...[]byte) []byte {
	var out []byte
	for _, wd := range wds {
		out = append(out, writeVarint(2<<3|2)...) // field 2 wifi_devices (repeated)
		out = append(out, writeVarint(uint64(len(wd)))...)
		out = append(out, wd...)
	}
	return out
}

// inspectLoc 从改写后的 body (可能带信封) 中取首个 wifi_device 的 location 坐标,
// 并校验透传字段 field4=999 是否保留。
func inspectLoc(body []byte) (lat, lon, acc int64, passthrough bool, ok bool) {
	inner, _ := stripEnvelope(body)
	fields, err := parseFields(inner)
	if err != nil {
		return 0, 0, 0, false, false
	}
	for _, f := range fields {
		if f.no != 2 || f.wt != 2 {
			continue
		}
		wd, err := innerData(f.content)
		if err != nil {
			continue
		}
		wdf, err := parseFields(wd)
		if err != nil {
			continue
		}
		for _, g := range wdf {
			if g.no != 2 || g.wt != 2 {
				continue
			}
			loc, err := innerData(g.content)
			if err != nil {
				continue
			}
			locf, err := parseFields(loc)
			if err != nil {
				continue
			}
			var latV, lonV, accV, passV uint64
			for _, h := range locf {
				switch h.no {
				case 1:
					v, _, _ := readVarint(h.content, 0)
					latV = v
				case 2:
					v, _, _ := readVarint(h.content, 0)
					lonV = v
				case 3:
					v, _, _ := readVarint(h.content, 0)
					accV = v
				case 4:
					v, _, _ := readVarint(h.content, 0)
					passV = v
				}
			}
			return int64(latV), int64(lonV), int64(accV), passV == 999, true
		}
	}
	return 0, 0, 0, false, false
}

func TestPatchWloc(t *testing.T) {
	loc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	wd := makeWifiDeviceBytes("aa:bb:cc:dd:ee:ff", loc)
	pb := makeAppleWLocBytes(wd)
	orig := wrapEnvelope([]byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, byte(len(pb) >> 8), byte(len(pb) & 0xff)}, pb) // 带 0x01 信封

	patched, changed, err := patchWloc(orig, 39.9042, 116.4074, 25, 480, 10) // 北京
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected changed=true")
	}
	lat, lon, acc, passthrough, ok := inspectLoc(patched)
	if !ok {
		t.Fatal("改写后取不到 location")
	}
	if math.Abs(float64(lat)/1e8-39.9042) > 1e-7 {
		t.Fatalf("lat 改写错误: %v", float64(lat)/1e8)
	}
	if math.Abs(float64(lon)/1e8-116.4074) > 1e-7 {
		t.Fatalf("lon 改写错误: %v", float64(lon)/1e8)
	}
	if acc != 25 {
		t.Fatalf("acc 错误: %d", acc)
	}
	if len(patched) < 10 || patched[0] != 0x00 || patched[1] != 0x01 {
		t.Fatal("信封未保留")
	}
	if !passthrough {
		t.Fatal("透传字段 field4=999 丢失")
	}

	// 反向改写回上海
	back, _, _ := patchWloc(patched, 31.2304, 121.4737, 25, 480, 10)
	latB, lonB, _, _, okB := inspectLoc(back)
	if !okB || math.Abs(float64(latB)/1e8-31.2304) > 1e-7 || math.Abs(float64(lonB)/1e8-121.4737) > 1e-7 {
		t.Fatal("反向改写不一致")
	}

	// 裸 protobuf (无信封) 也应能改写
	bare, changed2, err2 := patchWloc(pb, 23.1065, 113.3245, 25, 480, 10) // 广州
	if err2 != nil || !changed2 {
		t.Fatalf("裸 protobuf 改写失败: err=%v changed=%v", err2, changed2)
	}
	latG, lonG, _, _, okG := inspectLoc(bare)
	if !okG || math.Abs(float64(latG)/1e8-23.1065) > 1e-7 || math.Abs(float64(lonG)/1e8-113.3245) > 1e-7 {
		t.Fatal("裸 protobuf 改写不一致")
	}
}

// TestPatchWlocGzip 验证真实链路: Apple 的 /clls/wloc 响应是 gzip(envelope+protobuf),
// patchWloc 必须能 gunzip → 改写 → 重新 gzip, 且解压后坐标正确、信封保留。
func TestPatchWlocGzip(t *testing.T) {
	loc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	wd := makeWifiDeviceBytes("aa:bb:cc:dd:ee:ff", loc)
	pb := makeAppleWLocBytes(wd)
	orig := wrapEnvelope([]byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, byte(len(pb) >> 8), byte(len(pb) & 0xff)}, pb) // 带 0x01 信封

	gz, err := gzipData(orig)
	if err != nil {
		t.Fatal(err)
	}
	if len(gz) < 2 || gz[0] != 0x1f || gz[1] != 0x8b {
		t.Fatal("gzipData 未产出合法 gzip 头")
	}

	patched, changed, err := patchWloc(gz, 39.9042, 116.4074, 25, 480, 10) // 北京
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("gzip 路径 expected changed=true")
	}
	// 改写后仍是 gzip
	if len(patched) < 2 || patched[0] != 0x1f || patched[1] != 0x8b {
		t.Fatal("gzip 路径改写后未保持 gzip 压缩")
	}
	dec, err := gunzipData(patched)
	if err != nil {
		t.Fatalf("gzip 路径改写后无法解压: %v", err)
	}
	lat, lon, acc, passthrough, ok := inspectLoc(dec)
	if !ok {
		t.Fatal("gzip 路径改写后取不到 location")
	}
	if math.Abs(float64(lat)/1e8-39.9042) > 1e-7 {
		t.Fatalf("gzip lat 改写错误: %v", float64(lat)/1e8)
	}
	if math.Abs(float64(lon)/1e8-116.4074) > 1e-7 {
		t.Fatalf("gzip lon 改写错误: %v", float64(lon)/1e8)
	}
	if acc != 25 {
		t.Fatalf("gzip acc 错误: %d", acc)
	}
	if !passthrough {
		t.Fatal("gzip 路径透传字段 field4=999 丢失")
	}
	if dec[0] != 0x00 || dec[1] != 0x01 {
		t.Fatal("gzip 路径信封未保留")
	}
}

// TestPatchWlocScanEnvelope03 复现并验证 locationd "附近 WiFi/BLE 扫描" 响应的修复:
// 该类 /clls/wloc 响应带 0x03 信封 (8 字节前缀 00 01 00 00 00 03 00 00 + 2 字节大端长度),
// 结构与 0x01 完全相同, 仅变体位不同; protobuf 从第 10 字节起。
// 旧逻辑 stripEnvelope 仅识别 0x01 变体, 且曾误判 0x03 为 12 字节前缀 + 4 字节长度,
// 导致从偏移 0 解析帧头 -> "invalid protobuf field 0 at 0", 或把长度写错偏移使 iOS 拒收。
// 修复后: 识别 0x03 信封 (2 字节长度), 正确剥离; 因无 WifiDevice 而透传 (changed=false),
// 不报错、原样保留前缀与长度。
func TestPatchWlocScanEnvelope03(t *testing.T) {
	// 内层 protobuf: field1(wt2)=MAC 字符串, 无 WifiDevice
	macStr := []byte("0:16:78:a:e9:f0")
	inner := append(append(writeVarint(1<<3|2), writeVarint(uint64(len(macStr)))...), macStr...)
	// 0x03 信封: 8 字节前缀 + 2 字节大端长度 (len(inner)) + 内层
	envPrefix := []byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00}
	envPrefix = append(envPrefix, byte(len(inner)>>8), byte(len(inner)&0xff))
	orig := append(append([]byte{}, envPrefix...), inner...)

	patched, changed, err := patchWloc(orig, 39.9042, 116.4074, 25, 480, 10)
	if err != nil {
		t.Fatalf("0x03 信封响应不应报错: %v", err)
	}
	if changed {
		t.Fatal("0x03 信封扫描响应不应改写坐标")
	}
	// 必须原样透传且保留 0x03 前缀 + 长度 (整体不变)
	if string(patched) != string(orig) {
		t.Fatal("0x03 信封响应应原样透传")
	}

	// 正向: 真正的 AppleWLoc 坐标响应 (0x01 信封) 仍能正常改写, 不因本次改动退化
	loc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	wd := makeWifiDeviceBytes("aa:bb:cc:dd:ee:ff", loc)
	pb := makeAppleWLocBytes(wd)
	good := wrapEnvelope([]byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, byte(len(pb)>>8), byte(len(pb)&0xff)}, pb)
	pg, cg, eg := patchWloc(good, 39.9042, 116.4074, 25, 480, 10)
	if eg != nil || !cg {
		t.Fatalf("0x01 信封坐标响应应改写: err=%v changed=%v", eg, cg)
	}
	if lat, lon, _, _, ok := inspectLoc(pg); !ok || math.Abs(float64(lat)/1e8-39.9042) > 1e-7 || math.Abs(float64(lon)/1e8-116.4074) > 1e-7 {
		t.Fatal("0x01 信封坐标响应改写不一致")
	}
}

func TestGenCA(t *testing.T) {
	dir := t.TempDir()
	os.Args = []string{"wlocop",
		"-out", dir,
		"-www", dir,
		"-domains", "gs-loc.apple.com,gs-loc-cn.apple.com"}
	runGenCA()

	// 1) 叶子证书可被 TLS 加载 (公私钥匹配)
	leaf, err := tls.LoadX509KeyPair(dir+"/gs-loc.apple.com.crt", dir+"/gs-loc.apple.com.key")
	if err != nil {
		t.Fatalf("叶子证书加载失败: %v", err)
	}
	leafCert, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatalf("解析叶子证书失败: %v", err)
	}

	// 2) SAN 正确
	want := map[string]bool{"gs-loc.apple.com": false, "gs-loc-cn.apple.com": false}
	for _, d := range leafCert.DNSNames {
		if _, ok := want[d]; ok {
			want[d] = true
		}
	}
	for d, found := range want {
		if !found {
			t.Fatalf("叶子证书缺少 SAN: %s", d)
		}
	}

	// 3) 叶子由 CA 签发 (证书链验证)
	caPEM, err := os.ReadFile(dir + "/ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		t.Fatal("加载 CA 失败")
	}
	if _, err := leafCert.Verify(x509.VerifyOptions{Roots: caPool, DNSName: "gs-loc.apple.com"}); err != nil {
		t.Fatalf("叶子证书链验证失败: %v", err)
	}

	// 4) mobileconfig 已生成且内嵌 CA
	mc, err := os.ReadFile(dir + "/wlocop-ca.mobileconfig")
	if err != nil {
		t.Fatalf("mobileconfig 未生成: %v", err)
	}
	if !strings.Contains(string(mc), "com.apple.security.root") {
		t.Fatal("mobileconfig 内容异常")
	}

	// 5) mobileconfig 必须是结构合法的 plist。
	//    历史 bug: fmt.Sprintf 的实参顺序与模板里 %s 的出现顺序不一致时,
	//    整个 VPN payload 会被塞进某个 <string> 里, 产出 iOS 装不上的非法 plist,
	//    而 iOS 只会笼统提示「安装失败」。此处用 XML 解析器 + payload 数量断言拦截该回归。
	dec := xml.NewDecoder(bytes.NewReader(mc))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("mobileconfig 不是合法 XML (vpnPayload 很可能错位了): %v", err)
		}
	}

	s := string(mc)
	for _, bad := range []string{"<string>\t<dict>", "<string><dict>", "<string>\n<dict>"} {
		if strings.Contains(s, bad) {
			t.Fatalf("存在错位的 payload: <string> 内嵌了 <dict>（%q）", bad)
		}
	}
	if strings.Contains(s, "<key>PayloadContent</key>") == false {
		t.Fatal("缺少 PayloadContent")
	}
	if n := strings.Count(s, "com.apple.vpn.managed"); n != 1 {
		t.Fatalf("VPN payload 数量异常, 期望 1 份, 实际 %d", n)
	}
	if n := strings.Count(s, "com.apple.security.root"); n != 1 {
		t.Fatalf("CA payload 数量异常, 期望 1 份, 实际 %d", n)
	}
	if strings.Count(s, "<dict>") != strings.Count(s, "</dict>") {
		t.Fatalf("<dict> 与 </dict> 数量不匹配: %d vs %d",
			strings.Count(s, "<dict>"), strings.Count(s, "</dict>"))
	}

	// 6) IKEv2 认证方式必须完整。
	//    历史 bug: 缺少 ExtendedAuthEnabled=true 时, iOS 不套用 EAP 字典里内嵌的
	//    账号密码, 而在安装/连接时弹出「输入共享密钥」输入框 —— 用户会觉得密码没配好。
	if !strings.Contains(s, "<key>ExtendedAuthEnabled</key>") {
		t.Fatal("IKEv2 payload 缺少 ExtendedAuthEnabled: iOS 将弹出「输入共享密钥」而非使用 EAP 账号密码")
	}
	if !strings.Contains(s, "<true/>") {
		t.Fatal("ExtendedAuthEnabled 未置为 true")
	}
	if strings.Contains(s, "<key>SharedSecret</key>") {
		t.Fatal("不应存在 SharedSecret: 这会强制 iOS 索要预共享密钥, 与 EAP-MSCHAPv2 冲突")
	}
	//    历史 bug 2: 账号密码写在 EAP 子字典的 Username/Password 里。EAP dict 的合法键
	//    只有 NumberOfAuthenticationAttempts / TTLSInnerAuthentication / OuterIdentity,
	//    其余一律忽略 —— Apple 拿不到凭据, 于是安装描述文件时反向弹出「输入用户名和密码」。
	//    正确位置是 IKEv2 dict 下的 AuthName / AuthPassword。
	if !strings.Contains(s, "<key>AuthName</key>") {
		t.Fatal("IKEv2 payload 缺少 AuthName: iOS 会在安装时弹「输入用户名和密码」")
	}
	if !strings.Contains(s, "<key>AuthPassword</key>") {
		t.Fatal("IKEv2 payload 缺少 AuthPassword: iOS 会在安装时弹「输入用户名和密码」")
	}
	if !strings.Contains(s, "<key>PromptForPassword</key>") {
		t.Fatal("缺少 PromptForPassword=false: iOS 可能绕过内嵌凭据去弹窗索要密码")
	}
	// AuthName/AuthPassword 必须位于 <key>IKEv2</key> 之后(即 IKEv2 dict 内部),
	// 放在 payload 顶层 Apple 不认。
	iIKEv2 := strings.Index(s, "<key>IKEv2</key>")
	iAuthName := strings.Index(s, "<key>AuthName</key>")
	if iIKEv2 < 0 || iAuthName < 0 || iAuthName < iIKEv2 {
		t.Fatalf("AuthName 必须位于 IKEv2 dict 内部: idx(IKEv2)=%d idx(AuthName)=%d", iIKEv2, iAuthName)
	}
	if strings.Contains(s, "<key>Username</key>") {
		t.Fatal("不应再有 EAP.Username: 该键名 Apple 不识别, 会被忽略")
	}
	// 反向验证: VPN payload 不得再绑定 CA(PayloadCertificateUUID=None), 与参考实现
	// wloc8 一致。去掉绑定后 IKEv2 服务器证书校验改走系统信任库, 需要 CA 完全信任。
	if strings.Contains(s, "PayloadCertificateUUID") {
		t.Fatal("VPN payload 不应再含 PayloadCertificateUUID: 应改为无关联(None)")
	}
}

// TestGenCAReuse 验证 -reuse 幂等性: 重新生成 mobileconfig 时不得推翻已有 CA/叶子证书。
// CA 一旦更换, iPhone 上已信任的旧根证书失效、strongswan 服务端证书也要重新导入,
// 因此「只是 profile 内容改了」的场景必须复用。
func TestGenCAReuse(t *testing.T) {
	dir := t.TempDir()
	run := func(extra ...string) {
		os.Args = append([]string{"wlocop", "-out", dir, "-www", dir,
			"-domains", "gs-loc.apple.com,gs-loc-cn.apple.com"}, extra...)
		runGenCA()
	}
	run()
	ca1, err := os.ReadFile(dir + "/ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	leaf1, err := os.ReadFile(dir + "/gs-loc.apple.com.crt")
	if err != nil {
		t.Fatal(err)
	}

	run("-reuse")
	ca2, _ := os.ReadFile(dir + "/ca.crt")
	leaf2, _ := os.ReadFile(dir + "/gs-loc.apple.com.crt")

	if string(ca1) != string(ca2) {
		t.Fatal("-reuse 未复用 CA: 证书被重新签发了")
	}
	if string(leaf1) != string(leaf2) {
		t.Fatal("-reuse 未复用叶子证书")
	}

	// 复用后 mobileconfig 必须是按新模板重新生成的
	mc, err := os.ReadFile(dir + "/wlocop-ca.mobileconfig")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mc), "<key>ExtendedAuthEnabled</key>") {
		t.Fatal("-reuse 生成的 mobileconfig 缺少 ExtendedAuthEnabled")
	}
}

// TestGenCAAutoHealLeafValidity 验证「自动修复」能力:
// 磁盘上若存在一张违反 iOS 825 天上限的叶子证书, 重新运行 genca 必须
//   - 保留同一把 CA (否则 iPhone 要重装描述文件)
//   - 重签一张合规的叶子证书
// 这条规则踩过一次: 超期证书会让 iOS 收完 ServerHello 直接断链且【不发 alert】,
// 服务端只剩一个 EOF, 极其难排查。
func TestGenCAAutoHealLeafValidity(t *testing.T) {
	dir := t.TempDir()

	// 先正常生成一套
	os.Args = []string{"wlocop", "-out", dir, "-www", dir, "-leaf-days", "800"}
	runGenCA()
	caBefore, _ := os.ReadFile(dir + "/ca.crt")

	// 直接调用底层签发一张"旧的、超期的"叶子, 绕过 -leaf-days 的入参校验
	_, caCert, caKey, err := loadExistingCertKey(dir+"/ca.crt", dir+"/ca.key")
	if err != nil {
		t.Fatal(err)
	}
	badDER, badKey, err := newLeafCert(caCert, caKey, "gs-loc.apple.com",
		[]string{"gs-loc.apple.com", "gs-loc-cn.apple.com"}, nil,
		time.Now().AddDate(5, 0, 0)) // 5 年, 远超 825 天
	if err != nil {
		t.Fatal(err)
	}
	writePEM(dir+"/gs-loc.apple.com.crt", "CERTIFICATE", badDER)
	writePEM(dir+"/gs-loc.apple.com.key", "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(badKey))
	leafBad, _ := os.ReadFile(dir + "/gs-loc.apple.com.crt")

	// 再跑一次: 应该自动重签叶子, 且不动 CA
	os.Args = []string{"wlocop", "-out", dir, "-www", dir, "-leaf-days", "800"}
	runGenCA()

	caAfter, _ := os.ReadFile(dir + "/ca.crt")
	leafAfter, _ := os.ReadFile(dir + "/gs-loc.apple.com.crt")

	if string(caBefore) != string(caAfter) {
		t.Fatal("自动修复叶子时不应更换 CA —— 否则 iPhone 必须重装描述文件")
	}
	if string(leafBad) == string(leafAfter) {
		t.Fatal("超期叶子证书未被自动重签")
	}

	// 重签后必须真的合规
	_, good, _, err := loadExistingCertKey(dir+"/gs-loc.apple.com.crt", dir+"/gs-loc.apple.com.key")
	if err != nil {
		t.Fatal(err)
	}
	if _, caCert2, _, _ := loadExistingCertKey(dir+"/ca.crt", dir+"/ca.key"); caCert2 != nil {
		// 校验新叶子由同一把 CA 签发
		pool := x509.NewCertPool()
		pool.AddCert(caCert2)
		if _, err := good.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			t.Fatalf("新叶子证书未通过 CA 校验: %v", err)
		}
	}
}

// TestCheckLeafCompliance 验证 iOS 硬性合规检查本身有效。
func TestCheckLeafCompliance(t *testing.T) {
	_, caCert, caKey, err := newCAKeyPair(time.Now().AddDate(10, 0, 0))
	if err != nil {
		t.Fatal(err)
	}

	// 合规: 800 天
	okDER, _, err := newLeafCert(caCert, caKey, "gs-loc.apple.com",
		[]string{"gs-loc.apple.com"}, nil, time.Now().AddDate(0, 0, 800))
	if err != nil {
		t.Fatal(err)
	}
	okCert, _ := x509.ParseCertificate(okDER)
	if err := checkLeafCompliance(okCert, []string{"gs-loc.apple.com"}, nil); err != nil {
		t.Fatalf("800 天的证书应合规: %v", err)
	}

	// 不合规: 超过 825 天 —— 这正是那次"收完证书就断链、只留 EOF"的根因
	badDER, _, _ := newLeafCert(caCert, caKey, "gs-loc.apple.com",
		[]string{"gs-loc.apple.com"}, nil, time.Now().AddDate(0, 0, 1826))
	badCert, _ := x509.ParseCertificate(badDER)
	err = checkLeafCompliance(badCert, []string{"gs-loc.apple.com"}, nil)
	if err == nil || !strings.Contains(err.Error(), "超过 iOS 上限") {
		t.Fatalf("超过 825 天的证书必须被判为不合规, 实得: %v", err)
	}

	// 不合规: SAN 缺域名
	if err := checkLeafCompliance(okCert, []string{"gs-loc.apple.com", "gs-loc-cn.apple.com"}, nil); err == nil {
		t.Fatal("SAN 缺少 gs-loc-cn.apple.com 却判定合规")
	}

	// 不合规: SAN 缺 IKEv2 需要的 IP
	ip := net.ParseIP("192.168.5.2")
	if err := checkLeafCompliance(okCert, []string{"gs-loc.apple.com"}, []net.IP{ip}); err == nil {
		t.Fatal("SAN 缺少 IP 却判定合规 (IKEv2 会连不上)")
	}
}

// TestSelectPageProtocol 验证选点页协议: save/query/clear + /wloc-ui 同源托管
func TestSelectPageProtocol(t *testing.T) {
	st := newStore(t.TempDir() + "/settings.json")
	h := newHandler(st, &http.Client{})
	srv := httptest.NewServer(h)
	defer srv.Close()

	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// 初始未设置 -> query 应 success=false
	_, body := get("/wloc-settings/save?action=query")
	if !strings.Contains(body, `"success":false`) {
		t.Fatalf("初始 query 应为 success=false, 实得 %s", body)
	}

	// save
	code, body := get("/wloc-settings/save?lat=39.9042&lon=116.4074&acc=25")
	if code != 200 || !strings.Contains(body, `"success":true`) {
		t.Fatalf("save 失败: %d %s", code, body)
	}

	// query 应返回保存的坐标
	_, body = get("/wloc-settings/save?action=query")
	if !strings.Contains(body, `"success":true`) ||
		!strings.Contains(body, "39.9042") || !strings.Contains(body, "116.4074") {
		t.Fatalf("query 未返回坐标: %s", body)
	}

	// 兼容原前端 acc 别名 (用 accuracy 也行, 这里测 acc)
	_, body = get("/wloc-settings/save?lat=31.2304&lon=121.4737&acc=50")
	if !strings.Contains(body, `"success":true`) {
		t.Fatalf("save(acc) 失败: %s", body)
	}
	_, body = get("/wloc-settings/save?action=query")
	if !strings.Contains(body, "121.4737") {
		t.Fatalf("acc 别名未生效: %s", body)
	}

	// clear
	_, body = get("/wloc-settings/save?action=clear")
	if !strings.Contains(body, `"success":true`) {
		t.Fatalf("clear 失败: %s", body)
	}
	_, body = get("/wloc-settings/save?action=query")
	if !strings.Contains(body, `"success":false`) {
		t.Fatalf("clear 后 query 应 success=false: %s", body)
	}

	// /wloc-ui 选点页同源托管, 含 SAVE_API 端点引用
	code, body = get("/wloc-ui/")
	if code != 200 || !strings.Contains(body, "gs-loc.apple.com/wloc-settings/save") {
		t.Fatalf("/wloc-ui 异常: %d len=%d", code, len(body))
	}
	// /wloc-ui 应 301 重定向到 /wloc-ui/ (用不跟随重定向的 client 校验)
	redirClient := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := redirClient.Get(srv.URL + "/wloc-ui")
	if err != nil {
		t.Fatalf("GET /wloc-ui: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 301 || resp.Header.Get("Location") != "/wloc-ui/" {
		t.Fatalf("/wloc-ui 应 301 -> /wloc-ui/, 实得 %d loc=%s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// TestRewriteWLocField22 复现并验证「真实 AP 坐标数据库响应」的修复:
// Apple 的 /clls/wloc 返回两种定位容器, 都含真实经纬度, iOS 都拿来做三角定位:
//   - field 2  = WifiDevice, 内部 field 2 = Location   (旧版只处理这个)
//   - field 22 = AP 记录,    内部 field 5 = Location   (旧版漏掉 => 真实坐标透传泄漏)
// 修复后两种都必须改写, 且采用平移策略 (质心移到假坐标), 保留 AP 相对几何。
func TestRewriteWLocField22(t *testing.T) {
	mkAP := func(lat, lon int64) []byte {
		loc := makeLocationBytes(lat, lon, 25) // field1/2/3/4
		var ap []byte
		ap = append(ap, writeVarint(uint64(5)<<3|2)...) // field5 = Location
		ap = append(ap, writeVarint(uint64(len(loc)))...)
		ap = append(ap, loc...)
		ap = append(ap, writeVarint(uint64(1)<<3|0)...) // field1 = AP 标识(不可改写)
		ap = append(ap, writeVarint(460)...)
		return ap
	}
	// 两个真实 AP: 真实质心约 (29.509362, 120.874466)
	ap1 := mkAP(int64(math.Round(29.511890*1e8)), int64(math.Round(120.862656*1e8)))
	ap2 := mkAP(int64(math.Round(29.506834*1e8)), int64(math.Round(120.886276*1e8)))
	var pb []byte
	for _, ap := range [][]byte{ap1, ap2} {
		pb = append(pb, writeVarint(uint64(22)<<3|2)...) // field22 = AP 记录 (repeated)
		pb = append(pb, writeVarint(uint64(len(ap)))...)
		pb = append(pb, ap...)
	}

	out, changed, err := rewriteWLoc(pb, 31.2304, 121.4737, 4, 8, 10) // 上海
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("field22 响应应被改写 (changed=true)")
	}

	fields, err := parseFields(out)
	if err != nil {
		t.Fatal(err)
	}
	var lats, lons []int64
	for _, f := range fields {
		if f.no != 22 || f.wt != 2 {
			continue
		}
		inner, err := innerData(f.content)
		if err != nil {
			t.Fatal(err)
		}
		cf, err := parseFields(inner)
		if err != nil {
			t.Fatal(err)
		}
		// AP 标识 field1=460 必须原样保留 (不动非定位字段)
		v1, ok1 := findVarint(cf, 1)
		if !ok1 || v1 != 460 {
			t.Fatalf("AP field1 标识被改/丢失: got %d", v1)
		}
		locMsg, ok := findFieldMsg(cf, 5)
		if !ok {
			t.Fatal("AP 缺少 field5 Location")
		}
		lf, err := parseFields(locMsg)
		if err != nil {
			t.Fatal(err)
		}
		vLat, ok2 := findVarint(lf, 1)
		vLon, ok3 := findVarint(lf, 2)
		if !ok2 || !ok3 {
			t.Fatal("Location 缺 lat/lon")
		}
		lats = append(lats, int64(vLat))
		lons = append(lons, int64(vLon))
	}
	if len(lats) != 2 {
		t.Fatalf("期望 2 个 AP, 实得 %d", len(lats))
	}
	// 质心必须平移到假坐标 (31.2304, 121.4737)
	cLat := float64(lats[0]+lats[1]) / 2 / 1e8
	cLon := float64(lons[0]+lons[1]) / 2 / 1e8
	if math.Abs(cLat-31.2304) > 1e-6 {
		t.Errorf("平移后质心 lat=%v, 期望 31.2304", cLat)
	}
	if math.Abs(cLon-121.4737) > 1e-6 {
		t.Errorf("平移后质心 lon=%v, 期望 121.4737", cLon)
	}
	// 每个 AP 与质心的相对偏移应等于改写前 (相对几何保留)
	// 改写前: ap1-realLat - centerReal = 2951189000 - 2950936200 = +252800
	if math.Abs(float64(lats[0])-3123040000-252800) > 1 {
		t.Errorf("AP1 相对偏移未保留: lat=%d", lats[0])
	}
}
