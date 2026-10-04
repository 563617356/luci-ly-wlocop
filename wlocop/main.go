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
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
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
	"strings"
	"sync"
	"time"
)

// ===================== 坐标设置 =====================

type settings struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Accuracy  int     `json:"accuracy"`
	Enabled   bool    `json:"enabled"` // clear 时为 false, 此时不改写 WLOC
}

type store struct {
	mu   sync.RWMutex
	cur  settings
	path string
}

func newStore(path string) *store {
	s := &store{path: path, cur: settings{Accuracy: 25, Enabled: false}}
	if b, err := os.ReadFile(path); err == nil {
		var s2 settings
		if json.Unmarshal(b, &s2) == nil {
			if s2.Accuracy == 0 {
				s2.Accuracy = 25
			}
			s.cur = s2
			log.Printf("[store] 已加载已保存坐标 lat=%v lon=%v acc=%v enabled=%v", s2.Latitude, s2.Longitude, s2.Accuracy, s2.Enabled)
		}
	}
	return s
}

func (s *store) get() settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

func (s *store) set(lat, lon float64, acc int) {
	if acc == 0 {
		acc = 25
	}
	s.mu.Lock()
	s.cur = settings{Latitude: lat, Longitude: lon, Accuracy: acc, Enabled: true}
	s.mu.Unlock()
	b, _ := json.Marshal(s.cur)
	_ = os.WriteFile(s.path, b, 0644)
	log.Printf("[store] 更新坐标 lat=%v lon=%v acc=%v", lat, lon, acc)
}

// clear 停用改写并删除持久化文件 (下次 newStore 默认不生效)
func (s *store) clear() {
	s.mu.Lock()
	s.cur = settings{Accuracy: 25, Enabled: false}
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
		if n < 56 {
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

type pfield struct {
	fieldNo  int
	wireType int
	value    uint64
	raw      []byte
}

func parseProtobuf(b []byte) ([]pfield, error) {
	var fields []pfield
	pos := 0
	for pos < len(b) {
		start := pos
		key, np, err := readVarint(b, pos)
		if err != nil {
			return nil, err
		}
		pos = np
		fieldNo := int(key >> 3)
		wireType := int(key & 7)
		if fieldNo == 0 {
			return nil, fmt.Errorf("invalid protobuf field 0 at %d", start)
		}
		var value uint64
		switch wireType {
		case 0:
			v, np2, err := readVarint(b, pos)
			if err != nil {
				return nil, err
			}
			value = v
			pos = np2
		case 1:
			pos += 8
		case 2:
			ln, np2, err := readVarint(b, pos)
			if err != nil {
				return nil, err
			}
			pos = np2 + int(ln)
		case 5:
			pos += 4
		default:
			return nil, fmt.Errorf("unsupported wire type %d", wireType)
		}
		raw := make([]byte, pos-start)
		copy(raw, b[start:pos])
		fields = append(fields, pfield{fieldNo: fieldNo, wireType: wireType, value: value, raw: raw})
	}
	return fields, nil
}

func encodeField(fieldNo, wireType int, value uint64) []byte {
	tag := writeVarint(uint64(fieldNo<<3 | wireType))
	if wireType == 0 {
		return append(tag, writeVarint(value)...)
	}
	return tag
}

// patchWloc 解析 WLOC 响应, 改写 field1=lat field2=lon field3=acc (varint=round(坐标*1e8)),
// 其余字段原样透传。若缺 field1/field2 则原样返回 (changed=false)。
func patchWloc(resp []byte, lat, lon float64, acc int) ([]byte, bool, error) {
	fields, err := parseProtobuf(resp)
	if err != nil {
		return nil, false, err
	}
	hasLat, hasLon := false, false
	for _, f := range fields {
		if f.fieldNo == 1 && f.wireType == 0 {
			hasLat = true
		}
		if f.fieldNo == 2 && f.wireType == 0 {
			hasLon = true
		}
	}
	if !hasLat || !hasLon {
		return resp, false, nil
	}
	var out []byte
	for _, f := range fields {
		switch {
		case f.fieldNo == 1 && f.wireType == 0:
			out = append(out, encodeField(1, 0, uint64(math.Round(lat*1e8)))...)
		case f.fieldNo == 2 && f.wireType == 0:
			out = append(out, encodeField(2, 0, uint64(math.Round(lon*1e8)))...)
		case f.fieldNo == 3 && f.wireType == 0:
			out = append(out, encodeField(3, 0, uint64(acc))...)
		default:
			out = append(out, f.raw...)
		}
	}
	return out, true, nil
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
		}
	}

	listen := flag.String("listen", ":443", "手机连接的监听地址 (被 dnsmasq 劫持到此处)")
	certPath := flag.String("cert", "/etc/wlocop/gs-loc.apple.com.crt", "叶子证书 (CA 签发, SAN 含 gs-loc.apple.com / gs-loc-cn.apple.com)")
	keyPath := flag.String("key", "/etc/wlocop/gs-loc.apple.com.key", "叶子证书私钥")
	upstreamDNS := flag.String("upstream-dns", "1.1.1.1:53", "解析真实 Apple 用的上游 DNS, 绕过本机劫持")
	settingsPath := flag.String("settings", "/etc/wlocop/settings.json", "坐标持久化文件路径")
	adminListen := flag.String("admin-listen", "127.0.0.1:8080", "管理 API 监听地址")
	adminToken := flag.String("admin-token", "", "管理 API 访问令牌 (建议设置)")
	flag.Parse()

	st := newStore(*settingsPath)
	up := makeUpstreamClient(*upstreamDNS)

	// 管理 API (LuCI / 选点页状态查询), 独立监听
	go startAdminAPI(*adminListen, *adminToken, st)

	cert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		log.Fatalf("加载叶子证书失败: %v", err)
	}

	mux := newHandler(st, up)

	srv := &http.Server{
		Addr:    *listen,
		Handler: mux,
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
		},
	}
	log.Printf("[wlocop] 监听 %s, 上游 DNS=%s", *listen, *upstreamDNS)
	log.Fatal(srv.ListenAndServeTLS("", ""))
}

