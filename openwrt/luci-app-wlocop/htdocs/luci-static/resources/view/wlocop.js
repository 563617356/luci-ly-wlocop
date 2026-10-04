'use strict';
'require view';
'require form';
'require uci';
'require fs';
'require dom';

// wlocop 坐标状态 (单一真相源 = /etc/wlocop/settings.json), 通过本地 CLI 读写, 不依赖 admin HTTP API。
function parseCoord(raw) {
	try {
		var o = JSON.parse(raw);
		if (o && typeof o === 'object') return o;
	} catch (e) {}
	return { latitude: 0, longitude: 0, accuracy: 25, enabled: false };
}

return view.extend({
	handleSaveApply: null,
	handleSave: null,
	handleReset: null,

	load: function () {
		// UCI 服务配置 + wlocop get 当前坐标
		return Promise.all([
			uci.load('wlocop'),
			fs.exec('/usr/bin/wlocop', ['get']).then(function (out) {
				return out || '{}';
			}).catch(function () {
				return '{}';
			})
		]);
	},

	render: function (data) {
		var coord = parseCoord(data[1]);

		var m = new form.Map('wlocop', _('WLOC 虚拟定位'));

		// ---- 服务配置 (UCI) ----
		var svc = m.section(form.TypedSection, 'wlocop', _('服务配置'));
		svc.anonymous = true;
		svc.option(form.Flag, 'enabled', _('启用服务'),
			_('关闭后不拦截/改写 WLOC 响应'));
		svc.option(form.Value, 'listen', _('监听地址'),
			_('手机连接的地址 (通常被 dnsmasq 劫持到此处, 例如 :443)'));
		svc.option(form.Value, 'upstream_dns', _('上游 DNS'),
			_('解析真实 Apple 用的 DNS, 必须绕过本机劫持 (例如 1.1.1.1:53)'));
		svc.option(form.Value, 'admin_listen', _('管理 API 监听'),
			_('127.0.0.1:8080 仅本机; 暴露到 LAN 前务必设置 admin_token'));
		svc.option(form.Value, 'admin_token', _('管理 API 令牌'),
			_('留空则管理 API 不校验 (仅建议配合 127.0.0.1 监听)'));

		// ---- 虚拟定位坐标 (非 UCI, 走 wlocop CLI) ----
		var lat = E('input', { 'class': 'cbi-input-text', 'value': String(coord.latitude != null ? coord.latitude : '') });
		var lon = E('input', { 'class': 'cbi-input-text', 'value': String(coord.longitude != null ? coord.longitude : '') });
		var acc = E('input', { 'class': 'cbi-input-text', 'value': String(coord.accuracy != null ? coord.accuracy : 25) });
		var status = E('span', { 'class': coord.enabled ? 'label success' : 'label warning' },
			[ coord.enabled ? _('已启用') : _('未启用') ]);
		var msg = E('span', {}, [ '' ]);

		function saveCoord() {
			msg.textContent = _('保存中…');
			fs.exec('/usr/bin/wlocop', ['set', '-lat', lat.value, '-lon', lon.value, '-acc', acc.value])
				.then(function () {
					status.textContent = _('已启用');
					status.className = 'label success';
					msg.textContent = _('坐标已保存');
				})
				.catch(function (e) {
					msg.textContent = _('保存失败: ') + e;
				});
		}

		function clearCoord() {
			msg.textContent = _('清除中…');
			fs.exec('/usr/bin/wlocop', ['clear'])
				.then(function () {
					status.textContent = _('未启用');
					status.className = 'label warning';
					msg.textContent = _('已停用虚拟定位');
				})
				.catch(function (e) {
					msg.textContent = _('清除失败: ') + e;
				});
		}

		var saveBtn = E('button', {
			'class': 'cbi-button cbi-button-apply',
			'click': saveCoord
		}, [ _('保存坐标') ]);
		var clearBtn = E('button', {
			'class': 'cbi-button cbi-button-remove',
			'click': clearCoord
		}, [ _('清除（停用定位）') ]);

		function row(label, input) {
			return E('div', { 'class': 'cbi-value' }, [
				E('label', { 'class': 'cbi-value-title' }, [ label ]),
				E('div', { 'class': 'cbi-value-field' }, [ input ])
			]);
		}

		var coordPanel = E('div', { 'class': 'cbi-map' }, [
			E('h2', {}, [ _('虚拟定位坐标') ]),
			E('div', { 'class': 'cbi-section' }, [
				E('p', {}, [ _('当前状态：'), status ]),
				row(_('纬度'), lat),
				row(_('经度'), lon),
				row(_('精度 (米)'), acc),
				E('div', { 'class': 'cbi-page-actions' }, [ saveBtn, ' ', clearBtn, ' ', msg ])
			])
		]);

		return [ m, coordPanel ];
	}
});
