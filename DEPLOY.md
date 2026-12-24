# WLOC 路由器部署教程（wlocop 2.0 · 免 CA / 免 VPN）

> 目标：在 OpenWrt / ImmortalWrt 路由器上用 `wlocop` 2.0 做 Apple WLOC 网络定位的透明改写。
> 2.0 改用 **畸形叶证书（CVE-2026-114015）+ 真实源站证书链** 思路（移植部分来源于 CVE-2026-114015 公开 PoC；本版本位于独立分支 `v2.0.0-special`，不合并入 `main`）：
> 路由器 dnsmasq 把 5 个定位域名劫持到本机 → `wlocop` 在 `:443` 按 SNI 做 TLS 终结并转发真实 Apple → 改写 `/clls/wloc` 响应。
> **iPhone 无需安装描述文件 / 信任 CA / 连 VPN / 装代理 App**；v1 的 strongSwan、`ca.crt`、`wlocop-ca.mobileconfig`、`wlocop-reissue` 全部不再需要。

> ⚠️ **系统版本是第一道门槛**：仅适用于**尚未修复 CVE-2026-114015** 的 iOS / iPadOS
> （已修复：**27.3.1、18.7.13、17.7.12 及之后版本不可用**）。升级到这些版本的设备无法通过配置绕过。
> 另：2026‑11‑04 前后下发的 iOS 受信任资产 **1014** 会新增 `gs-loc` 证书固定规则，令此类 MITM 失效，详见仓库根 README。

---

## 〇、适用前提

| 项 | 要求 |
|---|---|
| 路由器架构 | 示例为 aarch64（本文示例路由器 `192.168.5.2`）；arm / mips / x86_64 同样支持 |
| 固件 | 自带 dnsmasq 的 OpenWrt / ImmortalWrt 即可，**无需 strongSwan**、无需编译额外内核模块 |
| iOS | 未修复 CVE-2026-114015 的版本 |
| 网络 | iPhone 的 DNS 走路由器（关掉 iCloud 专用代理 / DoH / 加密 DNS）；路由器本身能直连 `1.1.1.1:53` 与 Apple 源站 |
| 共存 | OpenClash（fake‑ip 模式）已实测不冲突：wlocop 只监听本机 443/8080/8463，劫持靠 dnsmasq 的 `address=`（在转发上游前生效） |

---

## 一、安装 wlocop 2.0

### 方式 A：Releases 安装包（推荐）

从 GitHub Releases 下载 `wlocop_2.0.0-1_*.ipk` 与 `luci-app-wlocop_*.ipk`（OpenWrt 25.12 为 `.apk`）：

```sh
scp wlocop_2.0.0-1_aarch64_generic.ipk luci-app-wlocop_*.ipk root@192.168.5.2:/tmp/
ssh root@192.168.5.2
opkg install /tmp/wlocop_2.0.0-1_aarch64_generic.ipk /tmp/luci-app-wlocop_*.ipk
# OpenWrt 25.12 (apk): apk add --allow-untrusted /tmp/wlocop-*.apk /tmp/luci-app-wlocop-*.apk
```

装包时 `uci-defaults/40_wlocop` 会自动完成：启用服务 + 把 5 个定位域名 `address=/<host>/<LAN_IP>` 写入 dnsmasq（幂等去重）+ 重启 dnsmasq。
之后确认服务在跑：

```sh
/etc/init.d/wlocop enable
/etc/init.d/wlocop start
logread -e wlocop | tail -n 20
```

### 方式 B：预编译单二进制（免构建）

仓库根 `wlocop/wlocop_arm64`（或 CI Release 里的 `wlocop_arm64` / `wlocop_arm`）是静态二进制：

```sh
scp wlocop/wlocop_arm64 root@192.168.5.2:/usr/bin/wlocop
ssh root@192.168.5.2 "chmod +x /usr/bin/wlocop && /usr/bin/wlocop -h"
```

用单二进制时需自行写 dnsmasq 劫持（或改用 §五 的代理模式），并手动常驻，见 §三。

### 升级 / 从 v1 迁移清理

覆盖安装新 ipk 后，v1 残留物可全部删除（2.0 不再读取）：

