# wlocop — OpenWrt 上的 Apple WLOC 网络定位改写服务

把 [wloc](https://github.com/...) 的「Apple 网络定位虚拟定位」能力移植到 OpenWrt 路由器：
路由器自签 CA → 劫持 `gs-loc.apple.com` → TLS 终结 + 反向代理真实 Apple → 改写 WLOC 响应里的坐标。
**iPhone 无需装任何代理 App**，全屋设备统一生效（仅改网络定位，GPS 强信号无效）。

---

## 架构（精准单域名劫持）

```
iPhone ──DNS 被劫持──> gs-loc.apple.com 解析到路由器 LAN IP
iPhone ──HTTPS:443──> 路由器 wlocop (持 CA 签发的 gs-loc.apple.com 证书)
wlocop ──真实请求转发──> 真·gs-loc.apple.com (走独立上游 DNS 1.1.1.1, 绕过本机劫持)
真·Apple 返回 WLOC protobuf ──patchWloc() 改写坐标──> 回给 iPhone
```

只动 `gs-loc.apple.com` / `gs-loc-cn.apple.com` 两个域名，不碰手机其它 HTTPS 流量。

---

## 目标架构（交叉编译）

Makefile 按 OpenWrt 的 `$(ARCH)` **自动选择** Go 目标架构，一套 Makefile 适配所有常见路由器，无需手动传参：

| OpenWrt $(ARCH) | GO_ARCH  | GO_ARM | GO_MIPS    |
|-----------------|----------|--------|------------|
| aarch64         | arm64    | —      | —          |
| arm（armv8l/armv7l 等 32 位） | arm | 7 | — |
| mips（24Kc）    | mips     | —      | softfloat  |
| mipsel          | mipsle   | —      | softfloat  |
| x86_64（x86 软路由） | amd64 | —   | —          |

> 仍可在 `make` 时手动覆盖：`make package/network/wlocop/compile V=s GO_ARCH=arm64`。
> 也可用仓库根目录预编译二进制直接 `scp` 到路由器：`wlocop/wlocop_arm`（armv8l）、`wlocop/wlocop_arm64`（aarch64）。
>
> **1.1.03 起 Release 同时提供两种包架构**：`aarch64_generic`（armsr/armv8 SDK，虚拟机 / 通用 arm64 软路由）
> 与 `aarch64_cortex-a53`（qualcommax SDK，ipq60xx / ipq807x 等真实路由器）。
> 真机请选后者，无需再手工往 `/etc/apk/arch` 追加 `aarch64_generic`。
> 注意这和上面的 `$(ARCH)` 是两回事：`$(ARCH)` 决定 Go 编译目标（都是 aarch64 → arm64），
> 包名里的架构是 OpenWrt 的 `ARCH_PACKAGES`，由构建所用 SDK 的 target/subtarget 决定。

---

## 在 Mac 上交叉编译 ipk

前置：Mac 已装 Go（`brew install go` 或官方 pkg），并准备好 OpenWrt SDK（与路由器固件同版本/同架构）。

1. 把本目录放入 SDK 的 package feed：
   ```sh
   # 在 OpenWrt SDK 根目录
   mkdir -p package/network/wlocop
   cp -r /path/to/openwrt/wlocop/* package/network/wlocop/
   ```
2. 确保 go 在 PATH：
   ```sh
   export PATH=$PATH:$(go env GOROOT)/bin   # 或 /usr/local/go/bin
   ```
3. 编译（架构由 SDK 目标自动识别，无需传参）：
   ```sh
   make package/network/wlocop/compile V=s
   # 手动覆盖示例: make package/network/wlocop/compile V=s GO_ARCH=arm64
   ```
4. 产物：`bin/packages/<arch>/base/wlocop_1.0.0-1_<arch>.ipk`

> CGO 已关闭，纯 Go 标准库，无需路由器端 C 交叉编译器；macOS 上直接 `go build` 即可产出可运行二进制。

---

## 安装与启用

```sh
opkg install wlocop_*.ipk
/etc/init.d/wlocop enable
/etc/init.d/wlocop start
```

`uci-defaults/40_wlocop` 首次启动会自动：启用服务、把两个域名劫持到 LAN IP、重启 dnsmasq。
`init.d/wlocop` 首次启动自动生成 `/etc/wlocop/{ca.crt,ca.key,gs-loc.apple.com.crt,gs-loc.apple.com.key}` 和 iOS 安装档 `/www/wlocop-ca.mobileconfig`。

---

## iPhone 信任路由器 CA（绕不开，和 Surge MITM 一样）

1. iPhone Safari 打开 `http://<路由器LAN_IP>/wlocop-ca.mobileconfig` → 下载描述文件 → 安装。
2. 设置 → 通用 → 关于本机 → **证书信任设置** → 开启 `wlocop Root CA` 的「完全信任」。
3. （iOS 26+ 切换定位后）重启 iPhone 清 `locationd` 缓存，或开飞行模式再关。

> 苹果未对 `gs-loc.apple.com` 做证书固定（Surge 模块可用即证明），故 MITM 技术可行。

---

## 设置目标坐标

- 管理 API（默认只监听 127.0.0.1:8080，生产环境暴露前务必设 `admin_token`）：
  ```sh
  curl "http://127.0.0.1:8080/admin/set?lat=39.9042&lon=116.4074&accuracy=25"
  curl "http://127.0.0.1:8080/admin/status"
  ```
- LuCI 配置界面（见下方「LuCI 配置界面」一节）可在路由器 Web 直接设经纬度，无需命令行。

改完坐标后下次触发 WLOC 即生效；坐标存于 `/etc/wlocop/settings.json`，重启保留。

---

## 选点页（复用 wloc 前端，任务 ⑤）

`wlocop` 已内嵌原 wloc 的 Leaflet 选点页（提取自 `worker/src/page.js`，零依赖、纯前端），
在 `:443` 上**同源托管**于 `/wloc-ui/`，与 `/wloc-settings/save` 同域，无需 CORS、无需 Node/Worker。

iPhone 在已信任路由器 CA 的网络下，用 Safari 打开：

```
https://gs-loc.apple.com/wloc-ui/
```

页面功能：地图点选 / 拖拽标记、收藏位置、粘贴 Apple·Google·高德·百度地图链接或经纬度文本、
OSM 地名搜索、「储存到设备」写入坐标、「当前生效坐标」查询、「清除数据」。
写入即通过 `https://gs-loc.apple.com/wloc-settings/save` 提交，下次触发 WLOC 即生效。

> 二进制内已内联选点页（`selectpage.go`），运行时不依赖任何外部文件。
> 包构建时 `src/selectpage.go` 随 `./src/*` 一并编译进 ipk。

## LuCI 配置界面（任务 ⑦）

随包 `luci-app-wlocop` 提供，装好后路由器 Web（LuCI）出现菜单 **服务 → WLOC 虚拟定位**。
界面分两部分：

- **服务配置**（UCI `wlocop`，标准表单）：启用开关、监听地址、上游 DNS、管理 API 监听/令牌。
  保存即 `uci commit` 并触发 `procd_add_reload_trigger` 自动 reload 服务（无需手动 restart）。
- **虚拟定位坐标**：纬度 / 经度 / 精度 + 状态显示 + 「保存坐标」「清除（停用定位）」按钮。
  这部分**不走 UCI**，直接调 `/usr/bin/wlocop get|set|clear` 读写 `/etc/wlocop/settings.json`——
  与选点页（`/wloc-ui/`）共用**同一份坐标文件作为单一真相源**，两边改了互相可见。

> 坐标读写依赖 LuCI 的 `fs.exec`（ubus `luci`），ACL 已声明 `ubus: ["luci"]`，菜单依赖 `luci-app-wlocop` ACL。
> 安装：`opkg install luci-app-wlocop`（会自动带 `wlocop` 主包，已在 `LUCI_DEPENDS` 声明）。

## 排错

- iPhone 定位没变：确认 CA 已「完全信任」；试重启 / 飞行模式切换。
- 日志：`logread | grep wlocop`；`[patch]` 行出现即表示已改写。
- 自连/无响应：确认 `upstream_dns` 不是路由器自身（默认 1.1.1.1:53，已绕过 dnsmasq 劫持）。
- 证书重生成：`rm /etc/wlocop/ca.crt && /etc/init.d/wlocop restart`。

---

## 已知限制

- 仅改网络定位（WiFi/基站），GPS 强信号时无效。
- 仅拦截 `gs-loc.apple.com` / `gs-loc-cn.apple.com`；其它 Apple 定位后端不受影响。
- CA 证书需手动在每台 iPhone 安装并完全信任。
