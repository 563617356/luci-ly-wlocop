#!/bin/sh
# /usr/lib/wlocop/env.sh — wlocop 网络环境自发现 + 幂等同步
#
# 用法:  . /usr/lib/wlocop/env.sh      (供 init.d / uci-defaults / wlocop-reissue 引入)
#        wlocop-env show               (CLI 见 /usr/bin/wlocop-env)
#
# 解决的问题: 每台路由器的 LAN IP、WAN IP、网桥名、后台地址都不一样,
#             旧版把 192.168.5.2 / br-lan / 10.7.0.1 写死在配置里,
#             换台机器就会 DNS 劫持指错地方, 与 OpenClash 抢 DNS 导致断网。
#
# 四条铁律:
#   1) 绝不 /etc/init.d/dnsmasq restart —— 有 OpenClash 的固件上会打断
#      "dnsmasq(53) -> clash(7874)" 串联 DNS 链, 整机断网。只 reload。
#   2) 所有地址运行时探测, 不写死; UCI 里填了具体值就尊重用户,
#      留空 / auto 才自动。
#   3) 幂等: 配置没变不改 UCI、不 reload 服务。
#   4) VIP 必须与 LAN/WAN 直连网段错开, 否则 iOS 不装 utun 路由
#      (详见 /etc/swanctl/conf.d/wlocop.conf 顶部说明)。

WLOC_LIB_VER=1

# VIP 候选: 刻意避开 127/8、169.254/16、OpenClash fake-ip 198.18.0.1/16
# 以及 strongSwan 默认隧道池 10.0.0.0/24。冲突时依次后移。
WLOC_VIP_POOL="10.7.0.1 10.8.0.1 10.9.0.1 10.77.0.1 10.107.0.1 172.19.0.1 172.20.0.1 172.29.0.1 192.168.240.1 198.19.0.1"
# 隧道池候选 (取 .1 做冲突探测, 命中后转成 .0/24)
WLOC_TPOOL="10.0.0.1 10.1.0.1 10.2.0.1 172.18.0.1 192.168.250.1"

wloc_log() { logger -t wlocop-env "$1" 2>/dev/null || true; }

# uci -q get 在选项不存在时返回 1; 用包装函数吞掉退出码,
# 这样被带 `set -e` 的脚本 (如 wlocop-reissue) source 时也不会中途退出。
wloc_uci() { uci -q get "$1" 2>/dev/null || true; }

wloc_norm() {
	tr '\n' ' ' | sed 's/[[:space:]][[:space:]]*/ /g; s/^ //; s/ $//'
}

# UCI 的 list 选项用 `uci -q get` 取出来是"空格分隔的一行"(不是多行),
# 直接接 sort 不会拆开、排序形同虚设。这里统一: 空白切词 -> 排序 -> 空格拼回。
wloc_norm_list() {
	wloc_norm | tr ' ' '\n' | sed '/^$/d' | sort | tr '\n' ' ' | sed 's/ $//'
}

# ---------- 只读探测 ----------

# ubus + jsonfilter 取接口 IPv4 (DHCP/PPPoE 动态 WAN 时 UCI 里没有 ipaddr)
wloc_json_ip() {
	command -v ubus >/dev/null 2>&1 || return 0
	command -v jsonfilter >/dev/null 2>&1 || return 0
	ubus call "network.interface.$1" status 2>/dev/null \
		| jsonfilter -e '@["ipv4-address"][0].address' 2>/dev/null || true
}

# 从 ip -4 -o addr 取设备上第一个非链路本地地址
wloc_if_ip() {
	[ -n "$1" ] || return 0
	ip -4 -o addr show dev "$1" 2>/dev/null \
		| awk '{split($4,a,"/"); print a[1]}' \
		| grep -v '^169\.254\.' | head -1
}

