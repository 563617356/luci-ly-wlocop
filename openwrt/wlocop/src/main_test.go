package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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
	start := findProtobufStart(b)
	if start < 0 {
		return 0, false
	}
	fields, err := parseProtobuf(b[start:])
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

// TestPatchWlocWithFrameHeader 验证带二进制帧头的 WLOC 响应能被自动跳过帧头并改写坐标。
// 复现: 日志中 122 字节响应以 12 字节帧头 (00 01 00 00 00 03 00 00 56 dd 12 34) 开头,
// 旧逻辑从 0 解析即抛 "invalid protobuf field 0 at 0"; 新逻辑应跳过帧头成功改写。
func TestPatchWlocWithFrameHeader(t *testing.T) {
	frameHeader := []byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x56, 0xdd, 0x12, 0x34}
	inner := buildFakeWloc(31.2304, 121.4737, 25) // 上海
	resp := append(append([]byte{}, frameHeader...), inner...)

	patched, changed, err := patchWloc(resp, 39.9042, 116.4074, 25)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("带帧头响应应被改写 (changed=true)")
	}

	// 改写后的坐标应是目标值
	lat, ok := fieldValue(patched, 1)
	if !ok || math.Abs(float64(lat)/1e8-39.9042) > 1e-7 {
		t.Fatalf("带帧头 lat 改写错误: %v", float64(lat)/1e8)
	}
	lon, ok := fieldValue(patched, 2)
	if !ok || math.Abs(float64(lon)/1e8-116.4074) > 1e-7 {
		t.Fatalf("带帧头 lon 改写错误: %v", float64(lon)/1e8)
	}

	// 帧头必须原样保留在输出前部
	if len(patched) < len(frameHeader) || !bytes.Equal(patched[:len(frameHeader)], frameHeader) {
		t.Fatal("帧头未被原样保留")
	}

	// 非坐标类带帧头响应应透传且不报错 (对应日志里那些无害的扫描数据响应)
	innerNonLoc := encodeField(7, 0, 123)
	resp2 := append(append([]byte{}, frameHeader...), innerNonLoc...)
	same, changed2, err2 := patchWloc(resp2, 1, 2, 25)
	if err2 != nil {
		t.Fatalf("非坐标带帧头响应不应报错: %v", err2)
	}
	if changed2 {
		t.Fatal("非坐标带帧头响应不应改写")
	}
	if !bytes.Equal(same, resp2) {
		t.Fatal("非坐标带帧头响应应原样透传")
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
}

// TestSelectPageProtocol 验证选点页协议: save/query/clear + /wloc-ui 同源托管
func TestSelectPageProtocol(t *testing.T) {
	st := newStore(t.TempDir() + "/settings.json")
	h := newHandler(st, &http.Client{})
	srv := httptest.NewServer(h)
	defer srv.Close()

	// 不跟随重定向, 以便断言 301 等跳转状态码
	noRedirect := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	get := func(path string) (int, string) {
		resp, err := noRedirect.Get(srv.URL + path)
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
	// /wloc-ui 重定向
	code, _ = get("/wloc-ui")
	if code != 301 {
		t.Fatalf("/wloc-ui 应 301 重定向, 实得 %d", code)
	}
}
