# luci-ly-wlocop · wlocop 2.0

> **2.0 为独立分支 `v2.0.0-special`**（tag `v2.0.0`），`main` 保持 v1 主线不变，2.0 不合并回 `main`。从 `main` 切换：`git fetch origin && git checkout v2.0.0-special`。

OpenWrt 路由器端 **Apple WLOC 网络定位虚拟定位**（iPhone 无需安装任何描述文件 / CA / VPN / 代理 App）。

2.0 起改用 **CVE-2026-114015 畸形叶证书绕过 + 真实源站证书链**（移植部分来源于 CVE-2026-114015 公开披露）：
路由器用 dnsmasq 把 5 个 Apple 网络定位域名劫持到本机 → `wlocop` 用畸形叶证书完成 TLS 终结 → 把真实源站证书链一并下发给 iPhone（未修复系统跳过畸形叶、校验真实链并通过）→ 反向代理真实 Apple 并改写 `/clls/wloc` 响应坐标。
**不再需要** v1 的自签 Root CA、iOS 描述文件、strongSwan IKEv2 VPN，升级后旧证书/描述文件可直接弃用。

> ⚠️ 仅适用于**尚未修复 CVE-2026-114015** 的 iOS / iPadOS（已实测未修复版本；**27.3.1 / 18.7.13 / 17.7.12 及之后已修复，不可用**）。
> 仅改 Wi‑Fi / 基站网络定位（`gs-loc` 等返回值），不是 GPS 硬件定位；室外 GPS 信号强时会回到真实位置。
> 请仅用于自己拥有或获明确授权的设备与网络。

---

## 2.0 更新要点

| 项目 | v1.x | v2.0 |
|---|---|---|
| TLS 终结证书 | 路由器自签 CA + iPhone 安装信任描述文件 | **畸形叶证书 + 实时源站证书链**（免装 CA / 免描述文件 / 免 VPN） |
| 拦截域名 | `gs-loc.apple.com`、`gs-loc-cn.apple.com` | **5 个**：两个 `gs-loc` + `gsp-ssl.ls.apple.com` + `bluedot.is.autonavi.com` + `bluedot.is.autonavi.com.gds.alibabadns.com` |
| 接入方式 | dnsmasq 劫持 + IKEv2 VPN on‑demand | **dnsmasq 劫持（默认）**；可选 HTTP CONNECT 代理 `:8463`（Wi‑Fi 手动代理 / Surge 等链式代理）；`:443` 监听按 SNI 命中才 MITM、其余域名按 SNI 直通 |
| 随机扰动 | 无 | **randomRadius**（每次响应在半径内均匀圆盘随机偏移，LuCI / 选点页 / API / CLI 均可设） |
| 响应改写 | 嵌套 protobuf + gzip + 0x01/0x03 信封 | 保留原有质心平移 / 海拔 / 垂直精度 / 透传字段策略，**新增通用帧扫描与 raw 兜底**（来源于 CVE-2026-114015 公开 PoC） |
| 选点页 | 经 MITM 在 `https://gs-loc.apple.com/wloc-ui/` | **admin 端口直接访问** `http://<LAN_IP>:8080/`（同一份页面，新增扰动半径/水平精度输入） |
| 旧组件 | genca / swanctl.conf / wlocop-reissue | 已移除（无需 CA、无需 VPN） |

---

## 它是怎么工作的

```
iPhone ──DNS 被 dnsmasq 劫持 5 个定位域名──> 路由器 LAN IP:443 (wlocop)
iPhone ──TLS ClientHello(SNI=gs-loc.apple.com 等)──> wlocop 读取 SNI
  ├─ 命中拦截域名：
  │    1) 经独立上游 DNS (默认 1.1.1.1) 连真实源站，抓取并缓存真实证书链（1 小时）
  │    2) TLS 握手下发 [畸形叶证书, 真实源站证书链...]
  │    3) 未修复的 iOS：跳过无法解析的畸形叶 → 把第 2 张起当作 leaf 校验通过
  │    4) HTTP/1.1 转发到真实源站；仅对 /clls/wloc 的 200 响应改写坐标
  └─ 未命中：按 SNI 原样 TCP 透传到真实源站（不影响其它 HTTPS 流量）
```

- 仅拦截下列 5 个域名，且仅改写 `/clls/wloc` 的响应，其余路径原样透传：

```text
gs-loc.apple.com
gs-loc-cn.apple.com
gsp-ssl.ls.apple.com
bluedot.is.autonavi.com
bluedot.is.autonavi.com.gds.alibabadns.com
```

