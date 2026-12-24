package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ===================== 2.0 基础组件测试（CVE-2026-114015 畸形叶 / SNI / 扰动） =====================

func TestGenerateAttackerMalformedLeaf(t *testing.T) {
	cert, err := generateAttacker(false)
	if err != nil {
		t.Fatalf("generateAttacker(false): %v", err)
	}
	leaf := cert.Certificate[0]
	if _, err := x509.ParseCertificate(leaf); err == nil {
		t.Fatal("畸形叶证书不应能被完整 X.509 解析")
	}
	// 外层 SEQUENCE 内只应有一个元素（TBSCertificate）
	var outer asn1.RawValue
	rest, err := asn1.Unmarshal(leaf, &outer)
	if err != nil || len(rest) != 0 || outer.Tag != 16 || !outer.IsCompound {
		t.Fatalf("畸形叶外层结构异常: rest=%d err=%v", len(rest), err)
	}
	var tbs asn1.RawValue
	rest2, err := asn1.Unmarshal(outer.Bytes, &tbs)
	if err != nil || len(rest2) != 0 || tbs.Tag != 16 {
		t.Fatalf("畸形叶应只含单个 TBSCertificate: rest=%d err=%v", len(rest2), err)
	}

	// 对照模式：正常可解析的自签证书
	ctrl, err := generateAttacker(true)
	if err != nil {
		t.Fatalf("generateAttacker(true): %v", err)
	}
	if _, err := x509.ParseCertificate(ctrl.Certificate[0]); err != nil {
		t.Fatalf("对照组证书应可解析: %v", err)
	}
}

func TestJitterCoord(t *testing.T) {
	lat, lon, dist := jitterCoord(39.9042, 116.4074, 0)
	if lat != 39.9042 || lon != 116.4074 || dist != 0 {
		t.Fatalf("radius=0 应原样返回: %v %v %v", lat, lon, dist)
	}
	const radius = 500.0
	moved := false
	for i := 0; i < 200; i++ {
		jlat, jlon, d := jitterCoord(39.9042, 116.4074, radius)
		if d < 0 || d > radius+1e-6 {
			t.Fatalf("扰动距离超出半径: %v", d)
		}
		dd := haversineMeters(RoutePoint{Lat: 39.9042, Lon: 116.4074}, RoutePoint{Lat: jlat, Lon: jlon})
		if dd > radius+1 {
			t.Fatalf("扰动后坐标距离 %v 超过半径 %v", dd, radius)
		}
		if dd > 1 {
			moved = true
		}
	}
	if !moved {
		t.Fatal("radius>0 时 200 次采样全部原地不动，扰动未生效")
	}
}

func TestInterceptHosts(t *testing.T) {
	if len(defaultInterceptHosts) != 5 {
		t.Fatalf("应拦截 5 个域名, 实得 %d", len(defaultInterceptHosts))
	}
	e := &mitmEngine{intercept: map[string]bool{}}
	for _, h := range defaultInterceptHosts {
		e.intercept[normalizeHost(h)] = true
	}
	for _, h := range []string{
		"gs-loc.apple.com", "gs-loc-cn.apple.com", "gsp-ssl.ls.apple.com",
		"bluedot.is.autonavi.com", "bluedot.is.autonavi.com.gds.alibabadns.com",
	} {
		if !e.isInterceptHost(h) {
			t.Fatalf("未命中拦截域名: %s", h)
		}
	}
	if e.isInterceptHost("example.com") {
		t.Fatal("example.com 不应被拦截")
	}
	if !e.isRelocRequest("gs-loc.apple.com", "/clls/wloc") {
		t.Fatal("/clls/wloc 应命中改写")
	}
	if e.isRelocRequest("bluedot.is.autonavi.com", "/other") {
		t.Fatal("非 /clls/wloc 路径不应改写")
	}
	if !isLocalPath("gs-loc.apple.com", "/wloc-settings/save") ||
		!isLocalPath("gs-loc.apple.com", "/reloc-settings/save") ||
		!isLocalPath("gs-loc.apple.com", "/wloc-ui/") {
		t.Fatal("本地应答路径判定错误")
	}
	if isLocalPath("gsp-ssl.ls.apple.com", "/wloc-settings/save") {
		t.Fatal("非 gs-loc 主机不应在 MITM 链路上应答设置 API")
	}
}

