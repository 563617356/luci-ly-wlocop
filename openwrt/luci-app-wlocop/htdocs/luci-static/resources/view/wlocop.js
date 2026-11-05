'use strict';
'require view';
'require form';
'require uci';
'require fs';
'require dom';

// 虚拟坐标的唯一真相源是 /etc/wlocop/settings.json, 通过本地 CLI 读写
// (不依赖 admin HTTP API), 服务配置走 UCI。

function parseCoord(raw) {
	try {
		var o = JSON.parse(raw);
		if (o && typeof o === 'object') return o;
	} catch (e) {}
	// 兜底默认值与上游 OpenHRTT/wloc 的 AppWLocLockParameters 一致：
	// 水平 4、垂直 10、海拔 480。altitude 缺省给 480 而不是 0——
	// 0 是"海拔为零"的合法值，不能拿来当默认值。
	return { latitude: 0, longitude: 0, accuracy: 4,
		altitude: 480, vertical_accuracy: 10, enabled: false };
}

// fs.exec 的返回值在不同 LuCI 版本里可能是字符串或 {code,stdout},
// 统一成文本。
function text(out) {
	if (out == null) return '';
	if (typeof out === 'string') return out;
	if (typeof out === 'object') {
		if (out.stdout != null) return String(out.stdout);
		if (out.result != null) return String(out.result);
	}
	return String(out);
}

function outLines(out) {
	return text(out).replace(/\r/g, '').split('\n').filter(function (l) {
		return l.trim().length > 0;
	});
}

function runCmd(cmd, args) {
	return fs.exec(cmd, args).catch(function (e) {
		return { __err: String(e && e.message ? e.message : e) };
	});
}

function label(ok, okText, badText) {
	return E('span', { 'class': 'label ' + (ok ? 'success' : 'danger') },
		[ ok ? _(okText) : _(badText) ]);
}

function kvRow(labelText, node) {
	return E('div', { 'class': 'cbi-value' }, [
		E('label', { 'class': 'cbi-value-title' }, [ labelText ]),
		E('div', { 'class': 'cbi-value-field' }, [ node ])
	]);
}

function panel(title, children, description) {
	var body = [ E('h2', {}, [ title ]) ];
	if (description) body.push(E('em', {}, [ description ]));
	body.push(E('div', { 'class': 'cbi-section' }, children));
	return E('div', { 'class': 'cbi-map' }, body);
}

