# WLOC 路由器部署教程（含 iOS 原生 VPN 信任）

> 目标：在 OpenWrt / ImmortalWrt 路由器上用 `wlocop` 做 Apple WLOC 网络定位的透明改写，
> 让 **iPhone（iOS ≤ 27 beta5）** 经「系统原生 VPN + 自签 CA」信任假证书后也能被改写坐标。
> 已实测路由器端 100% 正常，与 OpenClash 共存无冲突。

---

## 〇、适用前提

| 项 | 要求 |
|---|---|
| 路由器架构 | aarch64（如 qualcommax/ipq60xx，本文示例 `192.168.5.2`） |
| 固件 | 自编译 ImmortalWrt 25.12，需含 **strongswan** 服务端（见 §一） |
| iPhone | **iOS ≤ 27 beta5**（Apple 在 27 beta6 封堵了「原生 VPN + 用户 CA 信任 locationd」机制） |
| wlocop | 已编译的 `wlocop` 二进制（见 §二） |
| 共存 | OpenClash（fake-ip 模式）已核实不冲突，靠 **dnsmasq 静态 address + VIP + firewall 放行**（见 §五之二） |

> ⚠️ **iOS 版本是第一道门槛**：若 iPhone 已是 ≥ 27 beta6，加 VPN 也救不活，须走越狱注入系统 CA 或 fork OpenHRTT App。
>
> 📌 **本文里的 `192.168.5.2` / `192.168.5.1` / `br-lan` / `10.7.0.1` 全部只是示例**。
> **1.1.02 起包内所有地址都由 `wlocop-env` 运行时自动探测**，换路由器、换 LAN/WAN 网段、
> 换网桥名、换后台管理 IP 都无需手改配置；实际值以 `wlocop-env show` 输出为准。见 §五之二。

### 1.1.03 打包层修复（真机装包暴露的 3+1 个缺陷）

| 项 | 1.1.02 及更早 | 1.1.03 |
|---|---|---|
| 包架构 | 只有 armsr/armv8 SDK 出的 `aarch64_generic`；真实路由器 `apk add` 报 `arch mismatch / uninstallable`，得手工往 `/etc/apk/arch` 追加 | CI 同时出 **aarch64_generic** 与 **aarch64_cortex-a53**（qualcommax SDK）两套；ipq60xx / ipq807x 等真机直接装文件名含 `aarch64_cortex-a53` 的包 |
| strongSwan 配置 | 包自带 `/etc/swanctl/swanctl.conf`，与 `strongswan-swanctl` 冲突（apk RC=1，VPN 段其实没写进去） | 改为 `/etc/swanctl/conf.d/wlocop.conf` 片段，不碰主 conf（主 conf 有 `include conf.d/*.conf`） |
| 自适应同步目标 | `env.sh` 默认同步主 conf，改成 conf.d 后换网段不跟随 | 默认同步 conf.d 片段；仍兼容旧版把配置写在主 conf 的情况 |
| 服务端证书（顺带补） | 首次装包后必须手工 `cp` 三份证书到 `/etc/swanctl/x509ca`、`x509`、`private`，重装即丢 | `init.d/wlocop` 每次启动幂等同步证书并 `swanctl --load-all`，装完包 IKEv2 即可用 |

> Release 里 LuCI 界面包是 `ARCH=all`，两套 SDK 下同名，只保留一份；主程序包按架构区分。

---

## 一、固件需含的 strongswan 包

在 `make menuconfig` → `Network → VPN → strongswan` 勾选，或直接在你的 `.config` 追加：

```
# IKEv2 守护进程本体 + 配置工具（这两个是独立包，必须显式勾！）
CONFIG_PACKAGE_strongswan-charon=y
CONFIG_PACKAGE_strongswan-swanctl=y
# 元包：拉起 libstrongswan 与常用 plugin 集合
CONFIG_PACKAGE_strongswan-default=y
# 我们 conf.d/wlocop.conf 里用 aes256gcm16 提案，default 不含 gcm，必须显式加
CONFIG_PACKAGE_strongswan-mod-gcm=y
# EAP-MSCHAPv2 服务端所需
CONFIG_PACKAGE_strongswan-mod-eap-mschapv2=y
CONFIG_PACKAGE_strongswan-mod-eap-identity=y
CONFIG_PACKAGE_strongswan-mod-resolve=y
CONFIG_PACKAGE_strongswan-mod-openssl=y
CONFIG_PACKAGE_strongswan-mod-kernel-netlink=y
CONFIG_PACKAGE_strongswan-mod-vici=y
```

（已写入 `openwrt-ci-roccs` 仓库的 `configs/JDCloud.config`，可直接复用。）

