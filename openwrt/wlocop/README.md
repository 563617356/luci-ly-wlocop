# wlocop 2.0 — OpenWrt 上的 Apple WLOC 网络定位改写服务

基于 [luci-ly-wlocop](https://github.com/563617356/luci-ly-wlocop) v1.x 升级，移植部分**仅在此声明来源于 CVE-2026-114015 公开 PoC**（2.0 位于独立分支 `v2.0.0-special`，`main` 保持 v1 主线，不合并）：

- 路由器 dnsmasq 把 **5 个定位域名** 劫持到本机 → `wlocop` 在 `:443` 按 SNI 命中才做 TLS 终结，其余域名按 SNI 直通源站。
- **畸形叶证书（CVE-2026-114015）+ 真实源站证书链**：iPhone **无需安装 CA / 描述文件 / VPN**（未修复系统会跳过畸形叶，改用真实源站证书链校验通过）。
- 仅改写 `/clls/wloc` 响应里的坐标 / 精度 / 海拔（质心平移保留 AP 几何），支持 **randomRadius 随机扰动**、GCJ-02 纠偏、地形海拔、GPX 轨迹模拟。
- 可选 **HTTP CONNECT 代理** `:8463`（Wi‑Fi 手动代理 / Surge 等链式代理），不依赖 dnsmasq 劫持。
- 选点页 / 设置 API 在 `:8080`（`http://<路由器LAN_IP>:8080/`），服务每次读取 `settings.json` 按 mtime 热刷新，CLI / 页面 / LuCI 改完即刻生效，无需重启。

> ⚠️ 仅适用于**尚未修复 CVE-2026-114015** 的 iOS / iPadOS（已修复版本：27.3.1 / 18.7.13 / 17.7.12 及之后不可用）。
> 仅改 Wi‑Fi / 基站网络定位（GPS 强信号时无效）。请仅用于自己拥有或获明确授权的设备与网络。

---

## 包构成

| 文件 | 说明 |
|---|---|
| `Makefile` | 版本 `2.0.0`；按 `$(ARCH)` 自动选 `GO_ARCH`（aarch64→arm64、arm→arm/7、mips/mipsel→softfloat、x86_64→amd64）；`CGO_ENABLED=0` 纯标准库 |
| `src/` | 自包含 Go 源码（与仓库根 `wlocop/` 同步，含 `attacker.go` / `clienthello.go` / `mitm.go` 及测试） |
| `files/etc/config/wlocop` | UCI 默认配置（见下表） |
| `files/etc/init.d/wlocop` | procd 启动脚本；从 UCI 组装参数，自动读取 LAN IP 传入 `-lan-ip` |
| `files/etc/uci-defaults/40_wlocop` | 首次启动：启用服务 + 把 5 个域名 `address=/<host>/<LAN_IP>` 幂等写入 dnsmasq 并重启 |

2.0 已**移除** v1 的 `wlocop-reissue`、`swanctl.conf`、`genca` 子命令与 CA / mobileconfig 相关逻辑。

---

## 方式一：使用 Releases 安装包（推荐）

从 GitHub Releases 下载 `wlocop_2.0.0-1_*.ipk` 与 `luci-app-wlocop_*.ipk`（OpenWrt 25.12 另有 `.apk`）：

```sh
opkg update
opkg install ./wlocop_2.0.0-1_aarch64_generic.ipk ./luci-app-wlocop_*.ipk
# OpenWrt 25.12 (apk): apk add --allow-untrusted ./wlocop-2.0.0-r1.apk ...
```

安装后 `uci-defaults/40_wlocop` 自动启用服务、写入 5 条 dnsmasq 劫持并重启 dnsmasq；随后：

```sh
/etc/init.d/wlocop enable
/etc/init.d/wlocop start
```

> 从 v1 升级：直接覆盖安装即可，旧的 `/etc/wlocop/ca.*`、`gs-loc.apple.com.*`、`/www/wlocop-ca.mobileconfig`、strongSwan 配置都可删除；旧的 dnsmasq 劫持若指向 VIP（`10.7.0.1`）会被更新为 LAN IP，旧的 `vip`/`vip_dev` UCI 项不再使用。

## 方式二：OpenWrt SDK 编译 ipk

```sh
# 在 OpenWrt SDK 根目录
mkdir -p package/network/wlocop
cp -r /path/to/luci-ly-wlocop/openwrt/wlocop/* package/network/wlocop/
export PATH=$PATH:$(go env GOROOT)/bin      # Go 1.22+
make package/network/wlocop/compile V=s     # 架构按 SDK 的 $(ARCH) 自动选择
# 可选覆盖：make package/network/wlocop/compile V=s GO_ARCH=arm64
# 产物：bin/packages/<arch>/base/wlocop_2.0.0-1_<arch>.ipk
```

## 方式三：直接用预编译二进制（免 SDK）

仓库根 `wlocop/wlocop_arm64`（CI 也会随 tag 发布 `wlocop_arm64` / `wlocop_arm`）为静态二进制：

```sh
scp wlocop/wlocop_arm64 root@<路由器IP>:/usr/bin/wlocop
ssh root@<路由器IP> "chmod +x /usr/bin/wlocop && /usr/bin/wlocop -h"
```

单二进制运行时手动配置：

```sh
# 劫持 5 个域名（或不用劫持、改用 -proxy-listen 0.0.0.0:8463 的 HTTP 代理模式）
for h in gs-loc.apple.com gs-loc-cn.apple.com gsp-ssl.ls.apple.com \
         bluedot.is.autonavi.com bluedot.is.autonavi.com.gds.alibabadns.com; do
  uci add_list dhcp.@dnsmasq[0].address="/$h/<路由器LAN_IP>"
done
uci commit dhcp && /etc/init.d/dnsmasq restart

/usr/bin/wlocop -listen :443 -upstream-dns 1.1.1.1:53 \
  -admin-listen 0.0.0.0:8080 -proxy-listen 0.0.0.0:8463 \
  -settings /etc/wlocop/settings.json -route /etc/wlocop/route.json \
  -lan-ip <路由器LAN_IP>
```

---

## 使用步骤

1. **设置目标坐标**（任选其一，写入同一份 `/etc/wlocop/settings.json`）：
   - 路由器 LuCI：**服务 → WLOC 虚拟定位**（纬度 / 经度 / 精度 / 海拔 / 垂直精度 / 扰动半径）；
   - 手机或电脑浏览器打开 `http://<路由器LAN_IP>:8080/`（Leaflet 选点页）；
   - CLI：`wlocop set --lat=39.9042 --lon=116.4074 --acc=4 --altitude=480 --vacc=10 --random-radius=0`
2. **确认劫持生效**：路由器上 `nslookup gs-loc.apple.com 127.0.0.1` 应返回路由器 LAN IP。
3. **触发 iPhone 网络定位**：关「定位服务」→ 开关一次飞行模式 → 重新开「定位服务」→ 等 10~30 秒（或室内打开地图 / 天气 App）。
4. **验证**：`logread -e wlocop` 或 LuCI 运行状态看到 `[patch] 已改写 WLOC` 且「WLOC 改写命中」计数上涨；地图蓝点跳到目标坐标。
5. **停用**：LuCI 点「清除（停用定位）」，或 `wlocop clear`。

使用提示：

- 坐标一定要设成**异地值**才能观察出改写效果；设成真实位置会误判“没生效”。
- **可选代理模式**：若 iPhone 开了 DoH / 专用代理或不想用 dnsmasq 劫持，可在 iPhone Wi‑Fi 里手动代理设为 `路由器LAN_IP:8463`（只 MITM 这 5 个域名，其余 CONNECT 直通）。
- 选点页 / 设置 API **无鉴权**且默认监听 `0.0.0.0:8080`，请勿把 8080 暴露到公网；`admin_token` 只约束 `/admin/*` 旧管理接口。

---

## UCI 配置（`/etc/config/wlocop`）

| 选项 | 默认值 | 说明 |
|---|---|---|
| `enabled` | `1` | 是否启动服务 |
| `listen` | `:443` | TLS 拦截监听地址（dnsmasq 把 5 个域名劫持到路由器 LAN IP 的 443） |
| `proxy_listen` | `0.0.0.0:8463` | 可选 HTTP CONNECT 代理监听；留空关闭 |
| `upstream_dns` | `1.1.1.1:53` | 解析真实源站用（绕过本机 dnsmasq 劫持，否则会自连）；必须不是路由器自身 |
| `admin_listen` | `0.0.0.0:8080` | 选点页 / 设置 API 监听；留空关闭 |
| `admin_token` | 空 | `/admin/*` 管理接口令牌（`?token=` 或 `X-Token`） |
| `settings` | `/etc/wlocop/settings.json` | 坐标持久化文件 |
| `route` | `/etc/wlocop/route.json` | GPX 轨迹持久化文件 |
| `control` | `0` | 置 `1` 为对照调试：下发可解析的自签证书（正常系统会直接拒绝），仅排障用 |

修改后：`uci commit wlocop && /etc/init.d/wlocop reload`（LuCI 保存会自动 reload）。

## 服务启动参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `-listen` | `:443` | TLS 拦截监听；空字符串关闭 |
| `-proxy-listen` | 空（UCI 默认 `0.0.0.0:8463`） | 可选 HTTP CONNECT 代理监听 |
| `-admin-listen` | `0.0.0.0:8080` | 选点页 / 设置 API 监听 |
| `-admin-token` | 空 | 仅约束 `/admin/*` |
| `-upstream-dns` | `1.1.1.1:53` | 上游 DNS（解析真实源站 + 抓取源站证书链） |
| `-settings` / `-route` | `/etc/wlocop/settings.json` / `route.json` | 持久化文件 |
| `-control` | `false` | 对照调试模式 |
| `-lan-ip` | 自动探测 | 覆盖 LAN IP（日志 / 页面域名提示）；init.d 会传当前 LAN IP |

## CLI 与 HTTP 接口

```sh
wlocop set --lat=39.9042 --lon=116.4074 --acc=4 --altitude=480 --vacc=10 --random-radius=300
wlocop set --lat=39.9109 --lon=116.4038 --datum gcj02     # 高德/腾讯 GCJ-02 先纠偏
wlocop get; wlocop clear
wlocop elevation --lat=39.9087 --lon=116.3975             # 地形海拔查询
wlocop gpx import --file=route.gpx --speed=10 --mode=loop # GPX 轨迹模拟
wlocop gpx play|pause|resume|stop|clear|status
```

设置 API（兼容 v1 `/wloc-settings/save` 与兼容别名 `/reloc-settings/save`，`GET`/`OPTIONS`，CORS `*`）：

```sh
curl "http://<路由器LAN_IP>:8080/wloc-settings/save?lat=39.9042&lon=116.4074&acc=4&altitude=480&vacc=10&randomRadius=0"
curl "http://<路由器LAN_IP>:8080/wloc-settings/save?action=query"
curl "http://<路由器LAN_IP>:8080/wloc-settings/save?action=clear"
```

其余接口：`/` 与 `/wloc-ui/` 选点页、`/healthz`、`/wloc-settings/elevation`、`/wloc-settings/gpx/{import,status,control}`、旧管理接口 `/admin/set` 与 `/admin/status`。完整参数与响应格式见仓库根 [README.md](../../README.md)。

---

## LuCI 配置界面

随包 `luci-app-wlocop` 提供，安装后路由器 Web 出现 **服务 → WLOC 虚拟定位**（菜单依赖 `luci-app-wlocop` ACL）：

- **服务配置**（UCI 表单）：启用、监听、代理监听、上游 DNS、管理监听/令牌；保存即 commit 并 reload 服务。
- **虚拟定位坐标**：纬度 / 经度 / 精度 / 海拔 / 垂直精度 / 随机扰动半径，经 `/usr/bin/wlocop get|set|clear` 读写 `settings.json`（与选点页共用同一份文件），另有海拔查询、GPX 轨迹导入/播放、中英文切换与运行状态统计（MITM 握手成功 / WLOC 改写命中 / TLS 握手失败）。

---

## 真机联调与排障

```sh
logread -e wlocop                      # 或 cat /tmp/wlocop.log（手动前台运行）
/etc/init.d/wlocop status
nslookup gs-loc.apple.com 127.0.0.1    # 应返回路由器 LAN IP
netstat -lntp | grep -E ':(443|8080|8463)'   # 或 ss -lntp
```

| 日志 / 现象 | 含义与排查 |
|---|---|
| `[tls] 使用畸形证书 MITM（真实证书链 N 张）` | SNI 命中且抓到源站证书链，MITM 正常工作 |
| `[tls] 握手成功 ...` | TLS 层通过（未修复系统已顺延校验真实链） |
| `[patch] 已改写 WLOC ... 扰动=..m` | 响应坐标已改写，坐标生效 |
| 只有 `TLS 握手失败`，无握手成功 | 系统可能已修复 CVE-2026-114015；或开着 `control=1` 对照模式 |
| 从无 MITM 日志、`nslookup` 也不对 | dnsmasq 劫持未生效（检查 `uci show dhcp | grep address`），或手机未走路由器 DNS |
| `TLS handshake error ... EOF` 且 443 无命中 | dnsmasq 把域名劫持到了错误地址（v1 残留 `10.7.0.1` 等）；`uci-defaults` 重新执行或手改 dnsmasq 后重启 |
| 改写命中上涨但地图没动 | 触发时机未到：开关飞行模式重建网络定位；坐标设成异地值；iOS 受信资产 1014+ 干扰见根 README |
| 上游报错 / 502 | `upstream_dns` 不能是路由器自身；路由器需能直连 `1.1.1.1:53` 与 Apple `*.apple.com` |

> 实测 iPhone locationd 的 SNI 可能是 `gs-loc-cn.apple.com`（国行）或 `gsp-ssl.ls.apple.com`；2.0 已全部覆盖，其余 SNI 直通不做 MITM。
