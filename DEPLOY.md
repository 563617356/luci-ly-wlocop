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
| 共存 | OpenClash（fake-ip 模式）已核实不冲突，无需改防火墙 |

> ⚠️ **iOS 版本是第一道门槛**：若 iPhone 已是 ≥ 27 beta6，加 VPN 也救不活，须走越狱注入系统 CA 或 fork OpenHRTT App。

---

## 一、固件需含的 strongswan 包

在 `make menuconfig` → `Network → VPN → strongswan` 勾选，或直接在你的 `.config` 追加：

```
# IKEv2 守护进程本体 + 配置工具（这两个是独立包，必须显式勾！）
CONFIG_PACKAGE_strongswan-charon=y
CONFIG_PACKAGE_strongswan-swanctl=y
# 元包：拉起 libstrongswan 与常用 plugin 集合
CONFIG_PACKAGE_strongswan-default=y
# 我们 swanctl.conf 里用 aes256gcm16 提案，default 不含 gcm，必须显式加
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
ssh root@192.168.5.2

mkdir -p /etc/wlocop /etc/swanctl/x509ca /etc/swanctl/x509 /etc/swanctl/private

# 生成 Root CA + gs-loc.apple.com 叶子证书 + 自签 mobileconfig（含 IKEv2 VPN payload）
/usr/bin/wlocop genca -server 192.168.5.2 -out /etc/wlocop -www /www
```

> **参数名注意**：是 `-out`（证书目录）和 `-www`（mobileconfig 输出目录），**不是** `-outDir`。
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
                             #   SAN = gs-loc.apple.com, gs-loc-cn.apple.com, IP:192.168.5.2
/etc/wlocop/gs-loc.apple.com.key
/www/wlocop-ca.mobileconfig        # 含 CA + IKEv2 VPN 两段（注意落在 -www 指定的目录）
```

> **证书 SAN 为什么必须带 IP**：mobileconfig 里 VPN 的 `RemoteAddress` 写的是 LAN IP，iOS 会校验证书 SAN 是否与该地址匹配。
> 叶子证书若只有 DNS SAN，iPhone 连 IKEv2 时会报「服务器证书不受信任」而握手失败。
> `genca -server <IP>` 会自动把该 IP 加进叶子证书的 IP SAN——**务必带 `-server` 参数**。

把证书复制到 strongswan 目录（**文件名必须与 `swanctl.conf` 里 `certs =` 引用的保持一致**）：

```bash
cp /etc/wlocop/ca.crt                 /etc/swanctl/x509ca/ca.crt
cp /etc/wlocop/gs-loc.apple.com.crt   /etc/swanctl/x509/gs-loc.apple.com.crt
cp /etc/wlocop/gs-loc.apple.com.key   /etc/swanctl/private/gs-loc.apple.com.key
chmod 600 /etc/swanctl/private/gs-loc.apple.com.key
```

> 若不小心改成别的名字（如 `wlocop-server.crt`），必须同步改 `swanctl.conf` 里的
> `local { certs = ... }`，否则 `swanctl --load-all` 会报找不到证书。

---

## 四、放置 strongswan 配置

把本仓库 `openwrt/wlocop/files/etc/swanctl/swanctl.conf` 复制到路由器 `/etc/swanctl/swanctl.conf`，
并按实际 LAN IP 调整 `local_addrs` / `local_ts` / `dns`（示例为 `192.168.5.2`）：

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

dnsmasq 劫持（让 gs-loc.apple.com 解析到路由器本机）：

```bash
uci add_list dhcp.@dnsmasq[0].address='/gs-loc.apple.com/192.168.5.2'
uci add_list dhcp.@dnsmasq[0].address='/gs-loc-cn.apple.com/192.168.5.2'
uci commit dhcp && /etc/init.d/dnsmasq restart
```

> **与 OpenClash 共存**：已实测 openclash 链首条 `ip daddr @localnetwork return` 会放行目标=本机 `192.168.5.2` 的流量，
> 因此隧道内 gs-loc→wlocop:443 **不经过 clash**，无需额外防火墙例外。lan 侧 `udp 500/4500` 默认 accept。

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

`AuthName`/`AuthPassword` 需与 `/etc/swanctl/swanctl.conf` 的 `secrets { eap-wlocop { id secret } }`
一致（默认同为 `wlocop` / `wlocop`）。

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
| `[store] 更新坐标` 正常但 `[patch]`=0 | Safari 能通、WLOC 没走隧道 | 确认 VPN 连接且 OnDemand 命中 gs-loc |
| 无任何 gs-loc 记录 | DNS 没劫持到本机 | `nslookup gs-loc.apple.com 192.168.5.2` 应返回 192.168.5.2；查 dnsmasq address= 是否生效 |
| VPN 连不上 | strongswan 未起 / 端口被挡 | `swanctl --load-all` 报错；`netstat` 查 500/4500 监听；charon 日志 `logread | grep charon` |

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