> ⚠️ **血泪坑（实测）**：OpenWrt 里 `CONFIG_PACKAGE_strongswan=y` **只是 libstrongswan 库**。只勾它的话固件会刷出一个"看起来装了 strongswan、也有 mod"，但 `swanctl: not found`、没有任何 IKE daemon 的残废状态——`apk info | grep strongswan` 能列出一堆包，全盘 `find` 却找不到 charon。**必须同时勾 `strongswan-charon`（守护进程）+ `strongswan-swanctl`（工具）**，二者量都不在元包里。
>
> 另外注意：procd 固件用 `strongswan-mod-charon`，**不要**选 `strongswan-mod-charon-systemd`。

刷机后自检：

```bash
which swanctl charon            # 应返回 /usr/sbin/swanctl 与 IKE daemon 路径
ps | grep charon                # 应看到 /usr/lib/ipsec/charon
netstat -lnup | grep -E ':(500|4500) '   # charon 应监听 UDP 500/4500
```

---

## 二、准备 wlocop 二进制

从本仓库编译（需 Go 1.22+）：

```bash
cd wlocop
GOOS=linux GOARCH=arm64 go build -ldflags "-s -w" -o wlocop_arm64 .
```

把 `wlocop_arm64` scp 到路由器 `/usr/bin/wlocop` 并加执行权限：

```bash
scp wlocop_arm64 root@192.168.5.2:/usr/bin/wlocop
ssh root@192.168.5.2 "chmod +x /usr/bin/wlocop && /usr/bin/wlocop -version"
```

---

## 三、一键在路由器上生成 CA + 证书 + 配置文件

SSH 进路由器，创建目录并生成：

```bash
ssh root@<路由器后台 IP>

mkdir -p /etc/wlocop /etc/swanctl/x509ca /etc/swanctl/x509 /etc/swanctl/private

# 生成 Root CA + gs-loc.apple.com 叶子证书 + 自签 mobileconfig（含 IKEv2 VPN payload）
# -server 必须显式传: 二进制里的默认值只是早期示例地址, 不传会写错 RemoteAddress / IP SAN
SERVER="$(wlocop-env vpn-server)"          # 自动探测 LAN IP (或配置的 WAN IP / 固定值)
/usr/bin/wlocop genca -server "$SERVER" -out /etc/wlocop -www /www
```

> **参数名注意**：是 `-out`（证书目录）和 `-www`（mobileconfig 输出目录），**不是** `-outDir`。
> 包装好的 ipk 不需要手动跑这条：`init.d/wlocop` 每次启动都会自动用探测到的地址调用 `genca`。
> mobileconfig 默认输出到 `-www` 指定的目录（示例 `/www/wlocop-ca.mobileconfig`），
> 这样 iPhone 可直接访问 `http://<路由器IP>/wlocop-ca.mobileconfig` 下载安装。
>
> ⚠️ **必须是 `http`，不是 `https`**：wlocop 自己占用了 **443**（这是它做 TLS 终结的端口），
> uhttpd 只监听 **80**。用 https 访问会连到 wlocop，返回 `Not Found` 而非描述文件。

`genca` 会产出：

```
/etc/wlocop/ca.crt            # wlocop Root CA（MITM 用）
/etc/wlocop/ca.key
/etc/wlocop/gs-loc.apple.com.crt   # 叶子证书
                             #   SAN = gs-loc.apple.com, gs-loc-cn.apple.com, IP:<-server 指定的地址>
/etc/wlocop/gs-loc.apple.com.key
/www/wlocop-ca.mobileconfig        # 含 CA + IKEv2 VPN 两段（注意落在 -www 指定的目录）
```

> **证书 SAN 为什么必须带 IP**：mobileconfig 里 VPN 的 `RemoteAddress` 写的是 LAN IP，iOS 会校验证书 SAN 是否与该地址匹配。
> 叶子证书若只有 DNS SAN，iPhone 连 IKEv2 时会报「服务器证书不受信任」而握手失败。
> `genca -server <IP>` 会自动把该 IP 加进叶子证书的 IP SAN——**务必带 `-server` 参数**。

把证书复制到 strongswan 目录（**文件名必须与 `conf.d/wlocop.conf` 里 `certs =` 引用的保持一致**）。
1.1.03 起 `init.d/wlocop` 每次启动会幂等自动完成这一段并 `swanctl --load-all`，装包后无需手敲：

```bash
cp /etc/wlocop/ca.crt                 /etc/swanctl/x509ca/ca.crt
cp /etc/wlocop/gs-loc.apple.com.crt   /etc/swanctl/x509/gs-loc.apple.com.crt
cp /etc/wlocop/gs-loc.apple.com.key   /etc/swanctl/private/gs-loc.apple.com.key
chmod 600 /etc/swanctl/private/gs-loc.apple.com.key
```

> 若不小心改成别的名字（如 `wlocop-server.crt`），必须同步改 `/etc/swanctl/conf.d/wlocop.conf` 里的
> `local { certs = ... }`，否则 `swanctl --load-all` 会报找不到证书。

---

## 四、放置 strongswan 配置