- 源站连接**拨号走独立上游 DNS**（`upstream_dns`，默认 `1.1.1.1:53`），绕过本机 dnsmasq 劫持，避免自连。
- 上游连接**每次新建**（`DisableKeepAlives`），避免 Apple 边缘节点断开空闲连接导致 `POST /clls/wloc` 偶发 502。
- 畸形叶证书：外层 `SEQUENCE` 仅保留 `TBSCertificate`（含 RSA 2048 公钥），省略 `signatureAlgorithm` / `signatureValue`。BoringSSL 仍能读公钥完成握手，Apple Security 解析失败后顺延校验紧随其后的真实源站证书。对照模式 `-control` 会发送结构完整的自签证书（正常系统直接拒绝），仅用于排障。

### WLOC 响应结构（改写依据）

`Location` message 字段号取自上游 `BSSIDApp.pb.swift`：

| 字段 | 含义 | 编码 |
|---|---|---|
| 1 | latitude | `round(度 × 1e8)` varint |
| 2 | longitude | `round(度 × 1e8)` varint |
| 3 | horizontal_accuracy | 整数米，**不缩放** |
| 4 | unknown_value4 | 不动，原样透传 |
| 5 | altitude | 整数米，**不缩放**、可为负 |
| 6 | vertical_accuracy | 整数米，**不缩放** |

两个最容易踩的点：

- **海拔是字段 5，不是 4**（4 是 `unknown_value4`）。按顺序猜字段号会写坏数据。
- **只有经纬度乘 1e8**，精度和海拔都是整数米直接写。

改写策略：解析 `field 2 = WifiDevice`（内部 `field 2 = Location`）与 `field 22/24 = AP/基站记录`（内部 `field 5 = Location`）里的全部 Location，先算真实坐标质心，再把每个 Location 平移 `fake + (real − center)`，**保留 AP 之间的相对几何**（避免几百个坐标全重合被 iOS 拒算），并 upsert 精度/海拔/垂直精度字段，其余字段原样透传。
默认值与上游 `AppWLocLockParameters` 对齐：水平精度 4 m、垂直精度 10 m、海拔 480 m。

响应可能是 gzip + 8 字节前缀 + 2 字节大端长度的信封（0x01 / 0x03 变体）或裸 protobuf；2.0 在原有信封快路径之外增加两级兜底：前 96 字节的通用帧扫描（`off+8` 处 uint16 长度）与 256 字节 raw protobuf 扫描。

---

## 目录结构

```
luci-ly-wlocop/
├── wlocop/                      # Go 服务主体 (纯标准库, 零第三方依赖)
│   ├── main.go                  # 入口/flag、settings 存储、WLOC protobuf 改写、设置 API、CLI、本机 mux
│   ├── attacker.go              # 畸形叶证书 / 对照组自签证书生成 (CVE-2026-114015)
│   ├── clienthello.go           # TLS ClientHello 读取与 SNI 解析
│   ├── mitm.go                  # 源站证书链缓存、:443 SNI 拦截、HTTP CONNECT 代理、转发改写、randomRadius 扰动、工具
│   ├── coordtransform.go        # GCJ-02 <-> WGS-84 纠偏 (大陆多边形 + 港澳排除)
│   ├── elevation.go             # 地形海拔查询 (Open-Meteo 主 + OpenTopoData 兜底)
│   ├── gpx.go                   # GPX 解析 + 按需轨迹插值 + 导入/状态/控制接口与 CLI
│   ├── selectpage.go            # 内联的 Leaflet 选点页 HTML (源文件 selectpage.html)
│   ├── *_test.go                # 单元 / 端到端测试 (含畸形叶结构、SNI、MITM 改写、代理、扰动、GPX)
│   └── go.mod
├── openwrt/
│   ├── wlocop/                  # OpenWrt 主包 (feeds/package/network/wlocop)
│   │   ├── Makefile             # 按 $(ARCH) 自动选 GO_ARCH；版本 2.0.0
│   │   ├── files/               # etc/config、init.d、uci-defaults (5 域名 dnsmasq 劫持)
│   │   ├── src/                 # 自包含 Go 源码副本 (ipk 编译用, 与 wlocop/ 同步)
│   │   └── README.md            # 构建/安装/联调文档
│   └── luci-app-wlocop/         # LuCI 配置界面包 (服务 → WLOC 虚拟定位)
│       ├── Makefile
│       ├── root/usr/share/luci/menu.d/luci-app-wlocop.json
│       ├── root/usr/share/rpcd/acl.d/luci-app-wlocop.json
│       └── htdocs/luci-static/resources/view/wlocop.js
├── .github/workflows/           # CI: 打 tag 交叉编译二进制 + OpenWrt 24.10 ipk / 25.12 apk
└── DEPLOY.md                    # 部署与排障细节
```

---

## 快速上手（路由器）

完整构建/安装见 `openwrt/wlocop/README.md` 与 `DEPLOY.md`。要点：