// newHandler 构建 HTTP 处理器:
//   - /wloc-ui/       选点页 (同源托管, 复用原 wloc 前端, fetch /wloc-settings/save)
//   - /wloc-settings/save  写入/查询/清除目标坐标 (兼容原前端 JSON 协议)
//   - /clls/wloc     反向代理真实 Apple 并改写 WLOC 响应坐标
//   - 其它路径        原样反向代理
func newHandler(st *store, up *http.Client) http.Handler {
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
		// 1) 选点页写入坐标: 拦截 /wloc-settings/save, 不转发
		if strings.HasSuffix(r.URL.Path, "/wloc-settings/save") {
			handleSave(w, r, st)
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
				if patched, changed, err := patchWloc(body, s.Latitude, s.Longitude, s.Accuracy); err == nil && changed {
					log.Printf("[patch] 已改写 WLOC 坐标 -> lat=%v lon=%v", s.Latitude, s.Longitude)
					body = patched
				} else if err != nil {
					log.Printf("[patch] 改写失败: %v", err)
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
			writeJSON(w, map[string]any{"success": true, "latitude": s.Latitude, "longitude": s.Longitude, "accuracy": s.Accuracy})
		} else {
			writeJSON(w, map[string]any{"success": false})
		}
	case "clear":
		st.clear()
		writeJSON(w, map[string]any{"success": true})
	default: // save
		lat := parseFloat(q.Get("lat"))
		lon := parseFloat(q.Get("lon"))
		acc := parseInt(q.Get("accuracy"))
		if acc == nil {
			acc = parseInt(q.Get("acc")) // 原前端用 acc 作精度别名
		}
		if lat == nil || lon == nil {
			writeJSON(w, map[string]any{"success": false, "error": "missing lat/lon"})
			return
		}
		if acc == nil {
			acc = intPtr(25)
		}
		st.set(*lat, *lon, *acc)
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
		acc := parseInt(q.Get("accuracy"))
		if lat == nil || lon == nil {
			http.Error(w, "missing lat/lon", 400)
			return
		}
		if acc == nil {
			acc = intPtr(25)
		}
		st.set(*lat, *lon, *acc)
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
	acc := fs.Int("acc", 25, "精度(米)")
	path := fs.String("settings", "/etc/wlocop/settings.json", "坐标文件路径")
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("解析参数失败: %v", err)
	}
	s := newStore(*path)
	s.set(*lat, *lon, *acc)
	fmt.Printf("ok lat=%v lon=%v acc=%v\n", *lat, *lon, *acc)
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
	serverIP := fs.String("server", "192.168.5.2", "路由器 LAN IP, 作为 IKEv2 VPN 服务端地址 (写入 mobileconfig)")
	reuse := fs.Bool("reuse", false, "复用磁盘上已有的 CA/叶子证书, 仅重新生成 mobileconfig (幂等重装 Profile, 不推翻已信任的 CA)")
	caYears := fs.Int("ca-years", 10, "CA 证书有效期(年)")
	leafYears := fs.Int("leaf-years", 5, "叶子证书有效期(年)")
	if err := fs.Parse(os.Args[1:]); err != nil {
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

	// -reuse: 只重新按当前模板生成 mobileconfig, 证书沿用磁盘上已有的。
	// 换 CA 会让 iPhone 上已信任的旧根证书失效, 且必须重新导入 strongswan 服务端
	// 证书并 swanctl --load-all; 改 profile 内容这种场景应当幂等复用。
	reused := false
	if *reuse {
		cD, cC, cK, e1 := loadExistingCertKey(caCrtPath, caKeyPath)
		lD, _, lK, e2 := loadExistingCertKey(leafCrtPath, leafKeyPath)
		if e1 == nil && e2 == nil {
			caDER, caCert, caKey = cD, cC, cK
			leafDER, leafKey = lD, lK
			reused = true
			log.Printf("[genca] 复用已有 CA/叶子证书, 不重新签发")
		} else {
			log.Printf("[genca] 已有证书不可用将重新签发 (ca=%v leaf=%v)", e1, e2)
		}
	}

	if !reused {
		// --- 1) 生成 CA ---
		caKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			log.Fatalf("生成 CA 私钥失败: %v", err)
		}
		caTmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(1),
			Subject:               pkix.Name{CommonName: "wlocop Root CA", Organization: []string{"wlocop"}},
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().AddDate(*caYears, 0, 0),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
			MaxPathLenZero:        false,
		}
		caDER, err = x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
		if err != nil {
			log.Fatalf("签发 CA 失败: %v", err)
		}
		caCert, err = x509.ParseCertificate(caDER)
		if err != nil {
			log.Fatalf("解析 CA 失败: %v", err)
		}

		// --- 2) 生成叶子证书 (CA 签发, 含 SAN) ---
		leafKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			log.Fatalf("生成叶子私钥失败: %v", err)
		}
		leafIPs := []net.IP{}
		if ip := net.ParseIP(*serverIP); ip != nil {
			leafIPs = append(leafIPs, ip)
		}
		leafTmpl := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject:      pkix.Name{CommonName: *leafCN, Organization: []string{"wlocop"}},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().AddDate(*leafYears, 0, 0),
			KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			DNSNames:     sans,
			// iOS IKEv2 会校验证书 SAN 是否与 VPN RemoteAddress 匹配;
			// mobileconfig 里 RemoteAddress 写的是 LAN IP, 故必须带上对应 IP SAN,
			// 否则 iPhone 连接时报服务器证书不可信。
			IPAddresses: leafIPs,
		}
		leafDER, err = x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
		if err != nil {
			log.Fatalf("签发叶子证书失败: %v", err)
		}

		// --- 3) 写盘 ---
		writePEM(caCrtPath, "CERTIFICATE", caDER)
		writePEM(caKeyPath, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(caKey))
		writePEM(leafCrtPath, "CERTIFICATE", leafDER)
		writePEM(leafKeyPath, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(leafKey))
		_ = os.Chmod(caKeyPath, 0600)
		_ = os.Chmod(leafKeyPath, 0600)
		log.Printf("[genca] 已签发新的 CA/叶子证书: %s %s %s %s", caCrtPath, caKeyPath, leafCrtPath, leafKeyPath)
	}

	// --- 4) 生成 iOS 一键安装 mobileconfig (内嵌 CA) ---
	if err := writeMobileConfig(*wwwDir, caDER, *serverIP); err != nil {
		log.Printf("[genca] 生成 mobileconfig 失败(可忽略, 手动装 CA 亦可): %v", err)
	} else {
		log.Printf("[genca] 已生成 iOS 安装档: %s/wlocop-ca.mobileconfig", *wwwDir)
	}
}

// loadExistingCertKey 读回已有的 PEM 证书与 PKCS1 私钥, 供 genca -reuse 幂等复用。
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
	vpnPayload := fmt.Sprintf(vpnPayloadFmt, vpnUUID, uuid1, serverIP, serverIP)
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
// 占位符顺序: %s=PayloadUUID, %s=CA payload UUID(用于验证服务器证书),
//             %s=RemoteAddress(路由器 LAN IP), %s=RemoteIdentifier(同)。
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
		<key>PayloadCertificateUUID</key>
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

func checkToken(r *http.Request, token string) bool {
	if token == "" {
		return true // 未设置令牌则放行 (建议在生产环境设置)
	}
	if r.URL.Query().Get("token") == token {
		return true
	}
	return r.Header.Get("X-Token") == token
}