func TestReadClientHelloSNI(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c2.Close()
	go func() {
		tc := tls.Client(c1, &tls.Config{ServerName: "gs-loc-cn.apple.com", InsecureSkipVerify: true})
		_ = tc.Handshake()
		c1.Close()
	}()
	_ = c2.SetReadDeadline(time.Now().Add(3 * time.Second))
	raw, sni, err := readClientHello(c2)
	if err != nil {
		t.Fatalf("readClientHello: %v", err)
	}
	if sni != "gs-loc-cn.apple.com" {
		t.Fatalf("SNI = %q", sni)
	}
	if len(raw) < 5 || raw[0] != 0x16 {
		t.Fatalf("原始 ClientHello 记录头异常: %x", raw[:min(5, len(raw))])
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ===================== MITM 端到端测试（假源站 + 假上游拨号） =====================

type originRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (o *originRecorder) add(p string) {
	o.mu.Lock()
	o.paths = append(o.paths, p)
	o.mu.Unlock()
}

func (o *originRecorder) contains(sub string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, p := range o.paths {
		if strings.Contains(p, sub) {
			return true
		}
	}
	return false
}

type mitmTestEnv struct {
	engine     *mitmEngine
	store      *store
	origin     *httptest.Server
	recorder   *originRecorder
	tlsAddr    string
	proxyAddr  string
	originBody []byte // 原始 gzip 响应（真实坐标 31.2304/121.4737）
}

func newMitmTestEnv(t *testing.T, control bool) *mitmTestEnv {
	t.Helper()
	rec := &originRecorder{}
	// 真实坐标的 WLOC 响应：gzip(envelope 0x01 + protobuf)
	realLoc := makeLocationBytes(int64(math.Round(31.2304*1e8)), int64(math.Round(121.4737*1e8)), 25)
	wd := makeWifiDeviceBytes("aa:bb:cc:dd:ee:ff", realLoc)
	pb := makeAppleWLocBytes(wd)
	envBody := wrapEnvelope([]byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, byte(len(pb) >> 8), byte(len(pb) & 0xff)}, pb)
	gzBody, err := gzipData(envBody)
	if err != nil {
		t.Fatal(err)
	}

	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r.URL.Path)
		switch r.URL.Path {
		case "/clls/wloc":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzBody)
		case "/other":
			_, _ = w.Write([]byte("origin-other"))
		default:
			_, _ = w.Write([]byte("origin-default"))
		}
	}))
	t.Cleanup(origin.Close)
	originAddr := strings.TrimPrefix(origin.URL, "https://")

	dir := t.TempDir()
	st := newStore(filepath.Join(dir, "settings.json"))
	st.set(22.75, 114.25, 30, 480, 10, 0)
	routes := newRouteStore(filepath.Join(dir, "route.json"))

	// 测试拨号：所有目标都落到假源站（模拟「上游 DNS 解析到真实源站」）
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := &net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, network, originAddr)
	}
	eng, err := newMitmEngine(mitmConfig{
		// Go 的 TLS 客户端无法解析畸形叶证书（正是 CVE 绕过依赖点），
		// 因此 Go 侧端到端测试用 control=true 的可解析叶跑通同一条改写链路；
		// 畸形叶本身由 TestGenerateAttackerMalformedLeaf / TestMalformedLeafRejected 验证。
		control: control,
		lanIP:   "127.0.0.1",
		dial:    dial,
		logger:  log.New(io.Discard, "", 0),
	}, st, routes)
	if err != nil {
		t.Fatalf("newMitmEngine: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go eng.serveListener(ln)

	pLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pLn.Close() })
	go eng.serveProxyListener(pLn)

	return &mitmTestEnv{
		engine:     eng,
		store:      st,
		origin:     origin,
		recorder:   rec,
		tlsAddr:    ln.Addr().String(),
		proxyAddr:  pLn.Addr().String(),
		originBody: gzBody,
	}
}