> ⚠️ **本节是早期手动联调记录**（示例里 `local_addrs = 192.168.5.2`、`local_ts` 用 LAN IP，
> 属于已被 §五之一 VIP 方案取代的旧写法，仅用于理解 IKEv2 配置结构，勿照抄）。
>
> **1.1.03 起请直接装包**：包内文件是 `openwrt/wlocop/files/etc/swanctl/conf.d/wlocop.conf`，
> 安装到路由器 `/etc/swanctl/conf.d/wlocop.conf`。主 `/etc/swanctl/swanctl.conf` 属于
> `strongswan-swanctl` 包，1.1.02 及更早版本直接打包覆盖它，apk 会报
> `trying to overwrite ... owned by strongswan-swanctl`（RC=1），结果 VPN 段根本没写进去。
> 官方主 conf 末尾本就有 `include conf.d/*.conf`，片段会自动加载；四处地址由
> `wlocop-env` 运行时自适应，不要手工改占位 IP。
>
> 从 1.1.02 升级、且曾手工建过 `conf.d/wlocop.conf` 的机器：若安装后出现
> `wlocop.conf.apk-new`，是 apk 保留了已有文件，旧文件本身可用，按需决定是否替换。

历史示例（仅供对照字段）：

```ini
connections {
    wloc-vpn {
        local_addrs  = 192.168.5.2
        pools        = wloc-pool
        send_cert    = always
        local {
            auth = pubkey
            certs = wlocop-server.crt
            id = 192.168.5.2
        }
        remote {
            auth = eap-mschapv2
            eap_id = %any
        }
        children {
            wloc-net {
                local_ts = 192.168.5.2/32      # 只把本机推进隧道
                esp_proposals = aes256gcm16-prfsha256-ecp256
            }
        }
    }
}
pools {
    wloc-pool {
        addrs = 10.8.0.0/24
        dns = 192.168.5.2                       # 隧道内 DNS 指向路由器（dnsmasq 劫持 gs-loc）
    }
}
secrets {
    eap-wlocop {
        id = wlocop
        secret = wlocop                         # iPhone 连接用账号/口令（已内嵌 mobileconfig 免输）
    }
    private-key-wlocop {
        file = /etc/swanctl/private/wlocop-server.key
    }
}
```

加载并启动：

```bash
swanctl --load-all
/etc/init.d/strongswan enable
/etc/init.d/strongswan start
```

验证监听端口（UDP 500 / 4500 应在监听）：

```bash
netstat -lunp | grep charon   # 或 ss -lunp | grep -E ':500|:4500'
```

---

## 五、确保 wlocop 服务 + DNS 劫持在位

`wlocop` 需常驻 `:443` 做 TLS 终结与坐标改写（随本仓库 init.d 脚本自启；手动常驻见下）：

```bash
# 手动常驻（仅调试用）—— 证书/坐标路径都有默认值，直接无参启动即可
setsid /usr/bin/wlocop >/tmp/wlocop.log 2>&1 &
```

默认参数（等价于上面的无参启动，按需覆盖）：

| flag | 默认值 | 说明 |
|---|---|---|
| `-listen` | `:443` | 监听地址（被 dnsmasq 劫持指向此处） |
| `-cert` | `/etc/wlocop/gs-loc.apple.com.crt` | 叶子证书 |
| `-key` | `/etc/wlocop/gs-loc.apple.com.key` | 叶子证书私钥 |
| `-settings` | `/etc/wlocop/settings.json` | 坐标持久化文件 |
| `-upstream-dns` | `1.1.1.1:53` | 解析真实 Apple 用，绕过本机劫持 |

> **参数名注意**：是 `-cert` / `-key` / `-settings`，**不是** `-certPath` / `-keyPath` / `-settingsPath`。

### 设置坐标（CLI）

`set` 使用 **flag 参数**，不是位置参数：

```bash
/usr/bin/wlocop set -lat 39.9087 -lon 116.3975 -acc 25   # 设置（示例：北京天安门）
/usr/bin/wlocop get                                       # 读取当前坐标
/usr/bin/wlocop clear                                     # 清除
```

> ⚠️ 写成 `wlocop set 39.9087 116.3975 25`（位置参数）**不会报错但会存成 0,0**，务必用 `-lat/-lon/-acc`。
> 另：坐标要设成**异地值**才能观测到改写效果，设成真实位置看不出差异。

dnsmasq 劫持（让 gs-loc.apple.com 解析到**隧道 VIP**，见 §五之一为什么不是 LAN IP）：

```bash
uci add_list dhcp.@dnsmasq[0].address='/gs-loc.apple.com/10.7.0.1'
uci add_list dhcp.@dnsmasq[0].address='/gs-loc-cn.apple.com/10.7.0.1'
uci commit dhcp && /etc/init.d/dnsmasq reload
```

验证：`nslookup gs-loc.apple.com <路由器 IP>` 应返回 **VIP（默认 10.7.0.1）**。