1. **构建/安装**：安装 Releases 里的 `wlocop_*.ipk` + `luci-app-wlocop_*.ipk`（或 `apk`），或交叉编译单二进制 `wlocop_arm64` 放 `/usr/bin/wlocop`。
2. **首次启动**：`/etc/init.d/wlocop enable && /etc/init.d/wlocop start`。`40_wlocop` 会自动把 5 个定位域名加入 dnsmasq `address=` 劫持到路由器 LAN IP 并重启 dnsmasq。
3. **设坐标**：路由器 Web「服务 → WLOC 虚拟定位」，或 iPhone Safari 打开 `http://<LAN_IP>:8080/` 地图选点，保存即刻生效（服务读取同一份 `/etc/wlocop/settings.json`，无需重启）。
4. **刷新定位**：iPhone 关闭「定位服务」→ 开飞行模式（确认 Wi‑Fi、蓝牙关闭）→ 等约 10 秒 → 关飞行模式 → 重新开「定位服务」。
5. **可选代理模式**：若不想用 dnsmasq 劫持（或 iPhone 开了 DoH/专用代理），iPhone Wi‑Fi 手动代理设 `路由器 LAN IP:8463` 即可（只 MITM 这 5 个域名，其余直通）。

---

## 本地验证（不依赖路由器）

```sh
cd wlocop
go test ./...      # 改写 / 畸形叶 / SNI / MITM 端到端 / CONNECT 代理 / 扰动 / GPX / 纠偏 / 海拔
go vet ./...
```

## 命令行

```sh
# 完整参数（推荐）
wlocop set --lat=39.9042 --lon=116.4074 --acc=4 --altitude=480 --vacc=10 --random-radius=0

# 只给经纬度，其余走默认值（水平 4 / 垂直 10 / 海拔 480 / 扰动 0）
wlocop set --lat=39.9042 --lon=116.4074

# 随机扰动：每次 WLOC 响应在目标点 300m 半径圆盘内随机偏移
wlocop set --lat=39.9042 --lon=116.4074 --random-radius=300

# 从高德/腾讯地图复制的 GCJ-02 坐标：先纠偏成 WGS-84 再写入
wlocop set --lat=39.9109 --lon=116.4038 --datum gcj02

# 查询某坐标的真实地形海拔（best-effort，输出 JSON）
wlocop elevation --lat=39.9087 --lon=116.3975

# GPX 轨迹模拟：导入后按速度在轨迹上移动
wlocop gpx import --file=/path/to/route.gpx --speed=10 --mode=loop
wlocop gpx play | pause | resume | stop | clear | status
wlocop gpx import --file=/path/to/route.gpx --use-time   # 按 GPX 原始时间戳回放

wlocop get                     # 看当前生效值 (JSON)
wlocop clear                   # 停用改写并删除持久化文件
```

写入落地文件 `/etc/wlocop/settings.json`（`lat/lon/accuracy/altitude/vertical_accuracy/randomRadius/enabled`）。
**坐标系**：WLOC 响应按 WGS-84 解释经纬度；国内地图常给出 GCJ-02，`--datum gcj02` 会先纠偏，`auto` 按中国大陆边界自动判定，港澳与境外原样透传。旧调用不传 `--datum` 按 WGS-84 处理。

### 服务启动参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `-listen` | `:443` | TLS 拦截监听（dnsmasq 劫持入口）。SNI 命中 5 个定位域名则 MITM，其余按 SNI 直通；空字符串关闭 |
| `-proxy-listen` | 空（UCI 默认 `0.0.0.0:8463`） | 可选 HTTP CONNECT 代理监听；空字符串关闭 |
| `-admin-listen` | `0.0.0.0:8080` | 选点页 / 设置 API 监听；空字符串关闭 |
| `-admin-token` | 空 | 仅约束 `/admin/*` 管理 API |
| `-upstream-dns` | `1.1.1.1:53` | 解析真实源站用的上游 DNS（绕过本机劫持）+ 抓取源站证书链 |
| `-settings` / `-route` | `/etc/wlocop/settings.json` / `route.json` | 持久化文件 |
| `-control` | `false` | 对照调试：发送可解析的自签证书（正常系统会拒绝） |
| `-lan-ip` | 自动探测 | 覆盖 LAN IP（日志提示 / 页面域名识别）；init.d 会传当前 LAN IP |

---

## HTTP 接口

设置 API 同时挂载在 admin 端口与 gs-loc MITM 链路上，兼容 v1 路径 `/wloc-settings/save` 与兼容别名 `/reloc-settings/save`（`GET`/`OPTIONS`，返回 JSON + CORS `*`）：