// doTLSRequest 直连 TLS 拦截监听（模拟 dnsmasq 劫持后的 iPhone），发一个 HTTP/1.1 请求。
func doTLSRequest(t *testing.T, addr, sni, method, path, body string) (*http.Response, []byte, []*x509.Certificate) {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         sni,
		NextProtos:         []string{"http/1.1"},
	})
	if err != nil {
		t.Fatalf("TLS 连接 %s (SNI %s): %v", addr, sni, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	peers := conn.ConnectionState().PeerCertificates

	reqStr := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s",
		method, path, sni, len(body), body)
	if _, err := conn.Write([]byte(reqStr)); err != nil {
		t.Fatalf("写请求: %v", err)
	}
	br := bufio.NewReader(conn)
	req, _ := http.NewRequest(method, "https://"+sni+path, nil)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatalf("读响应 %s: %v", path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, b, peers
}

func TestMitmEndToEnd(t *testing.T) {
	env := newMitmTestEnv(t, true)

	// 1) 畸形叶 MITM 握手成功；证书链 = [畸形叶, 源站真实证书链...]
	_, _, peers := doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "GET", "/other", "")
	if len(peers) < 2 {
		t.Fatalf("TLS 链长度 = %d, 期望至少 2 (畸形叶 + 源站证书)", len(peers))
	}
	if peers[0].Subject.CommonName != "wlocop CVE-2026-114015 attacker" {
		t.Fatalf("cert[0] CN = %q", peers[0].Subject.CommonName)
	}
	if peers[1].Subject.CommonName == peers[0].Subject.CommonName {
		t.Fatal("cert[1] 应为真实源站证书")
	}

	// 2) 非 /clls/wloc 路径原样透传
	resp, body, _ := doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "GET", "/other", "")
	if resp.StatusCode != 200 || string(body) != "origin-other" {
		t.Fatalf("GET /other => %d %q", resp.StatusCode, body)
	}

	// 3) /clls/wloc 响应坐标改写为保存值
	resp, body, _ = doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "POST", "/clls/wloc", "x")
	if resp.StatusCode != 200 {
		t.Fatalf("POST /clls/wloc => %d", resp.StatusCode)
	}
	plain := body
	if isGzipBytes(body) {
		var err error
		plain, err = gunzipData(body)
		if err != nil {
			t.Fatalf("响应 gzip 解压失败: %v", err)
		}
	}
	lat, lon, acc, passthrough, ok := inspectLoc(plain)
	if !ok {
		t.Fatal("改写后响应取不到 location")
	}
	if math.Abs(float64(lat)/1e8-22.75) > 1e-7 || math.Abs(float64(lon)/1e8-114.25) > 1e-7 {
		t.Fatalf("改写坐标错误: lat=%v lon=%v", float64(lat)/1e8, float64(lon)/1e8)
	}
	if acc != 30 {
		t.Fatalf("水平精度应为 30, 实得 %d", acc)
	}
	if !passthrough {
		t.Fatal("透传字段 field4 丢失")
	}

	// 4) 经 MITM 访问 gs-loc 上的 /wloc-settings/save：本地应答，不转发源站
	resp, body, _ = doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "GET", "/wloc-settings/save?action=query", "")
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"success":true`)) || !bytes.Contains(body, []byte(`"randomRadius"`)) {
		t.Fatalf("MITM 设置查询失败: %d %s", resp.StatusCode, body)
	}
	if env.recorder.contains("wloc-settings") {
		t.Fatal("设置 API 请求不应转发到源站")
	}

	// 5) 兼容别名 /reloc-settings/save（来源于 CVE-2026-114015 公开 PoC） + randomRadius 设置/查询/清除
	_, body, _ = doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "GET", "/reloc-settings/save?lon=113.94114&lat=22.544577&acc=25&randomRadius=300", "")
	var d map[string]any
	if err := json.Unmarshal(body, &d); err != nil || d["success"] != true {
		t.Fatalf("reloc-settings 保存失败: %s", body)
	}
	s := env.store.get()
	if s.RandomRadius != 300 || s.Latitude != 22.544577 || s.Longitude != 113.94114 {
		t.Fatalf("store 未更新: %+v", s)
	}
	// 随机扰动生效：多次请求的改写坐标应在 300m 内且不总等于目标点
	moved := false
	for i := 0; i < 20; i++ {
		_, b, _ := doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "POST", "/clls/wloc", "x")
		p := b
		if isGzipBytes(b) {
			p, _ = gunzipData(b)
		}
		la, lo, _, _, ok := inspectLoc(p)
		if !ok {
			t.Fatal("扰动后取不到 location")
		}
		dist := haversineMeters(RoutePoint{Lat: 22.544577, Lon: 113.94114},
			RoutePoint{Lat: float64(la) / 1e8, Lon: float64(lo) / 1e8})
		if dist > 300+1 {
			t.Fatalf("扰动距离 %v 超过半径 300", dist)
		}
		if dist > 0.5 {
			moved = true
		}
	}
	if !moved {
		t.Fatal("randomRadius 生效时 20 次请求坐标都未偏移")
	}

	// 6) clear 后恢复透传（原始 gzip 响应原样返回）
	_, body, _ = doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "GET", "/wloc-settings/save?action=clear", "")
	if !bytes.Contains(body, []byte(`"success":true`)) {
		t.Fatalf("clear 失败: %s", body)
	}
	resp, body, _ = doTLSRequest(t, env.tlsAddr, "gs-loc.apple.com", "POST", "/clls/wloc", "x")
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("clear 后应透传原 gzip 响应, Content-Encoding=%q", resp.Header.Get("Content-Encoding"))
	}
	plain, err := gunzipData(body)
	if err != nil {
		t.Fatalf("透传响应解压失败: %v", err)
	}
	lat, lon, _, _, ok = inspectLoc(plain)
	if !ok || math.Abs(float64(lat)/1e8-31.2304) > 1e-7 || math.Abs(float64(lon)/1e8-121.4737) > 1e-7 {
		t.Fatalf("clear 后应透传真实坐标, 实得 lat=%v lon=%v", float64(lat)/1e8, float64(lon)/1e8)
	}

	// 7) 非拦截域名按 SNI 直通源站（SNI 透传）
	resp, body, _ = doTLSRequest(t, env.tlsAddr, "example.test", "GET", "/other", "")
	if resp.StatusCode != 200 || string(body) != "origin-other" {
		t.Fatalf("SNI 直通失败: %d %q", resp.StatusCode, body)
	}
}

func TestProxyEndToEnd(t *testing.T) {
	env := newMitmTestEnv(t, true)

	// CONNECT 拦截域名：代理返回 200 后进入畸形叶 MITM
	raw, err := net.Dial("tcp", env.proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(raw, "CONNECT gs-loc.apple.com:443 HTTP/1.1\r\nHost: gs-loc.apple.com:443\r\n\r\n")
	br := bufio.NewReader(raw)
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "200") {
		t.Fatalf("CONNECT 响应异常: %q err=%v", line, err)
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("读 CONNECT 头: %v", err)
		}
		if l == "\r\n" {
			break
		}
	}
	tc := tls.Client(&prefixConn{Conn: raw, prefix: nil}, &tls.Config{InsecureSkipVerify: true, ServerName: "gs-loc.apple.com", NextProtos: []string{"http/1.1"}})
	// br.Buffered() 可能已预读，需按实际剩余字节回放
	if n := br.Buffered(); n > 0 {
		pfx := make([]byte, n)
		_, _ = io.ReadFull(br, pfx)
		tc = tls.Client(&prefixConn{Conn: raw, prefix: pfx}, &tls.Config{InsecureSkipVerify: true, ServerName: "gs-loc.apple.com", NextProtos: []string{"http/1.1"}})
	}
	if err := tc.Handshake(); err != nil {
		t.Fatalf("经代理 TLS 握手失败: %v", err)
	}
	peers := tc.ConnectionState().PeerCertificates
	if len(peers) < 2 || peers[0].Subject.CommonName != "wlocop CVE-2026-114015 attacker" {
		t.Fatalf("经代理证书链异常: len=%d", len(peers))
	}
	if _, err := io.WriteString(tc, "GET /wloc-settings/save?action=query HTTP/1.1\r\nHost: gs-loc.apple.com\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatalf("写请求: %v", err)
	}
	req, _ := http.NewRequest("GET", "https://gs-loc.apple.com/wloc-settings/save?action=query", nil)
	resp, err := http.ReadResponse(bufio.NewReader(tc), req)
	if err != nil {
		t.Fatalf("读响应: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	tc.Close()
	if resp.StatusCode != 200 || !bytes.Contains(b, []byte(`"success":true`)) {
		t.Fatalf("经代理设置查询失败: %d %s", resp.StatusCode, b)
	}

	// CONNECT 非拦截域名：直通隧道（dial 指向假源站，TLS 握手到源站证书）
	raw2, err := net.Dial("tcp", env.proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw2.Close()
	_ = raw2.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(raw2, "CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n")
	br2 := bufio.NewReader(raw2)
	if line, err := br2.ReadString('\n'); err != nil || !strings.Contains(line, "200") {
		t.Fatalf("CONNECT 非拦截域名响应异常: %q err=%v", line, err)
	}
	for {
		l, err := br2.ReadString('\n')
		if err != nil {
			t.Fatalf("读 CONNECT 头: %v", err)
		}
		if l == "\r\n" {
			break
		}
	}
	inner := net.Conn(raw2)
	if n := br2.Buffered(); n > 0 {
		pfx := make([]byte, n)
		_, _ = io.ReadFull(br2, pfx)
		inner = &prefixConn{Conn: raw2, prefix: pfx}
	}
	tc2 := tls.Client(inner, &tls.Config{InsecureSkipVerify: true, ServerName: "example.test"})
	if err := tc2.Handshake(); err != nil {
		t.Fatalf("非拦截域名隧道握手失败: %v", err)
	}
	tc2.Close()
}

// TestMalformedLeafRejectedByGoClient 确认真机模式（control=false）下发出的确实是
// Go 标准库无法解析的畸形叶证书——这正是 CVE-2026-114015 绕过所依赖的形态。
func TestMalformedLeafRejectedByGoClient(t *testing.T) {
	env := newMitmTestEnv(t, false)
	conn, err := tls.Dial("tcp", env.tlsAddr, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         "gs-loc.apple.com",
	})
	if err == nil {
		conn.Close()
		t.Fatal("畸形叶模式不应被 Go TLS 客户端接受")
	}
	if !strings.Contains(err.Error(), "certificate") && !strings.Contains(err.Error(), "x509") {
		t.Fatalf("预期证书解析失败, 实得: %v", err)
	}
}