> ⚠️ **只能 `reload`，绝不能 `restart`**：`restart` 会杀掉 dnsmasq 并重建，
> 在有 OpenClash 的固件上会瞬间打断「客户端 → dnsmasq(53) → clash(7874)」串联 DNS 链，
> 表现为**整机断网**（1.1.01 及更早版本的 `40_wlocop` 就是这么写的，1.1.02 已修）。
>
> **与 OpenClash 共存的实测机制**（192.168.5.1 上逐项核对过，不是靠"本地网络放行"）：
> ① dnsmasq 用 `list address='/gs-loc.apple.com/10.7.0.1'` 静态应答，配了 `address` 的域名
> **直接返回、不再转发上游**，所以这两个域名压根不会进 Clash 的 fake-ip 池；
> ② 串联结构不变：`noresolv=1` + `server=127.0.0.1#7874`，dnsmasq 仍是 LAN 唯一 DNS 入口；
> ③ `firewall.wlocop_vip` 显式 ACCEPT `VIP:443`，抢在 OpenClash 的 TPROXY / QUIC REJECT 之前
> （nftables 里该规则 counter 有实际包数）。详见 §五之二。

---

## 五之一、隧道专用 VIP（**必须，否则隧道永远 0 流量**）

> ⚠️ 这是本方案最容易翻车、且现象最有迷惑性的一处。

### 问题现象

一切都"看起来正常"：描述文件装好了、IKEv2 显示已连接、`swanctl --list-sas` 里
`ESTABLISHED`、手机也拿到了虚拟 IP —— 但 WLOC 永远改写不了，路由器日志一直是

```
http: TLS handshake error from 192.168.5.239:53478: EOF
```

细看会发现三处破绽：

1. `swanctl --list-sas` 的 CHILD_SA 里 `in 0 bytes, 0 packets / out 0 bytes, 0 packets`，连着几分钟一动不动；
2. 日志里握手失败的源 IP 是手机的 **LAN 地址 192.168.5.239**，而不是隧道 IP `10.0.0.1`；
3. 也就是说 gs-loc 的请求**压根没进隧道**，还是从 WiFi 直连撞上假证书。

### 根因

iOS 的 IKEv2 客户端在 `IncludeAllNetworks = false` 时会**保留本地网络直连能力**。
若受保护网段（`local_ts`）落在 iPhone 当前 WiFi 子网内 —— 例如 LAN 是
`192.168.5.0/24`、`local_ts` 是 `192.168.5.2/32` —— iOS **不会**为目标地址安装
`utun` 路由，而是继续走物理 WiFi。

IANA/最长前缀匹配在这里救不了你：这条是 iOS 的策略路由优先级，不是子网掩码算出来的。

### 解法

给 wlocop 一个**刻意与 LAN 网段错开**的专用 VIP，让 iOS 无从套用"本地网络"例外：

```bash
ip addr add 10.7.0.1/32 dev br-lan          # 挂到 LAN 网桥上
ip route get 10.7.0.1                        # 应返回: local 10.7.0.1 dev lo table local
```

然后三处同步指向它：

| 位置 | 改成 |
|---|---|
| `/etc/swanctl/conf.d/wlocop.conf` → `children.wlocop.local_ts` | `10.7.0.1/32`（不再是 LAN IP） |
| dnsmasq 劫持目标 | `/gs-loc.apple.com/10.7.0.1`、`/gs-loc-cn.apple.com/10.7.0.1` |
| `/etc/init.d/wlocop` | 启动时自动挂载 VIP（已内置，UCI 项 `wlocop.@wlocop[0].vip` / `vip_dev`） |

**1.1.02 起下面这一整段由 `wlocop-env` 自动完成**（含 VIP 冲突检测、firewall 放行、
swanctl 四处 IP 同步），不需要手敲：

```bash
wlocop-env show                     # 先看自动探测出的 LAN/WAN/VIP/隧道池
wlocop-env sync                     # 幂等写入 + reload (绝不 restart)
/etc/init.d/wlocop restart          # 挂载 VIP 并按新参数重签/校验证书
swanctl --terminate --ike wlocop    # 踢掉旧会话, 让 iPhone 用新 TS 重连
```

如需手工复现（老版本包），等价命令是：

```bash
uci set wlocop.@wlocop[0].vip='10.7.0.1/32'
uci set wlocop.@wlocop[0].vip_dev='br-lan'
uci commit wlocop

uci -q del dhcp.@dnsmasq[0].address
uci add_list dhcp.@dnsmasq[0].address='/gs-loc.apple.com/10.7.0.1'
uci add_list dhcp.@dnsmasq[0].address='/gs-loc-cn.apple.com/10.7.0.1'
uci commit dhcp && /etc/init.d/dnsmasq reload   # 注意是 reload

swanctl --load-all
```