```sh
rm -f /etc/wlocop/ca.crt /etc/wlocop/ca.key \
      /etc/wlocop/gs-loc.apple.com.crt /etc/wlocop/gs-loc.apple.com.key \
      /www/wlocop-ca.mobileconfig /usr/bin/wlocop-reissue /etc/swanctl/swanctl.conf
uci -q delete wlocop.@wlocop[0].vip; uci -q delete wlocop.@wlocop[0].vip_dev
uci -q delete wlocop.@wlocop[0].vpn_server; uci -q delete wlocop.@wlocop[0].cert; uci -q delete wlocop.@wlocop[0].key
uci commit wlocop
```

iPhone 上也建议到 `设置 → 通用 → VPN与设备管理` 移除旧的 wlocop 描述文件与 VPN。
旧的 dnsmasq 劫持如果指向 v1 的隧道 VIP（`10.7.0.1`），按 §四 重新写成路由器 LAN IP（`40_wlocop` 只会**追加**新条目，不删旧的）。

---

## 二、固件内置（可选，免手动安装）

在编译树 `feeds.conf` 加：

```
src-git wlocop https://github.com/563617356/luci-ly-wlocop.git
```

```sh
./scripts/feeds update wlocop
./scripts/feeds install -a -p wlocop
```

`.config` 追加：

```
CONFIG_PACKAGE_wlocop=y
CONFIG_PACKAGE_luci-app-wlocop=y
```

重新编译刷机即可；首次开机 `uci-defaults` 自动完成劫持与启用，**无需任何证书 / VPN 初始化**。

---

## 三、服务与参数

`/etc/config/wlocop` 默认值：

| 选项 | 默认 | 说明 |
|---|---|---|
| `enabled` | `1` | 启用服务 |
| `listen` | `:443` | TLS 拦截监听（dnsmasq 把 5 个域名劫持到 LAN IP 的 443） |
| `proxy_listen` | `0.0.0.0:8463` | 可选 HTTP CONNECT 代理；留空关闭 |
| `upstream_dns` | `1.1.1.1:53` | 解析真实源站用（绕过本机 dnsmasq 劫持）；**不能是路由器自身** |
| `admin_listen` | `0.0.0.0:8080` | 选点页 / 设置 API 监听；留空关闭 |
| `admin_token` | 空 | 仅约束 `/admin/*` 接口 |
| `settings` | `/etc/wlocop/settings.json` | 坐标持久化 |
| `route` | `/etc/wlocop/route.json` | GPX 轨迹持久化 |
| `control` | `0` | 置 1 为对照调试：发可解析自签证书（正常系统会拒绝），仅排障 |

等价命令行（调试时前台跑，日志直接看终端）：

```sh
/usr/bin/wlocop -listen :443 -proxy-listen 0.0.0.0:8463 \
  -upstream-dns 1.1.1.1:53 -admin-listen 0.0.0.0:8080 \
  -settings /etc/wlocop/settings.json -route /etc/wlocop/route.json \
  -lan-ip 192.168.5.2
```

修改 UCI 后：`uci commit wlocop && /etc/init.d/wlocop reload`。

---

## 四、确认 DNS 劫持（核心，唯一必须的网络条件）

2.0 需要把 **5 个域名** 劫持到路由器 LAN IP（`40_wlocop` 已自动做过；手工核对如下）：

```
gs-loc.apple.com
gs-loc-cn.apple.com
gsp-ssl.ls.apple.com
bluedot.is.autonavi.com
bluedot.is.autonavi.com.gds.alibabadns.com
```

```sh
uci show dhcp | grep -E 'address='          # 应看到 5 条 /<host>/192.168.5.2
# 若缺失或有 v1 残留（如 10.7.0.1）：
for h in gs-loc.apple.com gs-loc-cn.apple.com gsp-ssl.ls.apple.com \
         bluedot.is.autonavi.com bluedot.is.autonavi.com.gds.alibabadns.com; do
  uci -q del_list dhcp.@dnsmasq[0].address="/$h/10.7.0.1"
  uci -q del_list dhcp.@dnsmasq[0].address="/$h/192.168.5.2"
  uci add_list dhcp.@dnsmasq[0].address="/$h/192.168.5.2"
done
uci commit dhcp && /etc/init.d/dnsmasq restart

nslookup gs-loc.apple.com 127.0.0.1        # 应返回 192.168.5.2
```

