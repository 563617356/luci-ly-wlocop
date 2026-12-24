'use strict';
'require view';
'require form';
'require uci';
'require fs';
'require dom';

// 轻量 i18n：LuCI 原生 _() 依赖编译后的 po/lmo，而本包 Makefile 的
// Build/Compile 为空（没有接 po 编译链），英文环境会退化成中文原文。
// 这里内置 zh/en 字典作为兜底：中文直接返回 msgid，英文查表。
// 默认跟随浏览器语言，用户可在「运行状态」面板里切换并持久化。
var WLOC_I18N = {
	en: {
		' 次': ' times',
		' 点': ' points',
		'GCJ-02（高德/腾讯）': 'GCJ-02 (Amap/Tencent)',
		'GPX 轨迹模拟': 'GPX Route Simulation',
		'TLS 握手失败': 'TLS handshake failures',
		'WGS-84（GPS 原始）': 'WGS-84 (raw GPS)',
		'WLOC 2.0 虚拟定位': 'WLOC 2.0 Virtual Location',
		'WLOC 改写命中': 'WLOC rewrites',
		'MITM 握手成功': 'MITM handshakes OK',
		'运行中': 'running',
		'未运行': 'not running',
		'已启用': 'enabled',
		'未启用': 'disabled',
		'查询中…': 'Querying…',
		'查询失败: ': 'Query failed: ',
		'格式错误': 'Invalid format',
		'admin 选点页': 'Admin picker page',
		'wlocop 服务': 'wlocop service',
		'「重新加载」会让服务重读配置并重启进程；保存坐标无需重启，即时生效。': 'Reload restarts the process and re-reads config; saving coordinates takes effect immediately without restart.',
		'上海人民广场': 'Shanghai People\'s Square',
		'上游 DNS': 'Upstream DNS',
		'仅显示含 wlocop 的日志, 最新 60 行; 出现 “[patch] 已改写” 即表示改写成功': 'Latest 60 log lines containing wlocop; "[patch] 已改写" means a successful rewrite',
		'保存坐标': 'Save coordinates',
		'修改监听地址 / 上游 DNS 后需点击下方「重启 wlocop」才生效': 'After changing listen address / upstream DNS, click Reload wlocop below to apply',
		'停止': 'Stop',
		'关闭后不拦截/改写 WLOC 响应': 'When disabled, WLOC responses are not intercepted or rewritten',
		'刷新': 'Refresh',
		'北京天安门': 'Beijing Tiananmen',
		'单次': 'Once',
		'启动': 'Start',
		'启用服务': 'Enable service',
		'在此粘贴 GPX 1.0/1.1 XML 内容': 'Paste GPX 1.0/1.1 XML here',
		'地形海拔': 'Terrain elevation',
		'坐标请设在与你真实位置明显不同的地方, 否则验证时看不出变化。从高德/腾讯地图复制坐标时, 请把输入坐标系选为 GCJ-02。': 'Set the coordinates clearly away from your real location, otherwise changes are hard to verify. When copying from Amap/Tencent, select GCJ-02 as the input datum.',
		'垂直精度 (米)': 'Vertical accuracy (m)',
		'垂直精度必须是非负整数（米）': 'Vertical accuracy must be a non-negative integer (m)',
		'处理中…': 'Working…',
		'失败: ': 'Failed: ',
		'完成': 'Done',
		'导入中…': 'Importing…',
		'导入后按速度在轨迹上移动；iOS 每次查询都会取当前时刻的位置，无需在路由器上开定时器。': 'After import the position moves along the route at the chosen speed; every iOS query picks up the current position, no timer needed on the router.',
		'导入失败: ': 'Import failed: ',
		'导入并开始播放': 'Import and play',
		'已保存': 'Saved',
		'已停止': 'Stopped',
		'已停用虚拟定位': 'Virtual location disabled',
		'已填入真实海拔 ': 'Filled real elevation ',
		'已完成': 'Finished',
		'已完成: ': 'Done: ',
		'已导入 ': 'Imported ',
		'已执行: ': 'Executed: ',
		'已暂停': 'Paused',
		'广州塔': 'Canton Tower',
		'当前状态': 'Current status',
		'往返': 'Ping-pong',
		'循环': 'Loop',
		'循环模式': 'Loop mode',
		'快捷预设': 'Quick presets',
		'手机连接的地址 (dnsmasq 已把 5 个定位域名劫持到此, 通常是 :443)': 'Address phones connect to (dnsmasq hijacks the 5 location domains here, usually :443)',
		'执行中…': 'Running…',
		'按当前坐标查询真实海拔': 'Query real elevation for current coordinates',
		'按速度': 'By speed',
		'按 GPX 时间': 'By GPX time',
		'播放': 'Play',
		'播放中': 'Playing',
		'暂停': 'Pause',
		'服务配置': 'Service configuration',
		'未导入轨迹': 'No route imported',
		'水平精度 (米)': 'Horizontal accuracy (m)',
		'水平精度必须是非负整数（米）': 'Horizontal accuracy must be a non-negative integer (m)',
		'海拔 (米，可为负)': 'Altitude (m, may be negative)',
		'海拔必须是有效数字，可为负数': 'Altitude must be a valid number (negative allowed)',
		'随机扰动半径 (米，0=关闭)': 'Random jitter radius (m, 0=off)',
		'扰动半径必须是非负数字（米）': 'Jitter radius must be a non-negative number (m)',
		'清空轨迹': 'Clear route',
		'清除（停用定位）': 'Clear (disable location)',
		'状态读取失败': 'Could not read status',
		'留空则 /admin/* 管理 API 不校验令牌': 'Leave empty to disable token auth for /admin/* API',
		'监听地址': 'Listen address',
		'可选 HTTP 代理监听': 'Optional HTTP proxy listen',
		'管理 API 令牌': 'Admin API token',
		'管理 API 监听': 'Admin API listen',
		'选点页 / 设置 API 监听 (iPhone Safari 访问 http://<LAN IP>:<端口>/)': 'Picker page / settings API listen (iPhone Safari opens http://<LAN IP>:<port>/)',
		'粘贴 GPX XML': 'Paste GPX XML',
		'纬度': 'Latitude',
		'经度': 'Longitude',
		'经纬度必须是有效数字': 'Latitude and longitude must be valid numbers',
		'继续': 'Resume',
		'自动（中国大陆按 GCJ-02）': 'Auto (GCJ-02 in mainland China)',
		'虚拟定位坐标': 'Virtual coordinates',
		'解析真实源站用的上游 DNS, 必须绕过本机 dnsmasq 劫持 (例如 1.1.1.1:53)': 'DNS used to resolve the real origin; must bypass local dnsmasq hijack (e.g. 1.1.1.1:53)',
		'HTTP CONNECT 代理 (Wi-Fi 手动代理 / Surge 等链式代理); 留空关闭': 'HTTP CONNECT proxy (Wi-Fi manual proxy / Surge chains); empty disables',
		'请先填写有效经纬度': 'Enter valid latitude and longitude first',
		'请先粘贴 GPX 内容': 'Paste GPX content first',
		'读取中…': 'Loading…',
		'轨迹状态': 'Route status',
		'输入坐标系': 'Input datum',
		'运行日志': 'Runtime log',
		'运行状态': 'Service status',
		'速度 (m/s)': 'Speed (m/s)',
		'推进方式': 'Advance mode',
		'重启 wlocop': 'Reload wlocop',
		'界面语言': 'Interface language',
		'安全提示: 仅适用于尚未修复 CVE-2026-114015 的 iOS/iPadOS（27.3.1 / 18.7.13 / 17.7.12 起已修复不可用）；选点页无鉴权，请勿把 admin 端口暴露到公网。': 'Security: only works on iOS/iPadOS without the CVE-2026-114015 fix (patched since 27.3.1 / 18.7.13 / 17.7.12); the picker page has no auth — never expose the admin port to the internet.',
		'当前为对照组调试模式：发送的是可解析自签证书，正常系统会拒绝，改写不会生效。': 'Control/debug mode is on: a parseable self-signed certificate is sent; normal devices reject it, so rewriting will not work.',
		'尚无 MITM 握手记录：确认 dnsmasq 已劫持 5 个定位域名，或 iPhone 已把 Wi-Fi 代理指向本机 8463。': 'No MITM handshakes yet: check dnsmasq hijacks the 5 location domains, or set the iPhone Wi-Fi proxy to this router on 8463.',
		'有 MITM 握手但从未改写成功：确认已保存目标坐标、请求路径为 /clls/wloc，且系统未修复 CVE。': 'MITM handshakes seen but no successful rewrite: check a target is saved, the path is /clls/wloc, and the OS is unpatched.'
	}
};