> **证书不用改**：TLS 侧用的是主机名 `gs-loc.apple.com`（走 DNS SAN），
> IKE 侧用的还是 `192.168.5.2`（走 IP SAN），两者都不涉及 `10.7.0.1`，
> 所以 **iPhone 不需要重装描述文件**，只需重新连一次 VPN。
>
> **为什么 VIP 不放在隧道 IP 池里**：`pools` 用 `10.0.0.0/24`，VIP 取 `10.7.0.1`
> 避开了该段，防止 iOS 混淆对端地址。

---

## 五之二、自适应网络参数（1.1.02 起，换机器不用改配置）

### 为什么需要

1.1.01 及更早版本把 `192.168.5.2`（VPN/证书 SAN）、`br-lan`（网桥）、
`10.7.0.1`（VIP）、`192.168.1.1`（示例 LAN）写死在 `40_wlocop`、默认 config、
strongSwan 配置文件和文档里。换一台路由器 / 换 LAN 网段 / 后台 IP 不同时：

- `40_wlocop` 把 gs-loc 劫持到**错误的 LAN IP**，还顺手 `dnsmasq restart`
  → 与 OpenClash 的 DNS 串联链打架 → **整机断网**（实测发生过）；
- 描述文件里的 IKEv2 `RemoteAddress` 与证书 IP SAN 指向不存在的地址 → VPN 连不上；
- `local_ts` 落在 LAN 子网内 → iOS 不装 utun 路由 → WLOC 请求绕过隧道、握手 EOF。

### 自动探测的五项

| 项 | 探测顺序 | 落到哪里 |
|---|---|---|
| LAN IP | `network.lan.ipaddr` → `ubus/ifstatus` → `ip -4 addr` 反查 | 证书 IP SAN、描述文件 RemoteAddress、swanctl `id`/`dns` |
| LAN 网桥 | **按 LAN IP 反查真实设备**（兼容 `br0`/`eth0`/DSA `lan1`）→ UCI `device`/`ifname` | `vip_dev`、VIP 挂载 |
| WAN IP | UCI → `ubus` → `ip addr` → `ip route get 8.8.8.8` 的 src | 可选 `vpn_server=wan` 模式 |
| VIP | 候选池 + `ip route get` 冲突检测 | dnsmasq 劫持目标、firewall ACCEPT、`local_ts`、init.d 挂载 |
| 隧道池 | 候选池同样检测，避开直连网段 | swanctl `pools.addrs` |

VIP 候选：`10.7 / 10.8 / 10.9 / 10.77 / 10.107 .0.1`、`172.19/20/29.0.1`、
`192.168.240.1`、`198.19.0.1`。刻意避开 `127/8`、`169.254/16`、
OpenClash fake-ip `198.18.0.1/16`、strongSwan 默认池 `10.0.0.0/24`。
判定规则：`ip route get <候选>` 出现 `via` / unreachable（或取不到路由）= 不在任何
直连子网内 → 可用；出现 `dev <iface> src ...` 且无 `via` = 落在已有子网 → 跳过。
LAN 是 `10.0.0.0/8` 这类大网段时也能正确避开。

### 与 OpenClash 共存的四条硬约束（1.1.02 已内置）

1. **dnsmasq 只 `reload`，绝不 `restart`** —— 这是之前断网的直接原因。
2. **劫持写成 dnsmasq 静态 `address`**，优先级高于 `server`；配了 `address` 的域名
   直接应答、不进 Clash fake-ip 池。同步时按域名前缀清掉所有旧项（含旧版指向 LAN IP
   的残留），避免留下两条互相打架的 address，同时保留其它插件加的无关项。
3. **劫持目标是无冲突 VIP**，不是 LAN IP；VIP 与 LAN 网段错开，iOS 才会装 utun 路由。
4. **firewall 显式 ACCEPT `VIP:443`**（`firewall.wlocop_vip`），抢在 OpenClash
   TPROXY / QUIC REJECT 之前。192.168.5.1 上该规则 counter 有实际包数。

`40_wlocop`（首次启动 / 在线安装）**只写 UCI、不碰任何服务**；服务启动时
`init.d/wlocop` 调用 `wlocop-env sync` 做幂等同步，配置没变就不动、不 reload。

### 命令

```bash
wlocop-env show                 # 只读，打印 lan_ip/lan_dev/wan_ip/vip/vip_dev/vpn_server/tunnel_pool
wlocop-env sync                 # 立即幂等应用 (在线装包后执行一次即可)
wlocop-env sync --boot          # 只写 UCI，供 uci-defaults 首次启动调用
wlocop-env vip | vpn-server | lan-ip | wan-ip | pool
logread -e wlocop-env           # 看同步日志
cat /var/run/wlocop.env         # 最近一次同步结果
```

LuCI 的「自适应网络参数」面板会直接显示这些实测值；描述文件下载地址由
`window.location.hostname` 生成，所以**后台从哪个 IP 打开就用哪个 IP**，不写死。

### 手动覆盖