> **为什么 2.0 不再需要隧道 VIP**：v1 的 `10.7.0.1` 是为了让 iOS 在 VPN 里安装 `utun` 路由。2.0 没有 VPN，手机直接走 LAN 访问路由器 `:443`，
> 因此劫持目标就是路由器 LAN IP。这样也不需要动防火墙（OpenClash 的 `ip daddr @localnetwork return` 会放行到本机的流量）。
>
> **别把 8080 暴露到公网**：选点页与设置 API 无鉴权，仅供 LAN 内手机/电脑访问。

---

## 五、两种接入方式

### 方式 A：dnsmasq 劫持（默认，iPhone 零配置）

手机 DNS 走路由器即可；`wlocop` 在 `:443` 读取 ClientHello 的 SNI：

- SNI 命中 5 个定位域名 → 用畸形叶证书 + 真实源站证书链终结 TLS，HTTP/1.1 转发真实 Apple，仅改写 `/clls/wloc` 的 200 响应；
- SNI 未命中 → 按 SNI 原样 TCP 透传到真实源站，不影响其它 HTTPS。

同时 8080 端口与 443 上的 `/wloc-ui/` 都提供选点页。无需任何 iPhone 设置。

### 方式 B：HTTP CONNECT 代理（可选，手机开了 DoH / 代理时用）

如果 iPhone 开了 iCloud 专用代理、加密 DNS（DoH）或专用代理导致 dnsmasq 劫持不生效：

- iPhone `设置 → 无线局域网 → 当前 Wi‑Fi → 配置代理 → 手动`：服务器填 `192.168.5.2`，端口 `8463`；
- 或 Surge / Quantumult X / Loon 等把 `192.168.5.2:8463` 作为链式代理。

代理只对 CONNECT 目标命中 5 个定位域名时做 MITM，其余目标直通隧道；`proxy_listen` 留空即关闭。

---

## 六、设置目标坐标

任选一种（都读写同一份 `/etc/wlocop/settings.json`，服务按 mtime 热刷新，**无需重启**）：

1. **LuCI**：`http://192.168.5.2` → **服务 → WLOC 虚拟定位** → 纬度 / 经度 / 精度 / 海拔 / 垂直精度 / 随机扰动半径 → 「保存坐标」。
2. **选点页**（iPhone Safari 或电脑）：`http://192.168.5.2:8080/`，地图点选 / 粘贴高德·Apple·Google 链接 / 地名搜索。
3. **CLI**：

```sh
/usr/bin/wlocop set --lat=39.9042 --lon=116.4074 --acc=4 --altitude=480 --vacc=10 --random-radius=0
/usr/bin/wlocop set --lat=39.9109 --lon=116.4038 --datum gcj02   # 高德/腾讯 GCJ-02 先纠偏
/usr/bin/wlocop get
/usr/bin/wlocop clear                                             # 停用并删除 settings.json
```

4. **HTTP API**：

```sh
curl "http://192.168.5.2:8080/wloc-settings/save?lat=39.9042&lon=116.4074&acc=4&altitude=480&vacc=10&randomRadius=0"
curl "http://192.168.5.2:8080/wloc-settings/save?action=query"
curl "http://192.168.5.2:8080/wloc-settings/save?action=clear"
```

要点：

- **坐标必须设成异地值**（如北京设上海），设成真实位置看不出变化，容易误判“没生效”。
- `randomRadius=300` 表示每次响应在目标点 300m 圆盘内随机偏移，避免坐标钉死在一个点。
- 海拔默认 480 m（对齐上游 `AppWLocLockParameters`）；`elevation` 接口 / 选点页「查海拔」可查真实地形海拔。
- GPX 轨迹模拟：`wlocop gpx import --file=route.gpx --speed=10 --mode=loop`，`play/pause/resume/stop/clear/status` 控制；轨迹播放中覆盖静态坐标。

---