var WLOC_LANG = 'zh';
try {
	var savedLang = localStorage.getItem('wlocop_lang');
	WLOC_LANG = savedLang || ((navigator.language || '').toLowerCase().indexOf('zh') === 0 ? 'zh' : 'en');
} catch (e) {}

function L(s) {
	return (WLOC_LANG === 'en' && WLOC_I18N.en[s]) ? WLOC_I18N.en[s] : s;
}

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
		altitude: 480, vertical_accuracy: 10, randomRadius: 0, enabled: false };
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
		[ ok ? L(okText) : L(badText) ]);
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
			runCmd('/sbin/logread', ['-e', 'wlocop'])
		]);
	},

	render: function (data) {
		var coord = parseCoord(text(data[1]));
		var wlocopRunning = outLines(data[2]).length > 0;
		var logLines = outLines(data[3]);
		var mitmOk = logLines.filter(function (l) { return l.indexOf('握手成功') >= 0; }).length;
		var patchOk = logLines.filter(function (l) { return l.indexOf('[patch] 已改写') >= 0; }).length;
		var handshakeErr = logLines.filter(function (l) { return l.indexOf('TLS 握手失败') >= 0; }).length;
		var controlOn = String(uci.get('wlocop', '@wlocop[0]', 'control') || '0') === '1';
		var adminListenVal = String(uci.get('wlocop', '@wlocop[0]', 'admin_listen') || '0.0.0.0:8080');
		var adminPort = (adminListenVal.match(/:(\d+)\s*$/) || [])[1] || '8080';
		var host = (window.location && window.location.hostname) ? window.location.hostname : 'router';
		var uiURL = 'http://' + host + ':' + adminPort + '/';

		// ---------- 1) 服务配置 (UCI) ----------
		var m = new form.Map('wlocop', L('WLOC 2.0 虚拟定位'));

		var svc = m.section(form.TypedSection, 'wlocop', L('服务配置'),
			L('修改监听地址 / 上游 DNS 后需点击下方「重启 wlocop」才生效'));
		svc.anonymous = true;
		svc.option(form.Flag, 'enabled', L('启用服务'), L('关闭后不拦截/改写 WLOC 响应'));
		svc.option(form.Value, 'listen', L('监听地址'),
			L('手机连接的地址 (dnsmasq 已把 5 个定位域名劫持到此, 通常是 :443)'));
		svc.option(form.Value, 'proxy_listen', L('可选 HTTP 代理监听'),
			L('HTTP CONNECT 代理 (Wi-Fi 手动代理 / Surge 等链式代理); 留空关闭'));
		svc.option(form.Value, 'upstream_dns', L('上游 DNS'),
			L('解析真实源站用的上游 DNS, 必须绕过本机 dnsmasq 劫持 (例如 1.1.1.1:53)'));
		svc.option(form.Value, 'admin_listen', L('管理 API 监听'),
			L('选点页 / 设置 API 监听 (iPhone Safari 访问 http://<LAN IP>:<端口>/)'));
		svc.option(form.Value, 'admin_token', L('管理 API 令牌'),
			L('留空则 /admin/* 管理 API 不校验令牌'));

		// ---------- 2) 运行状态 ----------
		var svcMsg = E('span', {}, [ '' ]);

		function doCtl(action) {
			svcMsg.textContent = L('执行中…');
			return fs.exec('/etc/init.d/wlocop', [action]).then(function () {
				svcMsg.textContent = L('已完成: ') + action;
				window.setTimeout(function () { window.location.reload(); }, 800);
			}).catch(function (e) {
				svcMsg.textContent = L('失败: ') + (e && e.message ? e.message : e);
			});
		}

		var statusNodes = [
			kvRow(L('wlocop 服务'), label(wlocopRunning, '运行中', '未运行')),
			kvRow(L('MITM 握手成功'), E('span', {
				'class': 'label ' + (mitmOk > 0 ? 'success' : 'warning')
			}, [ String(mitmOk) + L(' 次') ])),
			kvRow(L('WLOC 改写命中'), E('span', {
				'class': 'label ' + (patchOk > 0 ? 'success' : 'warning')
			}, [ String(patchOk) + L(' 次') ])),
			kvRow(L('TLS 握手失败'), E('span', {
				'class': 'label ' + (handshakeErr > 0 ? 'warning' : 'success')
			}, [ String(handshakeErr) + L(' 次') ])),
			kvRow(L('admin 选点页'), E('span', {}, [
				E('a', { 'href': uiURL, 'target': '_blank', 'rel': 'noreferrer' }, [ uiURL ])
			])),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', { 'class': 'cbi-button cbi-button-reload', 'click': function () { doCtl('restart'); } },
					[ L('重启 wlocop') ]), ' ',
				E('button', { 'class': 'cbi-button', 'click': function () { doCtl('start'); } },
					[ L('启动') ]), ' ',
				E('button', { 'class': 'cbi-button cbi-button-reset', 'click': function () { doCtl('stop'); } },
					[ L('停止') ]), ' ',
				svcMsg
			])
		];

		if (controlOn) {
			statusNodes.push(E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				L('当前为对照组调试模式：发送的是可解析自签证书，正常系统会拒绝，改写不会生效。')
			]));
		}
		if (wlocopRunning && mitmOk === 0) {
			statusNodes.push(E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				L('尚无 MITM 握手记录：确认 dnsmasq 已劫持 5 个定位域名，或 iPhone 已把 Wi-Fi 代理指向本机 8463。')
			]));
		} else if (mitmOk > 0 && patchOk === 0) {
			statusNodes.push(E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
				L('有 MITM 握手但从未改写成功：确认已保存目标坐标、请求路径为 /clls/wloc，且系统未修复 CVE。')
			]));
		}
		statusNodes.push(E('div', { 'class': 'cbi-value cbi-value-last alert-message' }, [
			L('安全提示: 仅适用于尚未修复 CVE-2026-114015 的 iOS/iPadOS（27.3.1 / 18.7.13 / 17.7.12 起已修复不可用）；选点页无鉴权，请勿把 admin 端口暴露到公网。')
		]));

		var langSel = E('select', { 'class': 'cbi-input-select', 'change': function (ev) {
			var v = ev && ev.target ? ev.target.value : 'zh';
			try { localStorage.setItem('wlocop_lang', v); } catch (e) {}
			window.location.reload();
		} }, [
			E('option', { 'value': 'zh', 'selected': WLOC_LANG === 'zh' }, [ '中文' ]),
			E('option', { 'value': 'en', 'selected': WLOC_LANG === 'en' }, [ 'English' ])
		]);
		statusNodes.push(kvRow(L('界面语言'), langSel));

		var statusPanel = panel(L('运行状态'), statusNodes);

		// ---------- 3) 虚拟坐标 ----------
		// 默认值与上游 OpenHRTT/wloc 的 AppWLocLockParameters 一致：
		// 水平 4、垂直 10、海拔 480。
		var lat = E('input', { 'class': 'cbi-input-text', 'value': String(coord.latitude != null ? coord.latitude : '') });
		var lon = E('input', { 'class': 'cbi-input-text', 'value': String(coord.longitude != null ? coord.longitude : '') });
		var hacc = E('input', { 'class': 'cbi-input-text', 'value': String(coord.accuracy != null ? coord.accuracy : 4) });
		var alt = E('input', { 'class': 'cbi-input-text', 'value': String(coord.altitude != null ? coord.altitude : 480) });
		var vacc = E('input', { 'class': 'cbi-input-text', 'value': String(coord.vertical_accuracy != null ? coord.vertical_accuracy : 10) });
		var radius = E('input', { 'class': 'cbi-input-text', 'value': String(coord.randomRadius != null ? coord.randomRadius : 0) });
		// WLOC 响应按 WGS-84 解释坐标，而国内地图常给出 GCJ-02。
		// 指定输入坐标系后由服务端统一转换，避免约 500 m 的系统性偏移。
		var datum = E('select', { 'class': 'cbi-input-select' }, [
			E('option', { 'value': 'wgs84' }, [ L('WGS-84（GPS 原始）') ]),
			E('option', { 'value': 'gcj02' }, [ L('GCJ-02（高德/腾讯）') ]),
			E('option', { 'value': 'auto' }, [ L('自动（中国大陆按 GCJ-02）') ])
		]);
		var coordMsg = E('span', {}, [ '' ]);

		function withMsg(promise) {
			coordMsg.textContent = L('处理中…');
			return promise.then(function () {
				coordMsg.textContent = L('已保存');
			}).catch(function (e) {
				coordMsg.textContent = L('失败: ') + (e && e.message ? e.message : e);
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
				coordMsg.textContent = L('经纬度必须是有效数字');
				return Promise.resolve();
			}
			if (!numOk(alt.value)) {
				coordMsg.textContent = L('海拔必须是有效数字，可为负数');
				return Promise.resolve();
			}
			if (!numOk(hacc.value) || Number(hacc.value) < 0) {
				coordMsg.textContent = L('水平精度必须是非负整数（米）');
				return Promise.resolve();
			}
			if (!numOk(vacc.value) || Number(vacc.value) < 0) {
				coordMsg.textContent = L('垂直精度必须是非负整数（米）');
				return Promise.resolve();
			}
			if (!numOk(radius.value) || Number(radius.value) < 0) {
				coordMsg.textContent = L('扰动半径必须是非负数字（米）');
				return Promise.resolve();
			}
			return withMsg(fs.exec('/usr/bin/wlocop', [
				'set',
				'-lat', lat.value,
				'-lon', lon.value,
				'-acc', hacc.value,
				'-altitude', alt.value,
				'-vacc', vacc.value,
				'-random-radius', radius.value,
				'-datum', datum.value
			]));
		}

		function clearCoord() {
			return withMsg(fs.exec('/usr/bin/wlocop', ['clear'])).then(function () {
				coordMsg.textContent = L('已停用虚拟定位');
			});
		}

		// 地形海拔是 best-effort：两个公开 API 都失败时只提示，不改动输入框。
		function queryAltitude() {
			if (!numOk(lat.value) || !numOk(lon.value)) {
				coordMsg.textContent = L('请先填写有效经纬度');
				return Promise.resolve();
			}
			coordMsg.textContent = L('查询中…');
			return fs.exec('/usr/bin/wlocop', [
				'elevation',
				'-lat', lat.value,
				'-lon', lon.value,
				'-datum', datum.value
			]).then(function (res) {
				try {
					var d = JSON.parse((res && res.stdout) || '');
					if (d.success) {
						alt.value = d.altitude;
						coordMsg.textContent = L('已填入真实海拔 ') + d.altitude + ' m (' + d.source + ')';
					} else {
						coordMsg.textContent = L('查询失败: ') + (d.error || '');
					}
				} catch (e) {
					coordMsg.textContent = L('查询失败: 返回格式错误');
				}
			}).catch(function (e) {
				coordMsg.textContent = L('查询失败: ') + (e && e.message ? e.message : e);
			});
		}

		// 快捷预设带上各城市的典型海拔与精度，让"点一下就有合理值"。
		// 海拔取城市中心大致高程；水平/垂直精度用上游默认值 4 / 10。
		var presets = [
			[ L('北京天安门'), 39.9087, 116.3975, 44 ],
			[ L('上海人民广场'), 31.2304, 121.4737, 8 ],
			[ L('广州塔'), 23.1065, 113.3245, 108 ]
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
		var altQueryBtn = E('button', {
			'class': 'cbi-button',
			'click': queryAltitude
		}, [ L('按当前坐标查询真实海拔') ]);

		var coordPanel = panel(L('虚拟定位坐标'), [
			kvRow(L('当前状态'), label(coord.enabled, '已启用', '未启用')),
			kvRow(L('纬度'), lat),
			kvRow(L('经度'), lon),
			kvRow(L('输入坐标系'), datum),
			kvRow(L('水平精度 (米)'), hacc),
			kvRow(L('海拔 (米，可为负)'), alt),
			kvRow(L('垂直精度 (米)'), vacc),
			kvRow(L('随机扰动半径 (米，0=关闭)'), radius),
			kvRow(L('快捷预设'), presetRow),
			kvRow(L('地形海拔'), altQueryBtn),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', { 'class': 'cbi-button cbi-button-apply', 'click': saveCoord }, [ L('保存坐标') ]), ' ',
				E('button', { 'class': 'cbi-button cbi-button-remove', 'click': clearCoord }, [ L('清除（停用定位）') ]), ' ',
				coordMsg
			])
		], L('坐标请设在与你真实位置明显不同的地方, 否则验证时看不出变化。从高德/腾讯地图复制坐标时, 请把输入坐标系选为 GCJ-02。'));

		// ---------- 3.5) GPX 轨迹模拟 ----------
		// LuCI 无法直接 POST 到 gs-loc 域名，统一走 CLI，与选点页共用 route.json。
		var gpxText = E('textarea', {
			'class': 'cbi-input-textarea',
			'style': 'width:100%;height:90px;font-family:monospace;font-size:11px',
			'placeholder': L('在此粘贴 GPX 1.0/1.1 XML 内容')
		}, [ '' ]);
		var gpxSpeed = E('input', { 'class': 'cbi-input-text', 'value': '10' });
		var gpxMode = E('select', { 'class': 'cbi-input-select' }, [
			E('option', { 'value': 'loop' }, [ L('循环') ]),
			E('option', { 'value': 'pingpong' }, [ L('往返') ]),
			E('option', { 'value': 'once' }, [ L('单次') ])
		]);
		var gpxTimeMode = E('select', { 'class': 'cbi-input-select' }, [
			E('option', { 'value': 'speed' }, [ L('按速度') ]),
			E('option', { 'value': 'time' }, [ L('按 GPX 时间') ])
		]);
		var routeMsg = E('span', {}, [ '' ]);
		var routeStatusBox = E('span', {}, [ L('读取中…') ]);

		function routeJSON(res) {
			try { return JSON.parse((res && res.stdout) || ''); }
			catch (e) { return null; }
		}

		function importRoute() {
			if (!gpxText.value || gpxText.value.trim() === '') {
				routeMsg.textContent = L('请先粘贴 GPX 内容');
				return Promise.resolve();
			}
			routeMsg.textContent = L('导入中…');
			return fs.writefile('/tmp/wlocop-import.gpx', gpxText.value).then(function () {
				var args = [
					'gpx', 'import',
					'--file=/tmp/wlocop-import.gpx',
					'--speed=' + gpxSpeed.value,
					'--mode=' + gpxMode.value
				];
				if (gpxTimeMode.value === 'time') args.push('--use-time');
				return fs.exec('/usr/bin/wlocop', args);
			}).then(function (res) {
				var d = routeJSON(res);
				if (d && d.success) {
					routeMsg.textContent = L('已导入 ') + d.name + ' (' + d.points + L(' 点') + ')';
					return fs.exec('/usr/bin/wlocop', ['gpx', 'play']);
				}
				routeMsg.textContent = L('导入失败: ') + ((d && d.error) || L('格式错误'));
			}).then(function () {
				return refreshRoute();
			}).catch(function (e) {
				routeMsg.textContent = L('导入失败: ') + (e && e.message ? e.message : e);
			});
		}

		function routeCtl(action) {
			return fs.exec('/usr/bin/wlocop', ['gpx', action]).then(function () {
				routeMsg.textContent = L('已执行: ') + action;
				return refreshRoute();
			}).catch(function (e) {
				routeMsg.textContent = L('失败: ') + (e && e.message ? e.message : e);
			});
		}

		function refreshRoute() {
			return fs.exec('/usr/bin/wlocop', ['gpx', 'status']).then(function (res) {
				var d = routeJSON(res);
				if (!d || !d.success) { routeStatusBox.textContent = L('状态读取失败'); return; }
				if (!d.points) { routeStatusBox.textContent = L('未导入轨迹'); return; }
				var state = d.active ? (d.paused ? L('已暂停') : (d.finished ? L('已完成') : L('播放中'))) : L('已停止');
				routeStatusBox.textContent = state + ' · ' + d.name + ' · ' + d.points + L(' 点') + ' · '
					+ Math.round(d.distance_m) + ' m · ' + (d.speed_mps || 0).toFixed(1) + ' m/s · '
					+ Math.round((d.progress || 0) * 100) + '%';
			}).catch(function () { /* 定时刷新静默失败 */ });
		}
		refreshRoute();
		setInterval(refreshRoute, 2000);

		var routePanel = panel(L('GPX 轨迹模拟'), [
			kvRow(L('粘贴 GPX XML'), gpxText),
			kvRow(L('速度 (m/s)'), gpxSpeed),
			kvRow(L('推进方式'), gpxTimeMode),
			kvRow(L('循环模式'), gpxMode),
			kvRow(L('轨迹状态'), routeStatusBox),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', { 'class': 'cbi-button cbi-button-apply', 'click': importRoute }, [ L('导入并开始播放') ]), ' ',
				E('button', { 'class': 'cbi-button', 'click': function () { routeCtl('play'); } }, [ L('播放') ]), ' ',
				E('button', { 'class': 'cbi-button', 'click': function () { routeCtl('pause'); } }, [ L('暂停') ]), ' ',
				E('button', { 'class': 'cbi-button', 'click': function () { routeCtl('resume'); } }, [ L('继续') ]), ' ',
				E('button', { 'class': 'cbi-button', 'click': function () { routeCtl('stop'); } }, [ L('停止') ]), ' ',
				E('button', { 'class': 'cbi-button cbi-button-remove', 'click': function () { routeCtl('clear'); } }, [ L('清空轨迹') ]), ' ',
				routeMsg
			])
		], L('导入后按速度在轨迹上移动；iOS 每次查询都会取当前时刻的位置，无需在路由器上开定时器。'));

		// ---------- 4) 运行日志 ----------
		var logBox = E('textarea', {
			'class': 'cbi-input-textarea',
			'readonly': 'readonly',
			'style': 'width:100%;height:220px;font-family:monospace;font-size:12px',
			'wrap': 'off'
		}, [ logLines.slice(-60).join('\n') ]);

		var logPanel = panel(L('运行日志'), [
			E('div', {}, [ logBox ]),
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', {
					'class': 'cbi-button cbi-button-reload',
					'click': function () { window.location.reload(); }
				}, [ L('刷新') ])
			])
		], L('仅显示含 wlocop 的日志, 最新 60 行; 出现 “[patch] 已改写” 即表示改写成功'));

		// form.Map 是 LuCI 的类实例, 不是 DOM 节点 —— 必须先 render() 拿到
		// 真正的 mapEl 才能返回。直接 return m 的话, DOM.content() 会把它
		// String() 成 "[Anonymous22Class] { ... }" 的类源码显示在页面上,
		// 而且 UCI 表单压根没渲染出来（Save & Apply 也就成了空操作）。
		return m.render().then(function (mapEl) {
			return [ mapEl, statusPanel, coordPanel, routePanel, logPanel ];
		});
	}
});