UCI 里留空 / `auto` = 自动；填具体值 = 固定，自动逻辑不再改动它：

```bash
uci set wlocop.@wlocop[0].vpn_server='192.168.2.1'   # 也可填 DDNS 域名
uci set wlocop.@wlocop[0].vpn_server='wan'            # 或取当前 WAN IP
uci set wlocop.@wlocop[0].vpn_server_mode='wan'       # vpn_server 留空时按 WAN 取址
uci set wlocop.@wlocop[0].vip='10.9.0.1/32'
uci set wlocop.@wlocop[0].vip_dev='br0'
uci commit wlocop && wlocop-env sync
```

> 改了 `vpn_server` / LAN 网段后，仍需点一次「重新生成描述文件」
> （`wlocop-reissue profile`）让 iPhone 拿到新的 RemoteAddress；
> `wlocop-reissue` 现在也会一并同步 swanctl 的 `id`/`dns`/`local_ts`/`addrs`。

---

## 六、iPhone 侧操作

1. **取 mobileconfig**：iPhone Safari 直接打开 **`http://192.168.5.2/wlocop-ca.mobileconfig`**
   （走 uhttpd 的 80 端口。**别用 https** —— 443 是 wlocop 的，会返回 Not Found）。
   也可以到 `https://192.168.5.2/wloc-ui/` 选点页底部点「下载描述文件」。
2. **安装**：`设置 → 通用 → VPN与设备管理` → 安装「wlocop」描述文件。
3. **完全信任 CA**：`设置 → 通用 → 关于本机 → 证书信任设置` → 开启「wlocop Root CA」的完全信任开关。
4. **连 VPN**：`设置 → VPN` → 连接「wlocop」（OnDemand 会仅对 gs-loc 域名自动连，也可手动连）。
5. **触发网络定位**：到室内 / GPS 弱处打开「地图」App，等待其发起 WLOC 请求。

> 选点页（`/wloc-ui/`）里设置的坐标需是**异地值**才能看出改写效果，设成真实位置则无观感差异。

---

## 六之一、日常怎么用（安装完成后的标准流程）

描述文件只需安装一次，之后每天的「用」就四步：

### ① iPhone 保持 VPN 连接

`设置 → 通用 → VPN与设备管理 → VPN` → 点「wlocop」连上。
状态栏出现 **VPN 图标** 是唯一的有效标志。

> OnDemand 规则会在访问 `gs-loc.apple.com` 时自动拉起 VPN，理论上不用手动；
> 但实测 iOS 有时不会自动触发，**建议直接常开**（隧道只护 `10.7.0.1/32`，
> 其余流量照走 OpenClash，常开不费电也不影响上网）。

### ② 确认 CA「完全信任」已打开

`设置 → 通用 → 关于本机 → 证书信任设置` → 「wlocop Root CA」开关为 **绿**。

> 这一步最容易漏。装完描述文件 ≠ 信任生效，iOS 把用户根证书默认置为「不信任」，
> 必须手动打开这个开关。

### ③ 在路由器上设目标坐标

浏览器打开 LuCI：**`http://192.168.5.2` → 服务 → WLOC 虚拟定位 → 「虚拟定位坐标」**

- 手填纬度/经度/精度 → 点「保存坐标」；
- 或直接点快捷预设（北京天安门 / 上海人民广场 / 广州塔）后再保存；
- 「清除（停用定位）」= 关掉改写，恢复真实位置。

等价 CLI：

```bash
/usr/bin/wlocop set -lat 39.9087 -lon 116.3975 -acc 25   # 设置
/usr/bin/wlocop get                                      # 查看
/usr/bin/wlocop clear                                    # 停用
```

> ⚠️ **坐标一定要设成异地值**。设成你真实的经纬度，改写了也看不出任何变化，
> 很容易误判成"没生效"。

### ④ 触发 iPhone 重新发起网络定位

iOS 不会实时轮询 WLOC，需要制造一次拉取时机：

| 触发方式 | 说明 |
|---|---|
| **开关一次飞行模式** | 最可靠。关 → 等 5 秒 → 开，locationd 会重建网络定位 |
| 打开「地图」App | 在室内 / GPS 弱的地方效果最好 |
| 打开「天气」并刷新 | 同样会走 WLOC |
| 重启 iPhone | 兜底手段 |

触发后等 **10~30 秒**，回到 LuCI 页面刷新：

- **「WLOC 改写命中」计数上涨** → 成功
- 地图上的蓝点跳到你设的坐标 → 成功

### 路由器的三个入口（记一下）

| 用途 | 地址 |
|---|---|
| LuCI 管理页（设坐标 / 看状态 / 重启服务） | `http://192.168.5.2/cgi-bin/luci/admin/services/wlocop` |
| 地图选点页 | `http://192.168.5.2/wloc-ui/` |
| 描述文件重新下载 | `http://192.168.5.2/wlocop-ca.mobileconfig` |

---