## 七、iPhone 侧触发与验证（零安装）

1. 关闭「定位服务」→ 打开飞行模式等约 10 秒（确认 Wi‑Fi 断开）→ 关飞行模式 → 重新打开「定位服务」；
2. 或室内打开「地图」「天气」App 等 10~30 秒触发 WLOC 查询；
3. 路由器上验证：

```sh
logread -e wlocop | tail -n 30
```

成功标志（依次出现）：

```
[tls] 使用畸形证书 MITM（真实证书链 N 张）
[tls] 握手成功 ...
[patch] 已改写 WLOC ... 扰动=..m
```

LuCI「运行状态」里 **MITM 握手成功 / WLOC 改写命中** 计数上涨，地图蓝点跳到目标坐标即成功。

| 日志现象 | 含义 / 排查 |
|---|---|
| `[tls] 使用畸形证书 MITM（真实证书链 N 张）` | SNI 命中且抓到源站证书链 → 正常 |
| 只有 `TLS 握手失败`，无握手成功 | iOS 可能已修复 CVE-2026-114015（27.3.1 / 18.7.13 / 17.7.12+）；或临时开了 `control=1` 对照模式 |
| 从未出现 MITM 日志 | dnsmasq 劫持没生效（`nslookup gs-loc.apple.com 127.0.0.1` 不为 LAN IP），或手机不走路由器 DNS（专用代理 / DoH / 蜂窝数据） |
| `TLS handshake error ... EOF` 且无命中 | 劫持目标仍是 v1 的 `10.7.0.1` 或错误 IP → 按 §四 重写 dnsmasq |
| 改写命中上涨但地图没动 | 触发时机没到（开关飞行模式 / 重启手机）；坐标与真实位置相同；或受信资产 1014 干扰 |
| 改写正常但偶尔 502 | 检查 `upstream_dns` 是否可用且不是路由器自身；程序已禁用上游长连接避免源站断连 |

对照验证 `-control`：临时 `uci set wlocop.@wlocop[0].control='1'; uci commit; /etc/init.d/wlocop reload`，
此时下发可解析的自签证书，正常 iOS 会直接拒绝（证明 iOS 侧 TLS 校验仍在生效）；排查完改回 `0`。

---

## 八、为什么 2.0 不再需要 VPN / 描述文件

- v1 依赖「iPhone 信任路由器自签 CA」：但 `locationd` 不认用户安装的 CA（系统进程不在用户信任域），
  所以必须借 iOS 原生 VPN + 描述文件把 CA 信任延伸到隧道内系统流量，还要应付 VPN 路由 / OnDemand / payload 配置问题。
- 2.0 利用 **CVE-2026-114015**：TLS 握手下发“无法解析的畸形叶证书 + 真实源站证书链”。
  未修复的 iOS 解析畸形叶失败后会跳过它，把紧随其后的**真实源站证书**当作 leaf 校验，而该链由 Apple 自己的根签发，
  系统进程天然信任 → TLS 通过，路由器得以解密 HTTP/1.1 请求并改写 `/clls/wloc`。
- 因此：不需要 CA、不需要描述文件、不需要 VPN（也就没有 v1 的 `local_ts` 落在 LAN 网段、VIP 路由、`AuthName` 弹窗等坑）。
- 代价：Apple 修复该 CVE 后立即失效；这是协议层绕过，不涉及绕过系统完整性保护。

---

## 九、干净卸载 / 回退

```sh
/etc/init.d/wlocop stop
/etc/init.d/wlocop disable
opkg remove luci-app-wlocop wlocop        # apk: apk del luci-app-wlocop wlocop
# 清掉 dnsmasq 劫持
for h in gs-loc.apple.com gs-loc-cn.apple.com gsp-ssl.ls.apple.com \
         bluedot.is.autonavi.com bluedot.is.autonavi.com.gds.alibabadns.com; do
  uci -q del_list dhcp.@dnsmasq[0].address="/$h/192.168.5.2"
done
uci commit dhcp && /etc/init.d/dnsmasq restart
rm -rf /etc/wlocop /etc/rc.d/S99wlocop /etc/rc.d/K10wlocop
```
