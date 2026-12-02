# luci-ly-wlocop

OpenWrt 路由器端 **Apple WLOC 网络定位虚拟定位**。把 [wloc](https://github.com/) 的「Apple 网络定位虚拟定位」能力移植到路由器：
路由器自签 CA → 劫持 `gs-loc.apple.com` → TLS 终结 + 反向代理真实 Apple → 改写 WLOC 响应里的坐标。

**iPhone 无需装任何代理 App**，全屋设备统一生效（仅改网络定位，GPS 强信号无效）。

> 本项目是私有仓库，仅含源码与项目文件；预编译二进制见 [Releases](../../releases)，或自行按下方交叉编译。

---

## 它是怎么工作的

```
iPhone ──DNS 被劫持──> gs-loc.apple.com 解析到路由器 LAN IP
iPhone ──HTTPS:443──> 路由器 wlocop (持 CA 签发的 gs-loc.apple.com 证书)
wlocop ──真实请求转发──> 真·gs-loc.apple.com (走独立上游 DNS 1.1.1.1, 绕过本机劫持)
真·Apple 返回 WLOC protobuf ──patchWloc() 改写坐标──> 回给 iPhone
```

只动 `gs-loc.apple.com` / `gs-loc-cn.apple.com` 两个域名，不碰手机其它 HTTPS 流量（精准单域名劫持）。

**WLOC 响应结构**：`Location` message 的字段号取自上游 `BSSIDApp.pb.swift`（权威定义）：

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

改写即解析这些字段、用新值重编码、**其余字段原样透传**。

字段 5、6 在 Apple 原始响应里通常不存在（那正是设备没上报的东西），所以必须用 `upsertVarintField` 追加而不是 `setVarintField` 改——后者遇到字段缺失会静默什么都不做。

默认值与上游 `AppWLocLockParameters` 对齐：水平精度 4 m、垂直精度 10 m、海拔 480 m。

---

## 目录结构

```
wloc-op/
├── wloc_patch.js            # 从原 wloc 提取的 protobuf 坐标改写逻辑 (纯函数, 已测试)
├── test_wloc_patch.js       # 上述逻辑的正确性测试
├── probe_wloc*.py           # 逆向提取 wloc.js 时的探查脚本 (过程记录)
├── wlocop/                  # Go 服务主体 (纯标准库, 零第三方依赖)
│   ├── main.go              # TLS 终结 + 反向代理 + patchWloc + 选点页托管 + get/set/clear CLI
│   ├── main_test.go         # 改写逻辑 / genca 证书链 / 选点页协议 测试
│   ├── cli_test.go          # CLI 坐标读写测试
│   ├── coordtransform.go    # GCJ-02 <-> WGS-84 纠偏 (大陆多边形 + 港澳排除)
│   ├── coordtransform_test.go # 纠偏正逆变换 / 境外透传 测试
│   ├── elevation.go         # 地形海拔查询 (Open-Meteo 主 + OpenTopoData 兜底)
│   ├── elevation_test.go    # 海拔查询 / 主备切换 / datum 转换 测试
│   ├── gpx.go               # GPX 解析 + 按需轨迹插值 + 导入/状态/控制接口与 CLI
│   ├── gpx_test.go          # GPX 解析 / 插值 / 循环模式 / 注入链路 测试
│   ├── selectpage.go        # 内联的 Leaflet 选点页 HTML (提取自 wloc worker/src/page.js)
│   ├── selectpage.html      # 选点页源文件 (供参考, 已被内联进 selectpage.go)
│   └── go.mod
└── openwrt/
    ├── wlocop/              # OpenWrt 主包 (feeds/package/network/wlocop)
    │   ├── Makefile         # 按 $(ARCH) 自动选 GO_ARCH (aarch64/arm/mips/mipsel/x86_64)
    │   ├── files/           # etc/config, init.d, uci-defaults (CA 自签 + dnsmasq 劫持)
    │   ├── src/             # 自包含 Go 源码副本 (ipk 编译用)
    │   └── README.md        # 详细构建/安装/信任 CA/联调文档
    └── luci-app-wlocop/     # LuCI 配置界面包 (feeds/package/luci/luci-app-wlocop)
        ├── Makefile         # luci.mk
        ├── root/usr/share/luci/menu.d/luci-app-wlocop.json
        ├── root/usr/share/rpcd/acl.d/luci-app-wlocop.json
        └── htdocs/luci-static/resources/view/wlocop.js
```

---

## 目标架构

代码架构无关（纯 Go 标准库）。Makefile 按 OpenWrt `$(ARCH)` 自动选 Go 目标：

| OpenWrt $(ARCH) | GO_ARCH | 说明 |
|-----------------|---------|------|
| aarch64         | arm64   | 64 位 ARM |
| arm（armv8l/armv7l） | arm (GO_ARM=7) | 32 位 ARM，含 armv8l AArch32 |
| mips（24Kc）    | mips (softfloat) | |
| mipsel          | mipsle (softfloat) | |
| x86_64          | amd64   | x86 软路由 |

也可手动覆盖：`make package/network/wlocop/compile V=s GO_ARCH=arm64`。

---

## 快速上手

完整构建与安装步骤见 `openwrt/wlocop/README.md`（含 Mac 上 SDK 交叉编译 ipk、iPhone 信任 CA、选点页、LuCI 界面用法）。要点：

1. **构建/部署**：Mac 上 `make` 出 `wlocop_*.ipk` + `luci-app-wlocop_*.ipk`，或 `scp` 仓库 Releases 里的预编译 `wlocop_arm` / `wlocop_arm64` 到路由器 `/usr/bin/wlocop`。
2. **首次启动**：`/etc/init.d/wlocop enable && start` 自动生成 CA/叶子证书 + iOS 安装档，并把两个 `gs-loc` 域名劫持到 LAN IP。
3. **iPhone 信任 CA**：Safari 开 `http://<LAN_IP>/wlocop-ca.mobileconfig` → 安装 → 设置里「证书信任设置」完全信任。
4. **设坐标**：路由器 Web「服务 → WLOC 虚拟定位」，或手机开 `https://gs-loc.apple.com/wloc-ui/` 地图选点。

---

## 本地验证（不依赖路由器）

```sh
cd wlocop
go test ./...                 # 改写逻辑 / genca 证书链 / 选点页协议 / CLI 坐标 全部测试
```

---

## 设置虚拟定位

```sh
# 完整参数（推荐）
wlocop set --lat=39.9042 --lon=116.4074 \
           --acc=4 --altitude=480 --vacc=10

# 只给经纬度，其余走默认值（水平 4 / 垂直 10 / 海拔 480）
wlocop set --lat=39.9042 --lon=116.4074

# 低于海平面的负海拔是合法的
wlocop set --lat=-33.8688 --lon=151.2093 --altitude=-58 --acc=5 --vacc=8

# 从高德/腾讯地图复制的 GCJ-02 坐标：先纠偏成 WGS-84 再写入
wlocop set --lat=39.9109 --lon=116.4038 --datum gcj02

# 查询某坐标的真实地形海拔（best-effort，输出 JSON）
wlocop elevation --lat=39.9087 --lon=116.3975

# GPX 轨迹模拟：导入后按速度在轨迹上移动
wlocop gpx import --file=/path/to/route.gpx --speed=10 --mode=loop
wlocop gpx play                    # 开始 / 重播（导入后需 play 才生效）
wlocop gpx pause                   # 暂停
wlocop gpx resume                  # 继续
wlocop gpx status                  # 看当前轨迹位置（JSON）
wlocop gpx stop                    # 停止，但保留轨迹可重播
wlocop gpx clear                   # 删除轨迹文件
wlocop gpx import --file=/path/to/route.gpx --use-time  # 按 GPX 原始时间戳回放（忽略 --speed）

wlocop get                     # 看当前生效值
wlocop clear                   # 停用改写并删除持久化文件
```

写入的落地文件是 `/etc/wlocop/settings.json`，LuCI 界面与选点页
（`/wloc-ui/`）改的都是这一份。

**坐标系**：WLOC 响应按 WGS-84 解释经纬度，而国内地图（高德/腾讯）给出的点通常是 GCJ-02，
直接写入会产生约 500 m 的系统性偏移。`--datum gcj02` 会先纠偏；`auto` 按中国大陆边界自动判定，
港澳与境外坐标原样透传。选点页切到高德图层时会自动按 GCJ-02 解释。
旧调用不传 `--datum` 时按 WGS-84 处理，行为不变。

---

## HTTP 接口

`gs-loc.apple.com/wloc-settings/save`（需经本机代理访问）：

### `?action=save`

| 参数 | 说明 | 缺省 |
|---|---|---|
| `lat` / `lon` | 经纬度，**必填** | — |
| `datum` | 输入坐标系：`wgs84` / `gcj02` / `auto` | `wgs84` |
| `accuracy` 或 `acc` | 水平精度（米） | 4 |
| `altitude` | 海拔（米，**可为负**） | 480 |
| `vertical_accuracy` 或 `vacc` | 垂直精度（米） | 10 |

省略后三个时沿用默认值，旧版只传 `lat`/`lon`/`acc` 的调用照常工作。
范围校验：海拔 ±10000000，精度 0–100000，越界返回 `{"success":false,"error":...}`。

### `?action=query`

```json
{"success":true,"latitude":31.2304,"longitude":121.4737,
 "accuracy":4,"altitude":480,"vertical_accuracy":10}
```

未启用时返回 `{"success":false}`。

### `?action=clear`

停用改写并删除 `settings.json`，返回 `{"success":true}`。

---

## 地形海拔查询

`gs-loc.apple.com/wloc-settings/elevation`（选点页「查询真实海拔」按钮走这里；LuCI 走 `wlocop elevation` CLI）：

| 参数 | 说明 | 缺省 |
|---|---|---|
| `lat` / `lon` | 经纬度，**必填** | — |
| `datum` | 输入坐标系，同 save | `wgs84` |

```json
{"success":true,"altitude":44.4,"source":"open-meteo"}
```

数据源为 Open-Meteo Elevation API，失败时回退 OpenTopoData ASTER30M，均免费无需 API Key，单次超时 3 秒。两个源都不可用时返回 `{"success":false,"error":...}`，界面保留原值。这是 best-effort 辅助功能，查询失败不影响坐标改写；选点页和 LuCI 查询成功后会自动把结果填入海拔输入框。

---

## GPX 轨迹模拟

WLOC 是**按需查询**协议：iOS 每次请求 `/clls/wloc` 时服务端才返回坐标。因此这里不需要在路由器上开定时器推送位置，而是在每次查询时按「播放起点 + 经过时间」在 GPX 折线上插值出当前坐标，注入 WLOC 响应。没有查询请求时时间照样流逝，位置按真实时间推进。

**落地文件**：`/etc/wlocop/route.json`（与 `settings.json` 分开）。轨迹播放中时其坐标会覆盖静态坐标；`stop` 后回退到 `settings.json` 的值。轨迹**不会修改静态坐标本身**，两者互不干扰。

### 用法

- **选点页**（`/wloc-ui/`）：卡片「GPX 轨迹模拟」选文件 → 导入即自动播放；可设速度、推进方式、循环模式，实时显示进度。
- **LuCI**：面板「GPX 轨迹模拟」粘贴 GPX XML → 导入并开始播放；同样支持播放/暂停/继续/停止/清空。
- **CLI**：`wlocop gpx ...`（见上文「设置虚拟定位」）。

### 推进方式

| 方式 | 说明 |
|---|---|
| **按速度**（默认） | 经过时间 × 速度 = 已走距离，按大圆距离在折线上插值。界面/CLI 填的速度始终生效。 |
| **按 GPX 时间** | GPX 点带 `<time>` 时，把经过时间映射到原始时间轴回放。需显式选「按 GPX 时间」或 CLI `--use-time`。 |

### 循环模式

- `loop`：走到终点后从头循环
- `pingpong`：到终点后反向折返
- `once`：走到终点停住（状态里 `finished:true`）

解析兼容 GPX 1.0/1.1，优先级 `trkpt > rtept > wpt`，20 MB / 2000 顶点上限，坏点跳过。GPX 规范固定 WGS-84，导入时**不做 datum 纠偏**；若手里的 GPX 实际是 GCJ-02 导出的，需先自行转换。

### HTTP 接口

| 路径 | 方法 | 说明 |
|---|---|---|
| `/wloc-settings/gpx/import?speed=10&mode=loop&use_time=0` | POST | body 为 GPX XML；返回 `{success,name,points,distance_m,...}` |
| `/wloc-settings/gpx/status` | GET | 返回 `{active,finished,paused,name,progress,lat,lon,altitude,...}` |
| `/wloc-settings/gpx/control?action=play` | POST | `action` 可为 `play` / `pause` / `resume` / `stop` / `seek` / `clear`；`seek` 另需 `progress=0..1` |

---

## 多语言界面

LuCI 与选点页都内置 `zh/en` 字典，默认跟随浏览器语言，也可在「运行状态」（LuCI）或页面顶部语言下拉（选点页）切换，选择存 localStorage。

LuCI 原生 `_()` 依赖编译后的 po/lmo，而本包 `Build/Compile` 为空（未接 po 编译链），英文环境会退化成中文原文，因此这里用前端字典兜底。中文为默认语言，未翻译到的词条回退中文原文。

---

## 真机联调记录（ImmortalWrt 25 aarch64 / IPQ60xx）

实测环境：`ImmortalWrt 25.12-SNAPSHOT`，`aarch64_cortex-a53`（qualcommax/ipq60xx），LAN `192.168.5.2`。

手动部署（不装 ipk，直接 scp 预编译二进制）：

```sh
scp wlocop_arm64 root@192.168.5.2:/usr/bin/wlocop
ssh root@192.168.5.2
chmod 0755 /usr/bin/wlocop
wlocop genca -out /etc/wlocop -www /www        # 生成 CA/叶子证书 + /www/wlocop-ca.mobileconfig
wlocop set --lat=39.9042 --lon=116.4074 --acc=25   # 先写坐标, 使服务启动即生效
setsid wlocop -listen :443 -upstream-dns 1.1.1.1:53 >/tmp/wlocop.log 2>&1 </dev/null &
# dnsmasq 劫持
uci add_list dhcp.@dnsmasq[0].address='/gs-loc.apple.com/192.168.5.2'
uci add_list dhcp.@dnsmasq[0].address='/gs-loc-cn.apple.com/192.168.5.2'
uci commit dhcp && /etc/init.d/dnsmasq restart
```

联调中踩到 / 确认的点：

- **交叉编译必须是 ELF**：Windows 上 `go build` 默认 `GOOS=windows` 会编出 PE（`MZ` 头），路由器报 `Exec format error`。必须用 `export GOOS=linux GOARCH=arm64`（CI 与 `Makefile` 已正确处理，Makefile 走 SDK 自带 go 默认即 linux）。
- **`:443` 空闲**：该机 uhttpd 只监听 `:80`（未开 HTTPS），wlocop 直接监听 `:443` 无冲突。
- **运行时坐标不热刷新**：wlocop 仅在启动时 `newStore` 读一次 `settings.json`。`wlocop set` 是外部进程写文件，**需重启服务才生效**（`pkill -f 'wlocop -listen'; setsid wlocop ...`）；选点页 `https://gs-loc.apple.com/wloc-ui/` 是运行时同进程写坐标，即时生效。
- **openssl s_client 测试假象**：`printf ... | openssl s_client` 因 stdin 立即 EOF 会过早断连，表现为 `/clls/wloc` 报 `context canceled`、选点页看似无响应——这**不是服务故障**（proxy 已连上真实 Apple）。正确验证用 `(printf '...'; sleep 3) | openssl s_client` 或 `uclient-fetch`。坐标查询 `GET /wloc-settings/save?action=query` 返回 `{"success":true,"latitude":...,"longitude":...}` 即证明 HTTP 层与坐标持久化正常。
- **dnsmasq 劫持生效**：`nslookup gs-loc.apple.com 127.0.0.1` → `192.168.5.2`。wlocop 上游走独立 DNS `1.1.1.1`，绕过本机劫持，不会自连。

验证结果：TLS 终结正确（证书 `CN=gs-loc.apple.com`，由 `wlocop Root CA` 签发）、坐标查询 API `200`、路由器直连真实 `gs-loc.apple.com:443` TLS 可达（proxy 上游链路 OK）、DNS 劫持生效。端到端坐标改写需 iPhone 安装并信任 CA 后触发真实 WLOC 请求验证。

持久化：上述为 `setsid` 手动启动，路由器重启会丢失。建议装 CI 产出的 ipk（`make` 出 `wlocop_*.ipk` + `luci-app-wlocop_*.ipk`），走 procd `init.d` 自动 genca + 劫持 + 保活。

---

## 已知限制

- 仅改网络定位（WiFi/基站），GPS 强信号时无效。
- 仅拦截 `gs-loc.apple.com` / `gs-loc-cn.apple.com`。
- CA 证书需手动在每台 iPhone 安装并完全信任。
- 苹果未对 `gs-loc.apple.com` 做证书固定（Surge 模块可用即证明），MITM 技术可行。
- **iOS 受信任资产版本**：已知版本 `1014` 会使这类 `gs-loc` 网络定位改写失效（证书信任本身仍正常）。若升级系统后定位不再变化，请先核对系统版本与受信任资产版本，不要误判为服务故障；规避方法见下节。

### 规避「受信任资产 1014」

苹果自 2026-11-04 前后通过 MobileAsset 下发 `PKITrustStore` 资产（`_ContentVersion = 1014`），新增了对 `gs-loc.apple.com` / `gs-loc-cn.apple.com` 的 AppleIssued 证书固定规则。它**不依赖系统大版本更新**，老系统同样会中招；而一旦设备已经升到 1014，屏蔽域名无法让它回退，必须先恢复出厂设置。

下发端点（macOS 实证，iOS 使用同一套 MobileAsset 框架）：

- `gdmf.apple.com/v2/assets` — 版本通告
- `updates.cdn-apple.com` — 资产包下载

**操作顺序（时间窗很关键）**

1. 恢复出厂设置，回到旧的受信任资产版本（例如 1013）。
2. **尽快**装好代理并导入下方规则、开启代理；恢复出厂后放任联网，很快会被静默升到 1014。
3. 核对：设置 → 通用 → 关于本机 → 证书信任设置，「受信任资产版本」应停在旧值。
4. 定期回该页面复查；一旦变成 1014，MITM 改写失效，需从第 1 步重来。

下列规则已包含 CDN 别名（`gdmf.v.aaplimg.com` / `mesu.g.aaplimg.com`），避免请求走边缘节点绕过屏蔽。

Surge / Stash 规则：

```text
DOMAIN-SUFFIX,gdmf.apple.com,REJECT
DOMAIN-SUFFIX,gdmf.v.aaplimg.com,REJECT
DOMAIN-SUFFIX,gdmf-ados.apple.com,REJECT
DOMAIN-SUFFIX,mesu.apple.com,REJECT
DOMAIN-SUFFIX,mesu.g.aaplimg.com,REJECT
DOMAIN-SUFFIX,gsra.apple.com,REJECT
DOMAIN-SUFFIX,xp.apple.com,REJECT
DOMAIN-SUFFIX,updates.cdn-apple.com,REJECT
DOMAIN-SUFFIX,updates-http.cdn-apple.com,REJECT
DOMAIN-SUFFIX,appldnld.apple.com,REJECT
DOMAIN-SUFFIX,secure-appldnld.apple.com,REJECT
DOMAIN-SUFFIX,swcdn.apple.com,REJECT
DOMAIN-SUFFIX,swscan.apple.com,REJECT
DOMAIN-SUFFIX,swdist.apple.com,REJECT
DOMAIN-SUFFIX,swdownload.apple.com,REJECT
DOMAIN-SUFFIX,skl.apple.com,REJECT
DOMAIN-SUFFIX,oscdn.apple.com,REJECT
DOMAIN-SUFFIX,osrecovery.apple.com,REJECT
DOMAIN-SUFFIX,wkms-public.apple.com,REJECT
```

Quantumult X / Loon 写法（放在 `[filter_local]` 段）：

```text
host,gdmf.apple.com,REJECT
host,gdmf.v.aaplimg.com,REJECT
host,gdmf-ados.apple.com,REJECT
host,mesu.apple.com,REJECT
host,mesu.g.aaplimg.com,REJECT
host,gsra.apple.com,REJECT
host,xp.apple.com,REJECT
host,updates.cdn-apple.com,REJECT
host,updates-http.cdn-apple.com,REJECT
host,appldnld.apple.com,REJECT
host,secure-appldnld.apple.com,REJECT
host,swcdn.apple.com,REJECT
host,swscan.apple.com,REJECT
host,swdist.apple.com,REJECT
host,swdownload.apple.com,REJECT
host,skl.apple.com,REJECT
host,oscdn.apple.com,REJECT
host,osrecovery.apple.com,REJECT
host,wkms-public.apple.com,REJECT
```

**副作用与边界**

- 这些域名同时承担系统/附加组件更新，屏蔽后设备将无法检查或安装系统更新（这也是目的）；通过 iPhone 给配对 Apple Watch 升级也会受影响。
- 只能阻断**新下发**，不能降级已安装的 1014；所谓「刷新定位流程」救不了已升级的设备。
- 社区反馈 iOS 27 正式版还有额外的 TLS/MITM 限制，单靠这组域名规则未必够用。
- 该信息来自社区对下发通道的逆向验证，并非 Apple 官方行为保证；请以设备上「受信任资产版本」的实际读数为准。

## License

MIT