## 六之二、iOS 侧 payload 的三个关键参数

`wlocop genca` 生成的 mobileconfig 里，VPN payload 有三处**容易踩坑**的设计：

| 参数 | 作用 | 缺失后果 |
|---|---|---|
| 叶子证书含 **IP SAN**（`-server` 自动生成） | iOS 校验 Server 证书与 `RemoteAddress` 是否匹配 | 连 VPN 时报「证书不受信任」，握手直接失败 |
| **PayloadCertificateUUID** | 把 CA payload 的 UUID 关联到 VPN payload，明确告诉 iOS 用这份 CA 验证服务器 | 服务器证书信任判定不可控，可能弹窗或拒绝 |
| OnDemand 兜底规则用 **Ignore**（不是 Disconnect） | 不匹配 gs-loc 时**保持当前连接状态** | 用 `Disconnect` 兜底的话，用户手动连上 VPN 后会被系统自动断开，测试时以为"连不上" |

另外 `IncludeAllNetworks = false` 保证只有本机流量进隧道，其余仍走 OpenClash，不劫持全屋流量。

---

## 附 A、重新生成描述文件 / 重新签发 CA

改了 LAN IP 或 profile 内容时**不要**顺手重签发 CA —— 那会让 iPhone 上已信任的旧根证书失效，
并且必须重新导入 strongSwan 服务端证书再 `swanctl --load-all`，否则 IKEv2 握手直接失败。

```bash
# 仅重生成 mobileconfig，复用现有证书（幂等、安全，日常用这个）
/usr/bin/wlocop-reissue profile

# 强制重新签发 CA（副作用：iPhone 必须重装描述文件并再次开启完全信任）
/usr/bin/wlocop-reissue ca
```

`wlocop-reissue` 会按 `wlocop.@wlocop[0].vpn_server` 取 VPN 服务端地址，未配置则回落到
`network.lan.ipaddr`。LuCI 界面上的「重新生成描述文件」「重新签发 CA」按钮调用的就是它。

> `wlocop genca -reuse` 是底层开关：只按当前模板重生成 mobileconfig，不触碰任何证书。

## 附 B、排查：iOS 弹「输入共享密钥」

IKEv2 payload 缺少 `ExtendedAuthEnabled` 时，iOS **不会**套用内嵌的 EAP 账号密码，
而是在安装/连接阶段索要预共享密钥 —— 表现为"密码明明配好了还是要我输共享密钥"。
注意这与缺少 CA 是完全不同的症状。

```python
python3 -c "import plistlib;print(plistlib.load(open('/www/wlocop-ca.mobileconfig','rb'))['PayloadContent'][1]['IKEv2'])"
# 必须含 'ExtendedAuthEnabled': True；绝不能出现 'SharedSecret'
```

## 附 C、排查：iOS 弹「输入用户名和密码」

**症状**：安装描述文件时（或连接 VPN 前）iPhone 弹出「用户名 / 密码」输入框。

**根因不是密码配错，是键名不合规。** IKEv2 的 EAP 账号密码必须写在 **`IKEv2` 字典下的
`AuthName` / `AuthPassword`**：

```xml
<key>IKEv2</key>
<dict>
    <key>AuthenticationMethod</key><string>None</string>
    <key>ExtendedAuthEnabled</key><true/>
    <key>AuthName</key><string>wlocop</string>        <!-- 必须是这两个键名 -->
    <key>AuthPassword</key><string>wlocop</string>
    <key>PromptForPassword</key><false/>              <!-- 显式关闭弹窗 -->
</dict>
```

写成 `EAP` 子字典里的 `Username` / `Password` 是无效的 —— `EAP` dict 的合法键只有
`NumberOfAuthenticationAttempts` / `TTLSInnerAuthentication` / `OuterIdentity`，其余 Apple
一律忽略。拿不到凭据时 iOS 就反过来向用户索要。

`AuthName`/`AuthPassword` 需与 `/etc/swanctl/conf.d/wlocop.conf` 的
`secrets { eap-wlocop { id secret } }` 一致（默认同为 `wlocop` / `wlocop`）。

> **别混淆**：安装最后一步要求输入的是 iPhone **锁屏密码**，属正常流程；
> 这里说的是另外弹出的「用户名 + 密码」两个输入框。

## 七、验证是否生效

路由器上查日志：

```bash
logread | grep wlocop          # 或 cat /tmp/wlocop.log
```

成功标志——出现改写记录：

```
[patch] 已改写 WLOC 坐标 -> lat=xx.xxxx lon=yy.yyyy
```

失败标志与排查：