return view.extend({
	// 注意: 不要把 handleSave / handleSaveApply / handleReset 置 null ——
	// 那样会让 UCI 表单的「保存 / 保存并应用」按钮失去默认行为。
	// 服务参数变更需要重启才生效, 由下面的「重启 wlocop」按钮显式触发。

	load: function () {
		return Promise.all([
			uci.load('wlocop'),
			runCmd('/usr/bin/wlocop', ['get']),
			runCmd('/usr/bin/pgrep', ['-f', '/usr/bin/wlocop']),
			runCmd('/usr/bin/pgrep', ['charon']),
			runCmd('/sbin/logread', ['-e', 'wlocop']),
			fs.stat('/etc/wlocop/ca.crt').catch(function () { return null; }),
			runCmd('/usr/bin/wlocop-env', ['show'])
		]);
	},

	render: function (data) {
		var coord = parseCoord(text(data[1]));
		var self = this;

		// wlocop-env show 的自适应探测结果 (key=value, 一行一项)
		var env = {};
		outLines(data[6]).forEach(function (l) {
			var i = l.indexOf('=');
			if (i > 0) env[l.slice(0, i)] = l.slice(i + 1);
		});

		// ---------- 1) 服务配置 (UCI) ----------
		var m = new form.Map('wlocop', _('WLOC 虚拟定位'));

		var svc = m.section(form.TypedSection, 'wlocop', _('服务配置'),
			_('修改监听地址 / 上游 DNS 后需点击下方「重启 wlocop」才生效'));
		svc.anonymous = true;
		svc.option(form.Flag, 'enabled', _('启用服务'), _('关闭后不拦截/改写 WLOC 响应'));
		svc.option(form.Value, 'listen', _('监听地址'),
			_('手机连接的地址 (dnsmasq 已把 gs-loc 劫持到此, 通常是 :443)'));
		svc.option(form.Value, 'upstream_dns', _('上游 DNS'),
			_('解析真实 Apple 用的 DNS, 必须绕过本机劫持 (例如 1.1.1.1:53)'));
		svc.option(form.Value, 'admin_listen', _('管理 API 监听'),
			_('127.0.0.1:8080 仅本机; 暴露到 LAN 前务必设置 admin_token'));
		svc.option(form.Value, 'admin_token', _('管理 API 令牌'),
			_('留空则管理 API 不校验 (仅建议配合 127.0.0.1 监听)'));
		svc.option(form.Value, 'vpn_server', _('VPN 服务端地址 (IKEv2)'),
			_('留空或 auto = 自动取当前 LAN IP (换路由器 / 换网段自动跟随); 填 wan = 取 WAN IP (iPhone 接在上级路由器 WiFi 时用); 也可填固定 IP 或域名。改动后需「重新生成描述文件」'));

		// ---------- 2) 运行状态 ----------
		var wlocopRunning = outLines(data[2]).length > 0;
		var charonRunning = outLines(data[3]).length > 0;
		var logLines = outLines(data[4]);
		var patchCount = logLines.filter(function (l) { return l.indexOf('[patch]') >= 0; }).length;
		var handshakeErrors = logLines.filter(function (l) { return l.indexOf('TLS handshake error') >= 0; }).length;
		var caExists = !!data[5];

		var svcMsg = E('span', {}, [ '' ]);

		function doCtl(action) {
			svcMsg.textContent = _('执行中…');
			return fs.exec('/etc/init.d/wlocop', [action]).then(function () {
				svcMsg.textContent = _('已完成: ') + action;
				window.setTimeout(function () { window.location.reload(); }, 800);
			}).catch(function (e) {
				svcMsg.textContent = _('失败: ') + (e && e.message ? e.message : e);
			});
		}

		var statusNodes = [
			kvRow(_('wlocop 服务'), label(wlocopRunning, '运行中', '未运行')),
			kvRow(_('strongSwan (IKEv2 VPN)'), label(charonRunning, 'charon 运行中', 'charon 未运行')),
			kvRow(_('证书'), label(caExists, 'CA 已生成', 'CA 缺失, 需重新签发')),
			kvRow(_('WLOC 改写命中'), E('span', {
				'class': 'label ' + (patchCount > 0 ? 'success' : 'warning')
			}, [ String(patchCount) + _(' 次') ])),
			kvRow(_('TLS 握手失败'), E('span', {
				'class': 'label ' + (handshakeErrors > 0 ? 'warning' : 'success')
			}, [ String(handshakeErrors) + _(' 次') ]))
		];

		statusNodes.push(E('div', { 'class': 'cbi-page-actions' }, [
			E('button', { 'class': 'cbi-button cbi-button-reload', 'click': function () { doCtl('restart'); } },
				[ _('重启 wlocop') ]), ' ',
			E('button', { 'class': 'cbi-button', 'click': function () { doCtl('start'); } },
				[ _('启动') ]), ' ',
			E('button', { 'class': 'cbi-button cbi-button-reset', 'click': function () { doCtl('stop'); } },
				[ _('停止') ]), ' ',
			svcMsg
		]));

		if (!charonRunning) {
			statusNodes.push(E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				_('strongSwan 未运行: iPhone 不连 VPN 就不会信任自签 CA, WLOC 改写不会生效。')
			]));
		}
		if (patchCount === 0 && handshakeErrors > 0) {
			statusNodes.push(E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				_('握手失败多但从未改写成功 = iPhone 尚未连上 VPN 或未开启证书完全信任。')
			]));
		}

		var statusPanel = panel(_('运行状态'), statusNodes);

		// ---------- 3) 虚拟坐标 ----------
		// 默认值与上游 OpenHRTT/wloc 的 AppWLocLockParameters 一致：
		// 水平 4、垂直 10、海拔 480。旧版本只有"精度 25"一个概念，
		// 现按 Apple WLOC 的字段拆成水平/垂直两个。
		var lat = E('input', { 'class': 'cbi-input-text', 'value': String(coord.latitude != null ? coord.latitude : '') });
		var lon = E('input', { 'class': 'cbi-input-text', 'value': String(coord.longitude != null ? coord.longitude : '') });
		var hacc = E('input', { 'class': 'cbi-input-text', 'value': String(coord.accuracy != null ? coord.accuracy : 4) });
		var alt = E('input', { 'class': 'cbi-input-text', 'value': String(coord.altitude != null ? coord.altitude : 480) });
		var vacc = E('input', { 'class': 'cbi-input-text', 'value': String(coord.vertical_accuracy != null ? coord.vertical_accuracy : 10) });
		var coordMsg = E('span', {}, [ '' ]);

		function withMsg(promise) {
			coordMsg.textContent = _('处理中…');
			return promise.then(function () {
				coordMsg.textContent = _('已保存');
			}).catch(function (e) {
				coordMsg.textContent = _('失败: ') + (e && e.message ? e.message : e);
			});
		}

		/*
		 * 保存前先在浏览器侧校验，省掉一次无谓的服务端往返。
		 * 海拔可为负（低于海平面），所以不能用 `> 0` 判空。
		 */
		function numOk(v) {
			return v != null && v.trim() !== '' && isFinite(Number(v));
		}

		function saveCoord() {
			if (!numOk(lat.value) || !numOk(lon.value)) {
				coordMsg.textContent = _('经纬度必须是有效数字');
				return Promise.resolve();
			}
			if (!numOk(alt.value)) {
				coordMsg.textContent = _('海拔必须是有效数字，可为负数');
				return Promise.resolve();
			}
			if (!numOk(hacc.value) || Number(hacc.value) < 0) {
				coordMsg.textContent = _('水平精度必须是非负整数（米）');
				return Promise.resolve();
			}
			if (!numOk(vacc.value) || Number(vacc.value) < 0) {
				coordMsg.textContent = _('垂直精度必须是非负整数（米）');
				return Promise.resolve();
			}
			return withMsg(fs.exec('/usr/bin/wlocop', [
				'set',
				'-lat', lat.value,
				'-lon', lon.value,
				'-acc', hacc.value,
				'-altitude', alt.value,
				'-vacc', vacc.value
			]));
		}

		function clearCoord() {
			return withMsg(fs.exec('/usr/bin/wlocop', ['clear'])).then(function () {
				coordMsg.textContent = _('已停用虚拟定位');
			});
		}

		// 快捷预设带上各城市的典型海拔与精度，让"点一下就有合理值"。
		// 海拔取城市中心大致高程；水平/垂直精度用上游默认值 4 / 10。
		var presets = [
			[ _('北京天安门'), 39.9087, 116.3975, 44 ],
			[ _('上海人民广场'), 31.2304, 121.4737, 8 ],
			[ _('广州塔'), 23.1065, 113.3245, 108 ]
		];
		var presetRow = E('div', { 'class': 'btn-group' }, presets.map(function (p) {
			return E('button', {
				'class': 'cbi-button',
				'click': function () {
					lat.value = p[1];
					lon.value = p[2];
					alt.value = p[3];
					hacc.value = 4;
					vacc.value = 10;
				}
			}, [ p[0] ]);
		}));

		var coordPanel = panel(_('虚拟定位坐标'), [
			kvRow(_('当前状态'), label(coord.enabled, '已启用', '未启用')),
			kvRow(_('纬度'), lat),
			kvRow(_('经度'), lon),
			kvRow(_('水平精度 (米)'), hacc),
			kvRow(_('海拔 (米，可为负)'), alt),
			kvRow(_('垂直精度 (米)'), vacc),
			kvRow(_('快捷预设'), presetRow),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', { 'class': 'cbi-button cbi-button-apply', 'click': saveCoord }, [ _('保存坐标') ]), ' ',
				E('button', { 'class': 'cbi-button cbi-button-remove', 'click': clearCoord }, [ _('清除（停用定位）') ]), ' ',
				coordMsg
			])
		], _('坐标请设在与你真实位置明显不同的地方, 否则验证时看不出变化。'));

		// ---------- 4) 描述文件 / iOS 侧 ----------
		var profileMsg = E('span', {}, [ '' ]);
		var host = (window.location && window.location.hostname) ? window.location.hostname : '';
		var profileURL = 'http://' + host + '/wlocop-ca.mobileconfig';
		var vpnServer = uci.get('wlocop', '@wlocop[0]', 'vpn_server') || '';
		// env.vpn_server 是已解析后的真实地址 (即使 UCI 里写的是 auto / wan)
		var vpnEffective = env.vpn_server || vpnServer || '(未探测到)';

		function reissue(mode) {
			profileMsg.textContent = _('处理中…');
			return fs.exec('/usr/bin/wlocop-reissue', [mode]).then(function (out) {
				profileMsg.textContent = text(out) || _('完成');
			}).catch(function (e) {
				profileMsg.textContent = _('失败: ') + (e && e.message ? e.message : e);
			});
		}

		var profilePanel = panel(_('iOS 描述文件 / IKEv2 VPN'), [
			kvRow(_('描述文件下载地址'), E('span', {}, [
				E('a', { 'href': profileURL, 'target': '_blank', 'rel': 'noreferrer' }, [ profileURL ])
			])),
			kvRow(_('VPN 服务端 (实际生效)'), E('span', {}, [ String(vpnEffective) ])),
			kvRow(_('VPN 账号'), E('span', {}, [ 'wlocop / wlocop（已内嵌到描述文件, 无需手输）' ])),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', { 'class': 'cbi-button cbi-button-apply', 'click': function () { reissue('profile'); } },
					[ _('重新生成描述文件') ]), ' ',
				E('button', { 'class': 'cbi-button cbi-button-reset', 'click': function () { reissue('ca'); } },
					[ _('重新签发 CA（需重装描述文件）') ]), ' ',
				profileMsg
			]),
			E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				_('iPhone 三步: ① Safari 打开上面的地址安装描述文件（注意是 http, 不是 https, 443 已被 wlocop 占用）; ' +
				  '② 设置 → 通用 → 关于本机 → 证书信任设置 → 开启 wlocop Root CA 完全信任; ' +
				  '③ 设置 → VPN → 连接 wlocop VPN, 然后在室内打开「地图」触发网络定位。')
			]),
			E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				_('该机制依赖 Apple 尚未封堵的行为, 仅 iOS ≤ 27 beta5 有效, 后续版本失效属正常。')
			])
		], _('「重新生成描述文件」沿用现有证书, iPhone 已信任则无需重装; 「重新签发 CA」会让旧根证书失效'));

		// ---------- 4.5) 自适应网络参数 (1.1.02) ----------
		function envLine(k, v) {
			return E('div', {}, [ E('strong', {}, [ k + ': ' ]), String(v || '-') ]);
		}
		var envPanel = panel(_('自适应网络参数'), [
			kvRow(_('自动探测结果'), E('div', { 'style': 'line-height:1.8;font-family:monospace;font-size:12px' }, [
				envLine('LAN IP', env.lan_ip),
				envLine('LAN 网桥', env.lan_dev),
				envLine('WAN IP', env.wan_ip),
				envLine('隧道 VIP', env.vip),
				envLine('VIP 挂载设备', env.vip_dev),
				envLine('隧道地址池', env.tunnel_pool),
				envLine('gs-loc 劫持到', env.gs_loc_address),
				envLine('探测库版本', env.lib_ver)
			])),
			E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				_('这些值每次启动 wlocop 都会重新探测并同步到 dnsmasq / firewall / swanctl, 换 LAN 网段、换网桥、换后台 IP 都无需手改。需要立即生效可执行 wlocop-env sync。')
			])
		], _('UCI 里把 vip / vip_dev / vpn_server 留空或填 auto 即启用自适应; 填具体值则固定。'));

		// ---------- 5) 运行日志 ----------
		var logBox = E('textarea', {
			'class': 'cbi-input-textarea',
			'readonly': 'readonly',
			'style': 'width:100%;height:220px;font-family:monospace;font-size:12px',
			'wrap': 'off'
		}, [ logLines.slice(-60).join('\n') ]);

		var logPanel = panel(_('运行日志'), [
			E('div', {}, [ logBox ]),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', {
					'class': 'cbi-button cbi-button-reload',
					'click': function () { window.location.reload(); }
				}, [ _('刷新') ])
			])
		], _('仅显示含 wlocop 的日志, 最新 60 行; 出现 “[patch] 已改写 WLOC 坐标” 即表示成功'));

		// form.Map 是 LuCI 的类实例, 不是 DOM 节点 —— 必须先 render() 拿到
		// 真正的 mapEl 才能返回。直接 return m 的话, DOM.content() 会把它
		// String() 成 "[Anonymous22Class] { ... }" 的类源码显示在页面上,
		// 而且 UCI 表单压根没渲染出来（Save & Apply 也就成了空操作）。
		return m.render().then(function (mapEl) {
			return [ mapEl, statusPanel, coordPanel, profilePanel, envPanel, logPanel ];
		});
	}
});