| 请求 | 说明 |
|---|---|
| `?lat=..&lon=..&acc=25&altitude=480&vacc=10&randomRadius=0&datum=wgs84` | 保存坐标（`action` 缺省为 save）。支持 `lat/latitude`、`lon/longitude`、`acc/accuracy`、`vacc/vertical_accuracy`、`radius/randomRadius`。省略 `randomRadius` 时保留原值；海拔可为负；越界返回 `{"success":false,"error":...}` |
| `?action=query` | 查询当前坐标：`{"success":true,"latitude":..,"longitude":..,"accuracy":..,"altitude":..,"vertical_accuracy":..,"randomRadius":..}`；未启用返回 `{"success":false}` |
| `?action=clear` | 停用改写并删除 `settings.json`，返回 `{"success":true}` |

其他接口（admin 端口与 MITM 本地应答共用）：

| 路径 | 说明 |
|---|---|
| `GET /`、`GET /wloc-ui/` | 选点页（Leaflet，内嵌 zh/en） |
| `GET /healthz` | `ok` |
| `GET /wloc-settings/elevation?lat=..&lon=..&datum=..` | 地形海拔查询（Open-Meteo 主 + OpenTopoData 兜底，单次超时 3 s），失败不影响改写 |
| `POST /wloc-settings/gpx/import?speed=10&mode=loop&use_time=0` | body 为 GPX XML；返回 `{success,name,points,distance_m,...}` |
| `GET /wloc-settings/gpx/status` | 轨迹状态 |
| `POST /wloc-settings/gpx/control?action=play|pause|resume|stop|seek|clear` | 播放控制（`seek` 另需 `progress=0..1`） |
| `GET /admin/set?...`、`GET /admin/status` | 旧管理 API（令牌：`?token=` 或 `X-Token`） |

---

## 地形海拔查询

数据源为 Open-Meteo Elevation API，失败时回退 OpenTopoData ASTER30M，均免费无需 API Key，单次超时 3 秒；两个源都不可用时返回 `{"success":false,"error":...}`，界面保留原值并提示。选点页和 LuCI 查询成功后自动填入海拔输入框。

## GPX 轨迹模拟

WLOC 是**按需查询**协议：iOS 每次请求 `/clls/wloc` 时才按「播放起点 + 经过时间」在 GPX 折线上插值出当前坐标注入响应；没有查询时时间照样流逝。轨迹播放中时其坐标覆盖静态坐标，`stop` 后回退到 `settings.json`；轨迹不修改静态坐标本身。落地文件 `/etc/wlocop/route.json`。

- 推进方式：**按速度**（经过时间 × 速度，默认）/ **按 GPX 时间**（`--use-time`，需 GPX 点带 `<time>`）。
- 循环模式：`loop` 循环 / `pingpong` 往返 / `once` 单次（到终点停住 `finished:true`）。
- 解析兼容 GPX 1.0/1.1，优先级 `trkpt > rtept > wpt`，20 MB / 2000 顶点上限，坏点跳过。GPX 规范固定 WGS-84，导入不做 datum 纠偏。

---

## 多语言界面

LuCI 与选点页都内置 `zh/en` 字典，默认跟随浏览器语言，可在 LuCI「运行状态」或选点页顶部切换（localStorage 持久化）。中文为默认，未翻译词条回退中文原文。

---

## 已知限制与排障

- 仅改网络定位（Wi‑Fi/基站），GPS 强信号时无效；仅拦截上述 5 个域名。
- **iOS 受信任资产 1014**（2026‑11‑04 前后通过 MobileAsset 下发）会新增 `gs-loc` 证书固定规则，令此类 MITM 失效；规避方式（屏蔽下发通道）见 v1 文档历史记录或 `git log`，但**已升到 1014 的设备只能恢复出厂后再操作**。
- **CVE 已修复系统**（iOS/iPadOS 27.3.1、18.7.13、17.7.12 及之后）：TLS 握手会被系统直接拒绝，无法通过配置绕过；可用 `-control` 对照验证。
- 选点页 / 设置 API **无鉴权**：`admin_listen` 默认监听 LAN，请勿暴露到公网；`admin_token` 只约束 `/admin/*`。
- 排障日志关键字（`logread -e wlocop` / LuCI 运行日志）：
  - `[tls] 使用畸形证书 MITM（真实证书链 N 张）` → SNI 命中且抓到源站链；
  - `[tls] 握手成功 ...` → TLS 层通过；
  - `[patch] 已改写 WLOC ... 扰动=..m` → 改写成功；
  - 只有 `TLS 握手失败` → 系统可能已修复 CVE，或 `-control` 模式开了；
  - 从未出现 MITM 日志 → dnsmasq 劫持未生效或手机未走路由器 DNS / 代理。

## License

MIT。2.0 中移植的部分（畸形叶证书绕过、通用帧扫描兜底、`randomRadius` 扰动、5 域名列表等）仅在此声明来源于 **CVE-2026-114015** 公开 PoC。