| 日志现象 | 含义 | 排查 |
|---|---|---|
| `TLS handshake error ... EOF`，无 `[patch]` | locationd 仍拒证 | 确认 iOS ≤ 27 beta5；VPN 是否已**连接**；CA 是否「完全信任」；重装 Profile 后重启 iPhone |
| `[store] 更新坐标` 正常但 `[patch]`=0 | Safari 能通、WLOC 没走隧道 | 多半是 `local_ts` 落在 LAN 网段导致 iOS 不装 utun 路由 → 见 §五之一；再确认 VPN 连接与 OnDemand 命中 |
| **VPN 显示已连接，但 `swanctl --list-sas` 里 CHILD_SA 始终 0 packets** | iPhone 的连接**没进隧道**（握手请求的源 IP 仍是 LAN 地址，而非隧道 IP） | §五之一：给隧道侧分配一个非 LAN 网段的 VIP |
| 无任何 gs-loc 记录 | DNS 没劫持到 VIP | `nslookup gs-loc.apple.com 192.168.5.2` 应返回 10.7.0.1；查 dnsmasq address= 是否生效 |
| VPN 连不上 | strongswan 未起 / 端口被挡 | `swanctl --load-all` 报错；`netstat` 查 500/4500 监听；charon 日志 `logread | grep charon` |

### 隧道已通、服务端全绿，但 locationd 仍 EOF —— Safari 二分法

当下面四条**同时成立**时，服务端已经没有可调的东西了，问题必在 iOS 侧：

1. `swanctl --list-sas` 的 CHILD_SA **packets 非 0** 且在持续增长；
2. wlocop 日志里握手失败的源 IP 是**隧道 IP `10.0.0.1`**（不是手机 LAN 地址）；
3. 叶子证书 SAN 覆盖了客户端实际发来的 SNI（见下），且 `openssl verify -CAfile ca.crt leaf.crt` = OK；
4. `nslookup gs-loc.apple.com <路由器>` 返回 `10.7.0.1`。

此时用 iPhone **Safari 打开 `https://gs-loc-cn.apple.com/`**，结果二选一：

| Safari 结果 | 结论 | 处理 |
|---|---|---|
| **能打开**（证书有效） | CA 已进入用户态信任域，只有 locationd 不认 | **iOS ≥ 27 beta6 封堵了这条 loophole**，本方案到此为止，需改为越狱注入系统 CA |
| **报"证书不受信任"** | CA 压根没进信任域，VPN 不是瓶颈 | 去 `设置 → 通用 → 关于本机 → 证书信任设置`，把 **wlocop Root CA** 开关打开（绿色） |

> 「证书信任设置」开关只存在于 iOS ≥ 10.3。装了描述文件 ≠ 已信任，
> **这一步漏做是最常见的失败原因**，且现象与"iOS 被封堵"完全一样。

### 关于 locationd 实际请求的域名

服务端埋点（`tls.Config.GetConfigForClient`）实测：

```
[tls] ClientHello from=10.0.0.1:58538 SNI="gs-loc-cn.apple.com" versions=[56026 772 771 770 769] alpn=[h2 http/1.1]
```

两点注意：

- **SNI 是 `gs-loc-cn.apple.com`**（国行设备），不是 `gs-loc.apple.com`。
  叶子证书 SAN 必须同时含两个域名，否则 iOS 不发 alert、直接握手中断，服务端只看到 `EOF`。
- `versions` 首位那个"随机数"（56026 / 39578 / 43690 / 60138 …）是 **GREASE** 保留值
  （0xDADA / 0x9A9A / 0xAAAA / 0xEAEA …），后面四位才是 TLS1.3(772) / 1.2(771) / 1.1(770) / 1.0(769)。
  **这是标准 iOS ClientHello，不要误判成版本协商失败去"修"。**

> 路由器上通常没有 `tcpdump` 且无 opkg 源，服务端埋点比抓包可行得多。
> 埋点代码在 `wlocop/main.go` 的 `tlsCfg`。

---

## 八、可选：固件内置 wlocop（免手动 scp）

在编译树 `feeds.conf` 加：

```
src-git wlocop https://github.com/563617356/luci-ly-wlocop.git
```

然后：

```bash
./scripts/feeds update wlocop
./scripts/feeds install -a -p wlocop
```

`.config` 追加：

```
CONFIG_PACKAGE_wlocop=y
CONFIG_PACKAGE_luci-app-wlocop=y
```

重新编译即可在固件内直接带 `wlocop` + LuCI 界面（仍需刷机后跑 §三~§六 初始化 CA/VPN）。

---

## 九、架构回顾（为什么需要 VPN）

- wlocop 的 MITM 改写依赖「iPhone 信任 wlocop Root CA」。
- Safari 等用户态 App 认用户安装的 CA；但 **locationd（系统定位守护进程）不认用户 CA**，会直接在 TLS 握手阶段 `EOF` 断开。
- 当同一份 Profile 同时含 **CA + 一个已连接的 iOS 原生 VPN** 时，iOS 把该 CA 的信任延伸到隧道内系统流量 → locationd 才接受假证书。
- 这正是 OpenHRTT/wloc 网页版「装 Profile 连 VPN 即用、无需 App」的本质，本方案 1:1 复刻到自管路由器。
