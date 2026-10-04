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
CONFIG_PACKAGE_strongswan=y
CONFIG_PACKAGE_strongswan-mod-kernel-netlink=y
CONFIG_PACKAGE_strongswan-mod-vici=y
CONFIG_PACKAGE_strongswan-mod-eap-mschapv2=y
CONFIG_PACKAGE_strongswan-mod-eap-identity=y
CONFIG_PACKAGE_strongswan-mod-resolve=y
CONFIG_PACKAGE_strongswan-mod-openssl=y
```

（已写入 `openwrt-ci-roccs` 仓库的 `configs/JDCloud.config`，可直接复用。）

> 注意：procd 固件选 `strongswan-mod-charon`（已含于 `strongswan` 元包），**不要**选 `strongswan-mod-charon-systemd`。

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
> 这样 iPhone 可直接访问 `https://<路由器IP>/wlocop-ca.mobileconfig` 下载安装。

`genca` 会产出：

```
/etc/wlocop/ca.crt            # wlocop Root CA（MITM 用）
/etc/wlocop/ca.key
/etc/wlocop/gs-loc.apple.com.crt   # 叶子证书（SAN 含 gs-loc / gs-loc-cn）
/etc/wlocop/gs-loc.apple.com.key
/etc/wlocop/wlocop.mobileconfig     # 含 CA + IKEv2 VPN 两段
```

把证书复制到 strongswan 目录：

```bash
cp /etc/wlocop/ca.crt            /etc/swanctl/x509ca/wlocop-root-ca.crt
cp /etc/wlocop/gs-loc.apple.com.crt /etc/swanctl/x509/wlocop-server.crt
cp /etc/wlocop/gs-loc.apple.com.key /etc/swanctl/private/wlocop-server.key
chmod 600 /etc/swanctl/private/wlocop-server.key
```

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

1. **取 mobileconfig**：Safari 打开 `https://192.168.5.2/wloc-ui/` → 页面底部「下载描述文件」→ 保存到本机（或 AirDrop / 文件 App 传到 iPhone）。
2. **安装**：`设置 → 通用 → VPN与设备管理` → 安装「wlocop」描述文件。
3. **完全信任 CA**：`设置 → 通用 → 关于本机 → 证书信任设置` → 开启「wlocop Root CA」的完全信任开关。
4. **连 VPN**：`设置 → VPN` → 连接「wlocop」（OnDemand 会仅对 gs-loc 域名自动连，也可手动连）。
5. **触发网络定位**：到室内 / GPS 弱处打开「地图」App，等待其发起 WLOC 请求。

> 选点页（`/wloc-ui/`）里设置的坐标需是**异地值**才能看出改写效果，设成真实位置则无观感差异。

---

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
