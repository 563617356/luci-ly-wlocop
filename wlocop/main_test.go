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

// 构造假 WLOC 响应: field1=lat field2=lon field3=acc (varint), field9 透传
func buildFakeWloc(lat, lon float64, acc int) []byte {
	parts := [][]byte{
		encodeField(1, 0, uint64(math.Round(lat*1e8))),
		encodeField(2, 0, uint64(math.Round(lon*1e8))),
		encodeField(3, 0, uint64(acc)),
		// field9 = wire type 2 (length-delimited) 透传: tag + length + payload
		append(append(writeVarint(9<<3|2), writeVarint(3)...), 0xAA, 0xBB, 0xCC),
	}
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func fieldValue(b []byte, no int) (uint64, bool) {
	fields, err := parseProtobuf(b)
	if err != nil {
		return 0, false
	}
	for _, f := range fields {
		if f.fieldNo == no && f.wireType == 0 {
			return f.value, true
		}
	}
	return 0, false
}

func TestPatchWloc(t *testing.T) {
	orig := buildFakeWloc(31.2304, 121.4737, 25) // 上海

	patched, changed, err := patchWloc(orig, 39.9042, 116.4074, 25)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected changed=true")
	}

	lat, ok := fieldValue(patched, 1)
	if !ok || math.Abs(float64(lat)/1e8-39.9042) > 1e-7 {
		t.Fatalf("lat 改写错误: %v", float64(lat)/1e8)
	}
	lon, ok := fieldValue(patched, 2)
	if !ok || math.Abs(float64(lon)/1e8-116.4074) > 1e-7 {
		t.Fatalf("lon 改写错误: %v", float64(lon)/1e8)
	}
	acc, _ := fieldValue(patched, 3)
	if acc != 25 {
		t.Fatalf("acc 错误: %d", acc)
	}

	// 透传字段 field9 应保留
	fields, _ := parseProtobuf(patched)
	var passthrough []byte
	for _, f := range fields {
		if f.fieldNo == 9 {
			passthrough = f.raw
		}
	}
	if len(passthrough) == 0 || passthrough[len(passthrough)-1] != 0xCC {
		t.Fatal("field9 透传失败")
	}

	// 反向: 改回上海, 应与原坐标一致
	back, _, _ := patchWloc(patched, 31.2304, 121.4737, 25)
	latB, _ := fieldValue(back, 1)
	lonB, _ := fieldValue(back, 2)
	if math.Abs(float64(latB)/1e8-31.2304) > 1e-7 || math.Abs(float64(lonB)/1e8-121.4737) > 1e-7 {
		t.Fatal("反向改写不一致")
	}

	// 非坐标响应应原样返回
	nonLoc := encodeField(7, 0, 123)
	same, changed2, _ := patchWloc(nonLoc, 1, 2, 25)
	if changed2 || string(same) != string(nonLoc) {
		t.Fatal("非坐标响应不应改写")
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