wloc_lan_ip() {
	local v d
	v=$(wloc_uci network.lan.ipaddr 2>/dev/null); v=${v%%/*}
	[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	v=$(wloc_json_ip lan)
	[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	d=$(wloc_uci network.lan.device 2>/dev/null)
	[ -z "$d" ] && d=$(wloc_uci network.lan.ifname 2>/dev/null)
	v=$(wloc_if_ip "${d%% *}")
	[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	# 最后兜底: 取第一个非 lo 地址
	v=$(ip -4 -o addr show 2>/dev/null \
		| awk '$2 != "lo" {split($4,a,"/"); print a[1]; exit}')
	[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	printf '%s\n' '192.168.1.1'
}

# LAN 网桥设备名自适应: 优先按 LAN IP 反查真实设备 (兼容 br0 / eth0 / DSA lan1)
wloc_lan_dev() {
	local ip dev
	ip=$(wloc_lan_ip)
	dev=$(ip -4 -o addr show 2>/dev/null \
		| awk -v want="$ip" '{split($4,a,"/"); if (a[1]==want) {print $2; exit}}')
	[ -n "$dev" ] && { printf '%s\n' "$dev"; return 0; }
	dev=$(wloc_uci network.lan.device 2>/dev/null)
	[ -z "$dev" ] && dev=$(wloc_uci network.lan.ifname 2>/dev/null)
	[ -z "$dev" ] && dev='br-lan'
	printf '%s\n' "${dev%% *}"
}

wloc_wan_ip() {
	local v dev
	v=$(wloc_uci network.wan.ipaddr 2>/dev/null); v=${v%%/*}
	[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	v=$(wloc_json_ip wan)
	[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	dev=$(wloc_uci network.wan.device 2>/dev/null)
	[ -z "$dev" ] && dev=$(wloc_uci network.wan.ifname 2>/dev/null)
	v=$(wloc_if_ip "${dev%% *}")
	[ -z "$v" ] && v=$(wloc_if_ip 'pppoe-wan')
	[ -z "$v" ] && v=$(ip -4 route get 8.8.8.8 2>/dev/null \
		| sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -1)
	[ -n "$v" ] && printf '%s\n' "$v"
	return 0
}

# 判断一个地址能否作为 VIP: 不与任何"直连子网"重叠即可。
# ip route get 结果里出现 " via " / unreachable / 取不到路由 = 不在直连网段;
# 出现 "dev <iface> src ..." 且无 via = 落在已有子网内, 必须避开。
wloc_addr_usable() {
	local c="$1" r hit dev
	hit=$(ip -4 -o addr show 2>/dev/null \
		| awk -v c="$c" '{split($4,a,"/"); if (a[1]==c) {print $2"/"a[2]; exit}}')
	if [ -n "$hit" ]; then
		# 只有"/32 且挂在 LAN 网桥上"才算我们自己挂过的 VIP, 其它都是真占用
		dev=$(wloc_lan_dev)
		[ "$hit" = "$dev/32" ] && return 0
		return 1
	fi
	r=$(ip route get "$c" 2>/dev/null) || return 0
	case "$r" in
		*" via "*|*"unreachable"*) return 0 ;;
		*) return 1 ;;
	esac
}

# 返回完整 CIDR (固定 /32)。UCI vip 填了具体值则尊重用户。
wloc_vip() {
	local cfg c
	cfg=$(wloc_uci wlocop.@wlocop[0].vip 2>/dev/null)
	case "$cfg" in
		''|auto|AUTO) ;;
		*) printf '%s/32\n' "${cfg%%/*}"; return 0 ;;
	esac
	for c in $WLOC_VIP_POOL; do
		if wloc_addr_usable "$c"; then
			printf '%s/32\n' "$c"
			return 0
		fi
	done
	wloc_log "警告: 所有 VIP 候选均与现有网段冲突, 回退 10.7.0.1/32, 请手动指定 vip"
	printf '%s/32\n' '10.7.0.1'
}

# VIP 挂载设备: 已挂载则用真实设备, 否则用 LAN 网桥; UCI vip_dev 可覆盖
wloc_vip_dev() {
	local cfg c="$1" dev
	cfg=$(wloc_uci wlocop.@wlocop[0].vip_dev 2>/dev/null)
	case "$cfg" in
		''|auto|AUTO) ;;
		*) printf '%s\n' "$cfg"; return 0 ;;
	esac
	dev=$(ip -4 -o addr show 2>/dev/null \
		| awk -v c="$c" '{split($4,a,"/"); if (a[1]==c) {print $2; exit}}')
	[ -n "$dev" ] && { printf '%s\n' "$dev"; return 0; }
	wloc_lan_dev
}

# VPN 服务端地址 (写进 iOS 描述文件 / 证书 IP SAN / swanctl id+dns)。
# 默认取 LAN IP; 双路由或 iPhone 接在上级 WiFi 时可设 vpn_server_mode='wan'
# 或 vpn_server='wan' 取 WAN IP; 也可直接填固定 IP / 域名。
wloc_vpn_server() {
	local v mode
	v=$(wloc_uci wlocop.@wlocop[0].vpn_server 2>/dev/null)
	case "$v" in
		''|auto|AUTO) ;;
		wan|WAN) v=$(wloc_wan_ip); [ -z "$v" ] && v=$(wloc_lan_ip); printf '%s\n' "$v"; return 0 ;;
		*) printf '%s\n' "$v"; return 0 ;;
	esac
	mode=$(wloc_uci wlocop.@wlocop[0].vpn_server_mode 2>/dev/null)
	if [ "$mode" = 'wan' ]; then
		v=$(wloc_wan_ip)
		[ -n "$v" ] && { printf '%s\n' "$v"; return 0; }
	fi
	wloc_lan_ip
}

# strongSwan 隧道地址池: 避开 LAN/WAN 直连网段
wloc_pool_subnet() {
	local c
	for c in $WLOC_TPOOL; do
		if wloc_addr_usable "$c"; then
			printf '%s/24\n' "${c%.*}.0"
			return 0
		fi
	done
	printf '%s\n' '10.0.0.0/24'
}

# ---------- 幂等写入 ----------

# 重写 dnsmasq 的 gs-loc 静态 address: 先按域名前缀清掉所有旧项
# (含旧版指向 LAN IP 的残留, 否则会留下两条互相打架的 address),
# 保留用户/其它插件加的无关项, 再写指向 VIP 的新项。
# 绝不重启 dnsmasq。返回 1 表示配置发生了变化。
wloc_sync_dnsmasq() {
	local vipaddr="$1" v keep='' cur want
	for v in $(wloc_uci dhcp.@dnsmasq[0].address 2>/dev/null); do
		case "$v" in
			/gs-loc.apple.com/*|/gs-loc-cn.apple.com/*) ;;
			*) keep="$keep $v" ;;
		esac
	done
	# 排序后比较, 避免仅因两条 gs-loc 记录顺序不同就反复 reload
	want=$(printf '%s\n' $keep "/gs-loc.apple.com/$vipaddr" "/gs-loc-cn.apple.com/$vipaddr" | wloc_norm_list)
	cur=$(wloc_uci dhcp.@dnsmasq[0].address 2>/dev/null | wloc_norm_list)
	[ "$cur" = "$want" ] && { printf '0\n'; return 0; }

	uci -q delete dhcp.@dnsmasq[0].address 2>/dev/null || true
	for v in $keep; do
		uci -q add_list dhcp.@dnsmasq[0].address="$v"
	done
	uci -q add_list dhcp.@dnsmasq[0].address="/gs-loc.apple.com/$vipaddr"
	uci -q add_list dhcp.@dnsmasq[0].address="/gs-loc-cn.apple.com/$vipaddr"
	uci -q commit dhcp
	printf '1\n'
}

# firewall 显式放行 VIP:443, 抢在 OpenClash TPROXY / QUIC REJECT 之前。
# 192.168.5.1 实测该规则 counter 有流量, 是共存方案的关键一环。
wloc_sync_firewall() {
	local vipaddr="$1" cur tgt
	cur=$(wloc_uci firewall.wlocop_vip.dest_ip 2>/dev/null)
	tgt=$(wloc_uci firewall.wlocop_vip.target 2>/dev/null)
	[ "$cur" = "$vipaddr" ] && [ "$tgt" = 'ACCEPT' ] && { printf '0\n'; return 0; }

	uci -q set firewall.wlocop_vip=rule
	uci -q set firewall.wlocop_vip.name='Allow-wlocop-VIP-443'
	uci -q set firewall.wlocop_vip.src='*'
	uci -q set firewall.wlocop_vip.proto='tcp'
	uci -q set firewall.wlocop_vip.dest_ip="$vipaddr"
	uci -q set firewall.wlocop_vip.dest_port='443'
	uci -q set firewall.wlocop_vip.target='ACCEPT'
	uci -q set firewall.wlocop_vip.family='ipv4'
	uci -q commit firewall
	printf '1\n'
}

# 1.1.03 起 wlocop 的 VPN 配置是 /etc/swanctl/conf.d/wlocop.conf 片段
# (主 conf 属 strongswan-swanctl 包, 不能覆盖)。保留旧版兼容: 若装的是
# 1.1.02 及更早版本、整份配置被写进主 conf, 仍继续同步那个文件。
wloc_swanctl_conf() {
	[ -n "${WLOC_SWANCTL_CONF:-}" ] && { printf '%s\n' "$WLOC_SWANCTL_CONF"; return 0; }
	local f='/etc/swanctl/conf.d/wlocop.conf'
	[ -f "$f" ] && { printf '%s\n' "$f"; return 0; }
	if grep -qs 'wlocop_pool' /etc/swanctl/swanctl.conf 2>/dev/null; then
		printf '%s\n' '/etc/swanctl/swanctl.conf'
		return 0
	fi
	printf '%s\n' "$f"
}

# swanctl 配置里四处地址跟随实际网络: id / dns / local_ts / addrs。
# 只替换纯 IP 形态的行, "id = wlocop" 之类非 IP 值不受影响。
wloc_sync_swanctl() {
	# WLOC_SWANCTL_CONF 可由调用方覆盖 (离线验证 / 非标准路径)
	local f vpn="$1" vip="$2" pool="$3" noreload="$4" b a
	f=$(wloc_swanctl_conf)
	[ -f "$f" ] || { printf '0\n'; return 0; }
	b=$(md5sum "$f" 2>/dev/null | cut -d' ' -f1)
	sed -i \
		-e "s|^\([[:space:]]*id = \)[0-9.]*$|\1$vpn|" \
		-e "s|^\([[:space:]]*dns = \)[0-9.]*$|\1$vpn|" \
		-e "s|^\([[:space:]]*local_ts = \)[0-9./]*$|\1$vip|" \
		-e "s|^\([[:space:]]*addrs = \)[0-9./]*$|\1$pool|" "$f" 2>/dev/null
	a=$(md5sum "$f" 2>/dev/null | cut -d' ' -f1)
	[ "$b" = "$a" ] && { printf '0\n'; return 0; }
	if [ "$noreload" != '1' ] && [ -x /usr/sbin/swanctl ]; then
		/usr/sbin/swanctl --load-all >/dev/null 2>&1 || true
	fi
	printf '1\n'
}

wloc_env_dump() {
	local vip="${1:-}" dev="${2:-}" vpn="${3:-}" pool="${4:-}"
	[ -z "$vip" ]  && vip=$(wloc_vip)
	[ -z "$dev" ]  && dev=$(wloc_vip_dev "${vip%%/*}")
	[ -z "$vpn" ]  && vpn=$(wloc_vpn_server)
	[ -z "$pool" ] && pool=$(wloc_pool_subnet)
	printf 'lan_ip=%s\n' "$(wloc_lan_ip)"
	printf 'lan_dev=%s\n' "$(wloc_lan_dev)"
	printf 'wan_ip=%s\n' "$(wloc_wan_ip)"
	printf 'vip=%s\n' "$vip"
	printf 'vip_dev=%s\n' "$dev"
	printf 'vpn_server=%s\n' "$vpn"
	printf 'vpn_server_mode=%s\n' "$(wloc_uci wlocop.@wlocop[0].vpn_server_mode 2>/dev/null)"
	printf 'tunnel_pool=%s\n' "$pool"
	printf 'gs_loc_address=/gs-loc.apple.com/%s\n' "${vip%%/*}"
	printf 'lib_ver=%s\n' "$WLOC_LIB_VER"
}

# ---------- 总入口 ----------
# $1 = "--boot" 时只写配置、不碰任何服务 (uci-defaults / 系统首次启动阶段),
#      避免在网络服务尚未就绪时 reload 造成 DNS 空窗。
wloc_env_sync() {
	local boot="${1:-}" vip vipaddr dev vpn pool dns_ch fw_ch sw_ch ok=0 sw_noreload=0
	[ "$boot" = '--boot' ] && sw_noreload=1
	vip=$(wloc_vip)
	vipaddr=${vip%%/*}
	dev=$(wloc_vip_dev "$vipaddr")
	vpn=$(wloc_vpn_server)
	pool=$(wloc_pool_subnet)

	dns_ch=$(wloc_sync_dnsmasq "$vipaddr")
	fw_ch=$(wloc_sync_firewall "$vipaddr")
	sw_ch=$(wloc_sync_swanctl "$vpn" "$vip" "$pool" "$sw_noreload")

	wloc_env_dump "$vip" "$dev" "$vpn" "$pool" > /var/run/wlocop.env 2>/dev/null || true

	if [ "$boot" = '--boot' ]; then
		wloc_log "首启配置完成: vip=$vip dev=$dev vpn=$vpn pool=$pool (boot 模式不 reload)"
		return 0
	fi

	# UCI 已正确但 dnsmasq 仍在跑旧配置 (例如在线 opkg 安装) -> reload。
	# 注意: 只 reload, 绝不 restart。
	if grep -qs "address=/gs-loc.apple.com/$vipaddr" /var/etc/dnsmasq.conf.* 2>/dev/null; then
		ok=1
	fi
	if [ "$dns_ch" = '1' ] || [ "$ok" = '0' ]; then
		if [ -x /etc/init.d/dnsmasq ]; then
			/etc/init.d/dnsmasq reload >/dev/null 2>&1 \
				&& wloc_log 'dnsmasq reload 完成' \
				|| wloc_log '警告: dnsmasq reload 失败, 请手动执行 /etc/init.d/dnsmasq reload'
		fi
	fi
	if [ "$fw_ch" = '1' ] && [ -x /etc/init.d/firewall ]; then
		/etc/init.d/firewall reload >/dev/null 2>&1 || true
	fi
	wloc_log "同步完成: vip=$vip dev=$dev vpn=$vpn pool=$pool dns=$dns_ch fw=$fw_ch swanctl=$sw_ch"
}
