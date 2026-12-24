package main

// selectPageHTML 选点页 (提取自 wloc worker/src/page.js, 同源托管于 /wloc-ui/)
const selectPageHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1,user-scalable=no">
<title>WLOC 虚拟定位</title>
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-title" content="WLOC">
<link rel="stylesheet" href="https://unpkg.com/leaflet@1.9.4/dist/leaflet.css"/>
<script src="https://unpkg.com/leaflet@1.9.4/dist/leaflet.js"></script>
<style>
:root { --blue:#007aff; --green:#34c759; --red:#ff3b30; --gray:#8e8e93; --bg:#f2f2f7; --orange:#ff9500; }
* { margin:0; padding:0; box-sizing:border-box; }
body { font-family:-apple-system,system-ui,"SF Pro","Helvetica Neue",sans-serif; background:var(--bg); }
#map { height:50vh; width:100%; min-height:250px; }
.panel { padding:16px; max-width:600px; margin:0 auto; }
.card { background:#fff; border-radius:12px; padding:16px; margin-bottom:12px; box-shadow:0 1px 3px rgba(0,0,0,.08); }
.card h3 { font-size:15px; font-weight:600; margin-bottom:10px; }
.coords { font-family:"SF Mono",monospace; font-size:14px; color:#333; padding:8px 12px; background:var(--bg); border-radius:8px; word-break:break-all; }
.row { display:flex; gap:8px; margin-top:10px; flex-wrap:wrap; }
.btn { flex:1; min-width:100px; padding:12px 16px; border:none; border-radius:10px; font-size:14px; font-weight:500; cursor:pointer; transition:all .15s; }
.btn-primary { background:var(--blue); color:#fff; }
.btn-primary:active { background:#005bb5; transform:scale(.97); }
.btn-secondary { background:#e5e5ea; color:#333; }
.btn-secondary:active { background:#d1d1d6; transform:scale(.97); }
.btn-danger { background:var(--red); color:#fff; }
.btn-danger:active { background:#d63027; transform:scale(.97); }
.btn.success { background:var(--green); color:#fff; }
.btn-sm { flex:none; min-width:auto; padding:6px 12px; font-size:12px; border-radius:8px; }
.input-row { display:flex; gap:8px; margin-top:10px; }
.input-row input { flex:1; padding:10px 12px; border:1px solid #d1d1d6; border-radius:8px; font-size:14px; outline:none; min-width:0; }
.input-row input:focus { border-color:var(--blue); }
.status { font-size:12px; color:var(--gray); margin-top:8px; text-align:center; }
.error-banner { background:var(--red); color:#fff; padding:14px 16px; border-radius:12px; margin-bottom:12px; font-size:14px; line-height:1.5; display:none; }
.error-banner b { display:block; margin-bottom:4px; }
.toast { position:fixed; top:60px; left:50%; transform:translateX(-50%); background:rgba(0,0,0,.8); color:#fff; padding:10px 20px; border-radius:20px; font-size:14px; opacity:0; transition:opacity .3s; pointer-events:none; z-index:9999; max-width:90vw; text-align:center; }
.toast.show { opacity:1; }
.active-loc { background:var(--bg); border-radius:8px; padding:10px 12px; font-size:13px; color:#333; }
.active-loc .label { font-size:11px; color:var(--gray); margin-bottom:4px; }
.active-loc .value { font-family:"SF Mono",monospace; font-size:13px; }
.fav-list { max-height:240px; overflow-y:auto; }
.fav-item { display:flex; align-items:center; gap:8px; padding:10px 12px; background:var(--bg); border-radius:8px; margin-bottom:6px; cursor:pointer; transition:background .15s; }
.fav-item:active { background:#e0e0e5; }
.fav-item .fav-info { flex:1; min-width:0; }
.fav-item .fav-name { font-size:14px; font-weight:500; color:#333; white-space:nowrap; overflow:hidden; text-overflow:ellipsis; }
.fav-item .fav-coords { font-size:11px; color:var(--gray); font-family:"SF Mono",monospace; margin-top:2px; }
.fav-item .fav-active { font-size:10px; color:var(--green); font-weight:600; }
.fav-item .fav-del { flex:none; width:28px; height:28px; border:none; border-radius:50%; background:transparent; color:var(--red); font-size:16px; cursor:pointer; display:flex; align-items:center; justify-content:center; transition:background .15s; }
.fav-item .fav-del:hover { background:rgba(255,59,48,.1); }
.fav-empty { text-align:center; color:var(--gray); font-size:13px; padding:16px 0; }
.fav-header { display:flex; justify-content:space-between; align-items:center; margin-bottom:10px; }
.fav-header h3 { margin-bottom:0; }
.modal-overlay { position:fixed; top:0; left:0; right:0; bottom:0; background:rgba(0,0,0,.4); z-index:10000; display:none; align-items:center; justify-content:center; padding:20px; }
.modal-overlay.show { display:flex; }
.modal { background:#fff; border-radius:16px; padding:20px; width:100%; max-width:340px; }
.modal h3 { font-size:17px; font-weight:600; margin-bottom:16px; text-align:center; }
.modal input { width:100%; padding:12px; border:1px solid #d1d1d6; border-radius:10px; font-size:15px; outline:none; margin-bottom:12px; }
.modal input:focus { border-color:var(--blue); }
.modal .modal-btns { display:flex; gap:8px; }
.modal .modal-btns .btn { padding:12px; }
.layer-switch { position:absolute; top:10px; right:10px; z-index:1000; display:flex; gap:4px; background:rgba(255,255,255,.92); border-radius:8px; padding:4px; box-shadow:0 2px 8px rgba(0,0,0,.15); }
.layer-btn { border:none; background:transparent; padding:6px 10px; border-radius:6px; font-size:12px; font-weight:500; color:#333; cursor:pointer; transition:all .15s; white-space:nowrap; }
.layer-btn.active { background:var(--blue); color:#fff; }
.layer-btn:active { transform:scale(.95); }
@media(max-width:480px) { #map { height:44vh; } .panel { padding:12px; } .layer-btn { padding:5px 7px; font-size:11px; } }
</style>
</head>
<body>
<div style="position:relative">
<div id="map"></div>
<div class="layer-switch">
  <button class="layer-btn active" data-layer="satellite" onclick="switchLayer('satellite')">卫星</button>
  <button class="layer-btn" data-layer="wgs84" onclick="switchLayer('wgs84')">WGS84</button>
  <button class="layer-btn" data-layer="amap" onclick="switchLayer('amap')">高德</button>
  <button class="layer-btn" data-layer="voyager" onclick="switchLayer('voyager')">彩色</button>
  <button class="layer-btn" data-layer="standard" onclick="switchLayer('standard')">标准</button>
  <button class="layer-btn" data-layer="dark" onclick="switchLayer('dark')">暗色</button>
</div>
</div>
<div class="panel">
  <div class="error-banner" id="errorBanner">
    <b>定位改写未生效</b>
    请检查以下配置：<br>
    1. 路由器 wlocop 服务已启动（LuCI 查看运行状态）<br>
    2. 本页从路由器 admin 端口打开，或手机已走路由器 DNS 劫持 / 代理<br>
    3. 系统尚未修复 CVE-2026-114015（27.3.1 / 18.7.13 / 17.7.12 起不可用）<br>
    4. 已在下方保存目标坐标并刷新定位
  </div>
  <div class="card">
    <h3>选择目标位置</h3>
    <div class="coords" id="coords">点击地图或使用下方工具选择位置</div>
    <div class="input-row" style="align-items:center;margin-bottom:8px">
      <label style="font-size:12px;color:var(--gray);flex:1">
        输入坐标系
        <select id="datumSel" onchange="onDatumChange()" style="width:100%;padding:8px;border:1px solid #d1d1d6;border-radius:8px;font-size:14px;margin-top:4px">
          <option value="auto">自动（跟随地图图层）</option>
          <option value="wgs84">WGS-84（GPS 原始）</option>
          <option value="gcj02">GCJ-02（高德/腾讯）</option>
        </select>
      </label>
      <div id="datumHint" style="flex:1;font-size:11px;color:var(--gray);line-height:1.4"></div>
    </div>
    <div class="input-row" style="margin-bottom:8px;align-items:flex-end">
      <label style="font-size:12px;color:var(--gray);flex:1">
        水平精度(m)
        <input type="number" id="accInput" value="4" min="0" step="1" style="width:100%;margin-top:4px">
      </label>
      <label style="font-size:12px;color:var(--gray);flex:1">
        扰动半径(m，0=关闭)
        <input type="number" id="radiusInput" value="0" min="0" step="1" style="width:100%;margin-top:4px">
      </label>
    </div>
    <div class="input-row" style="margin-bottom:8px;align-items:flex-end">
      <label style="font-size:12px;color:var(--gray);flex:1">
        海拔(m，可为负)
        <input type="number" id="altAlt" value="480" step="0.1" style="width:100%;margin-top:4px">
      </label>
      <button class="btn btn-sm btn-secondary" style="flex:none" onclick="queryAltitude()">查询真实海拔</button>
    </div>
    <div class="row">
      <button class="btn btn-primary" id="saveBtn" onclick="save()">储存到设备</button>
      <button class="btn btn-secondary" onclick="addFav()">收藏位置</button>
      <button class="btn btn-secondary" onclick="locateMe()">当前位置</button>
    </div>
  </div>
  <div class="card">
    <h3>GPX 轨迹模拟</h3>
    <div style="font-size:11px;color:var(--gray);margin-bottom:8px">导入 GPX 后按速度在轨迹上移动；iOS 每次查询都会取当前时刻的位置</div>
    <div class="input-row" style="margin-bottom:8px">
      <input type="file" id="gpxFile" accept=".gpx,application/gpx+xml,text/xml" style="flex:1;font-size:12px">
      <button class="btn btn-sm btn-secondary" style="flex:none" onclick="importGPX()">导入</button>
    </div>
    <div class="input-row" style="margin-bottom:8px">
      <label style="font-size:12px;color:var(--gray);flex:1">速度 (m/s)
        <input type="number" id="gpxSpeed" value="10" min="0.1" step="0.5" style="width:100%;margin-top:4px">
      </label>
      <label style="font-size:12px;color:var(--gray);flex:1">推进方式
        <select id="gpxTimeMode" style="width:100%;padding:8px;margin-top:4px;border:1px solid #d1d1d6;border-radius:8px;font-size:14px">
          <option value="speed">按速度</option>
          <option value="time">按 GPX 时间</option>
        </select>
      </label>
      <label style="font-size:12px;color:var(--gray);flex:1">循环模式
        <select id="gpxMode" style="width:100%;padding:8px;margin-top:4px;border:1px solid #d1d1d6;border-radius:8px;font-size:14px">
          <option value="loop">循环</option>
          <option value="pingpong">往返</option>
          <option value="once">单次</option>
        </select>
      </label>
    </div>
    <div class="row" style="gap:6px">
      <button class="btn btn-sm btn-primary" onclick="routeControl('play')">播放</button>
      <button class="btn btn-sm btn-secondary" onclick="routeControl('pause')">暂停</button>
      <button class="btn btn-sm btn-secondary" onclick="routeControl('resume')">继续</button>
      <button class="btn btn-sm btn-secondary" onclick="routeControl('stop')">停止</button>
      <button class="btn btn-sm btn-danger" onclick="routeControl('clear')">清空</button>
    </div>
    <div id="gpxStatus" style="font-size:12px;color:var(--gray);margin-top:10px">未导入轨迹</div>
    <div style="background:#e5e5ea;border-radius:4px;height:6px;margin-top:6px;overflow:hidden">
      <div id="gpxProgress" style="height:100%;width:0%;background:#0a84ff;transition:width .3s"></div>
    </div>
  </div>
  <div class="card">
    <div class="fav-header">
      <h3>收藏的位置</h3>
      <button class="btn btn-sm btn-secondary" onclick="clearAllFav()" id="clearAllBtn" style="display:none">清空全部</button>
    </div>
    <div id="favList" class="fav-list"></div>
  </div>
  <div class="card">
    <h3>当前生效坐标</h3>
    <div class="active-loc" id="activeLoc">
      <div class="label">设备持久化数据 (wloc_settings)</div>
      <div class="value" id="activeValue">查询中...</div>
    </div>
    <div class="row">
      <button class="btn btn-sm btn-secondary" onclick="queryActive()">刷新</button>
      <button class="btn btn-sm btn-danger" onclick="clearActive()">清除数据</button>
    </div>
  </div>
  <div class="card">
    <h3>粘贴地图链接</h3>
    <div class="input-row">
      <input id="urlInput" placeholder="Apple/Google/高德地图链接 或 经纬度" />
      <button class="btn btn-secondary" style="flex:none;min-width:56px" onclick="parseUrl()">解析</button>
    </div>
    <div style="font-size:11px;color:var(--gray);margin-top:6px">支持 Apple Maps · Google Maps · 高德 · 百度 · 坐标文本</div>
  </div>
  <div class="card">
    <h3>搜索地点</h3>
    <div class="input-row">
      <input id="searchInput" placeholder="输入地名（如: 上海外滩）" />
      <button class="btn btn-secondary" style="flex:none;min-width:56px" onclick="searchPlace()">搜索</button>
    </div>
  </div>
  <div class="status" id="status">选好位置后点击「储存到设备」写入代理工具</div>
</div>
<div class="toast" id="toast"></div>
<div class="modal-overlay" id="favModal">
  <div class="modal">
    <h3>收藏此位置</h3>
    <input id="favNameInput" placeholder="输入备注名称（如: 公司、家）" maxlength="30" />
    <div style="font-size:12px;color:var(--gray);margin-bottom:12px;text-align:center" id="favModalCoords"></div>
    <div class="modal-btns">
      <button class="btn btn-secondary" onclick="closeFavModal()">取消</button>
      <button class="btn btn-primary" onclick="confirmFav()">保存</button>
    </div>
  </div>
</div>
<script>
// 轻量 i18n：静态文本映射到英文，动态 toast 通过包装函数翻译。
// 切换语言会 reload 页面，避免反复替换文本节点后无法还原。
const I18N_EN = {
  'WLOC 虚拟定位': 'WLOC Virtual Location',
  '请检查以下配置：': 'Check the following:',
  '1. 已安装并启用 WLOC 定位模块': '1. WLOC module installed and enabled',
  '2. MITM 已开启且信任证书': '2. MITM enabled and certificate trusted',
  '3. MITM 主机名包含 gs-loc.apple.com': '3. MITM host includes gs-loc.apple.com',
  '4. 当前网络已走代理': '4. Current network goes through the proxy',
  '1. 路由器 wlocop 服务已启动（LuCI 查看运行状态）': '1. Router wlocop service is running (check LuCI status)',
  '2. 本页从路由器 admin 端口打开，或手机已走路由器 DNS 劫持 / 代理': '2. This page is opened from the router admin port, or the phone uses router DNS hijack / proxy',
  '3. 系统尚未修复 CVE-2026-114015（27.3.1 / 18.7.13 / 17.7.12 起不可用）': '3. The OS is not patched for CVE-2026-114015 (unusable from 27.3.1 / 18.7.13 / 17.7.12)',
  '4. 已在下方保存目标坐标并刷新定位': '4. Target coordinates saved below and location refreshed',
  '定位改写未生效': 'Location rewrite inactive',
  '水平精度(m)': 'Horizontal accuracy (m)',
  '扰动半径(m，0=关闭)': 'Jitter radius (m, 0=off)',
  '选择目标位置': 'Pick a location',
  '点击地图或使用下方工具选择位置': 'Click the map or use the tools below',
  '输入坐标系': 'Input datum',
  '自动（跟随地图图层）': 'Auto (follows map layer)',
  'WGS-84（GPS 原始）': 'WGS-84 (raw GPS)',
  'GCJ-02（高德/腾讯）': 'GCJ-02 (Amap/Tencent)',
  '海拔(m，可为负)': 'Altitude (m, may be negative)',
  '查询真实海拔': 'Query real elevation',
  '储存到设备': 'Save to device',
  '收藏位置': 'Favorite',
  '当前位置': 'My location',
  'GPX 轨迹模拟': 'GPX Route Simulation',
  '导入 GPX 后按速度在轨迹上移动；iOS 每次查询都会取当前时刻的位置': 'After import, the position moves along the route at the chosen speed; every iOS query picks up the current position',
  '导入': 'Import',
  '速度 (m/s)': 'Speed (m/s)', '推进方式': 'Advance mode',
  '按速度': 'By speed', '按 GPX 时间': 'By GPX time',
  '循环模式': 'Loop mode',
  '循环': 'Loop', '往返': 'Ping-pong', '单次': 'Once',
  '播放': 'Play', '暂停': 'Pause', '继续': 'Resume', '停止': 'Stop', '清空': 'Clear',
  '未导入轨迹': 'No route imported',
  '收藏的位置': 'Favorites',
  '暂无收藏，选好位置后点击「收藏位置」': 'No favorites yet — pick a location and tap Favorite',
  '清空全部': 'Clear all',
  '当前生效坐标': 'Current effective coordinates',
  '设备持久化数据 (wloc_settings)': 'Device persisted data (wloc_settings)',
  '查询中...': 'Loading...', '刷新': 'Refresh', '清除数据': 'Clear data',
  '粘贴地图链接': 'Paste map link', '解析': 'Parse',
  '支持 Apple Maps · Google Maps · 高德 · 百度 · 坐标文本': 'Supports Apple Maps · Google Maps · Amap · Baidu · coordinate text',
  '卫星': 'Satellite', '标准': 'Standard', '彩色': 'Voyager', '暗色': 'Dark', '高德': 'Amap',
  '搜索': 'Search', '搜索地点': 'Search places', '收藏此位置': 'Favorite this location',
  '保存': 'Save', '取消': 'Cancel', '请输入备注名称': 'Enter a name',
  '模块未生效': 'Module inactive', '\\✓ 当前生效': '✓ Active',
  '选好位置后点击「储存到设备」写入代理工具': 'Pick a location then tap Save to device',
  '请先在地图上选择一个位置': 'Pick a location on the map first',
  '已填入真实海拔 ': 'Filled real elevation ',
  '海拔查询失败: ': 'Elevation query failed: ',
  '海拔查询失败，请检查网络': 'Elevation query failed, check network',
  '请先选择 GPX 文件': 'Select a GPX file first',
  '导入失败: ': 'Import failed: ', '操作失败: ': 'Operation failed: ', '轨迹已': 'Route ',
  '已导入 ': 'Imported ',
  '\\✓ 坐标已写入设备，下次定位生效': '✓ Coordinates saved, effective at next query',
  '\\✗ 储存失败 - 请检查模块配置': '✗ Save failed - check module config',
  '定位失败: ': 'Location failed: ', '浏览器不支持定位': 'Geolocation not supported',
  '获取位置中...': 'Locating...', '已获取当前位置': 'Got current location',
  '请粘贴地图链接或坐标': 'Paste a map link or coordinates',
  '无法解析坐标，请检查链接格式': 'Cannot parse coordinates, check link format',
  '已解析: ': 'Parsed: ', '搜索中...': 'Searching...', '搜索失败': 'Search failed',
  '未找到: ': 'Not found: ', '请输入地名': 'Enter a place name',
  '已收藏: ': 'Favorited: ', '已删除: ': 'Deleted: ', '已清空所有收藏': 'All favorites cleared',
  '已清除设备坐标': 'Device coordinates cleared',
  '清除失败 - 请检查模块配置': 'Clear failed - check module config', '清除失败: ': 'Clear failed: '
};
let UI_LANG = 'zh';
try {
  UI_LANG = localStorage.getItem('wlocop_ui_lang') || ((navigator.language || '').toLowerCase().startsWith('zh') ? 'zh' : 'en');
} catch (e) {}
function t(s) { return UI_LANG === 'en' && I18N_EN[s] ? I18N_EN[s] : s; }
function applyI18n() {
  if (UI_LANG !== 'en') return;
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  let n;
  while ((n = walker.nextNode())) {
    const p = n.parentElement;
    if (p && (p.tagName === 'SCRIPT' || p.tagName === 'STYLE')) continue;
    const raw = n.nodeValue;
    if (!raw) continue;
    const key = raw.trim();
    if (I18N_EN[key]) n.nodeValue = raw.replace(key, I18N_EN[key]);
  }
  document.querySelectorAll('[placeholder]').forEach(el => {
    const key = el.getAttribute('placeholder');
    if (I18N_EN[key]) el.setAttribute('placeholder', I18N_EN[key]);
  });
  const _toast = toast;
  toast = function (msg, ms) { return _toast(t(msg), ms); };
}
function initUiLang() {
  const bar = document.createElement('div');
  bar.style.cssText = 'text-align:right;padding:6px 12px;font-size:12px';
  const sel = document.createElement('select');
  sel.style.cssText = 'padding:4px;border:1px solid #d1d1d6;border-radius:6px';
  sel.innerHTML = '<option value="zh">中文</option><option value="en">English</option>';
  sel.value = UI_LANG;
  sel.onchange = function () {
    try { localStorage.setItem('wlocop_ui_lang', sel.value); } catch (e) {}
    location.reload();
  };
  bar.appendChild(sel);
  document.body.insertBefore(bar, document.body.firstChild);
  applyI18n();
}

const SAVE_API = '/wloc-settings/save';
const FAV_KEY = 'wloc_favorites';
let lat = 22.544577, lon = 113.94114;
let selected = false;
let activeLon = null, activeLat = null;

const map = L.map('map').setView([lat, lon], 13);
const tiles = {
  satellite: L.tileLayer('https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}', {maxZoom:19, attribution:'ArcGIS'}),
  wgs84: L.tileLayer('https://server.arcgisonline.com/ArcGIS/rest/services/World_Street_Map/MapServer/tile/{z}/{y}/{x}', {maxZoom:19, attribution:'ArcGIS WGS84'}),
  standard: L.tileLayer('https://{s}.tile.openstreetmap.org/{z}/{x}/{y}.png', {maxZoom:19, attribution:'\© OSM'}),
  dark: L.tileLayer('https://{s}.basemaps.cartocdn.com/dark_all/{z}/{x}/{y}{r}.png', {maxZoom:19, attribution:'\© Carto'}),
  amap: L.tileLayer('https://webst0{s}.is.autonavi.com/appmaptile?style=6&x={x}&y={y}&z={z}', {maxZoom:18, subdomains:'1234', attribution:'\© 高德'}),
  voyager: L.tileLayer('https://{s}.basemaps.cartocdn.com/rastertiles/voyager/{z}/{x}/{y}{r}.png', {maxZoom:19, attribution:'\© Carto'})
};
let currentLayer = tiles.satellite;
currentLayer.addTo(map);
function switchLayer(name) {
  map.removeLayer(currentLayer);
  currentLayer = tiles[name];
  currentLayer.addTo(map);
  document.querySelectorAll('.layer-btn').forEach(b => b.classList.toggle('active', b.dataset.layer === name));
  onDatumChange();
}
let marker = L.marker([lat, lon], {draggable:true}).addTo(map);

marker.on('dragend', e => { const p=e.target.getLatLng(); setPos(p.lat, p.lng); });
map.on('click', e => { setPos(e.latlng.lat, e.latlng.lng); });

function setPos(newLat, newLon) {
  lat = newLat; lon = newLon; selected = true;
  marker.setLatLng([lat, lon]);
  document.getElementById('coords').textContent = '经度 ' + lon.toFixed(6) + '  纬度 ' + lat.toFixed(6);
}

// 高德底图是 GCJ-02，其余图层是 WGS-84。auto 模式跟随当前图层，
// 服务端据此在写入 WLOC 前统一转成 WGS-84。
function currentDatum() {
  const v = document.getElementById('datumSel').value;
  if (v !== 'auto') return v;
  return currentLayer === tiles.amap ? 'gcj02' : 'wgs84';
}
function onDatumChange() {
  const hint = document.getElementById('datumHint');
  if (!hint) return;
  hint.textContent = currentDatum() === 'gcj02'
    ? '当前按 GCJ-02 解释（高德底图），保存时自动转为 WGS-84'
    : '当前按 WGS-84 解释，坐标直接写入';
}

const ELEVATION_API = SAVE_API.replace('/save', '/elevation');
const GPX_API = SAVE_API.replace('/save', '/gpx');

async function importGPX() {
  const input = document.getElementById('gpxFile');
  if (!input.files || !input.files[0]) { toast('请先选择 GPX 文件'); return; }
  const speed = document.getElementById('gpxSpeed').value || '10';
  const mode = document.getElementById('gpxMode').value;
  try {
    const text = await input.files[0].text();
    const useTime = document.getElementById('gpxTimeMode').value === 'time' ? '1' : '0';
    const r = await fetch(GPX_API + '/import?speed=' + encodeURIComponent(speed) + '&mode=' + mode + '&use_time=' + useTime, {
      method:'POST', mode:'cors', headers:{'Content-Type':'application/gpx+xml'}, body:text
    });
    const d = await r.json();
    if (!d.success) { toast('导入失败: ' + (d.error || '未知错误'), 3000); return; }
    toast('已导入 ' + d.name + '（' + d.points + ' 点 / ' + Math.round(d.distance_m) + ' m）');
    await refreshRouteStatus();
    await routeControl('play');
  } catch (e) { toast('导入失败: ' + e.message, 3000); }
}

async function routeControl(action) {
  try {
    const r = await fetch(GPX_API + '/control?action=' + encodeURIComponent(action), { method:'POST', mode:'cors' });
    const d = await r.json();
    if (!d.success) { toast('操作失败: ' + (d.error || '未知错误')); return; }
    const labels = {play:'播放', pause:'暂停', resume:'继续', stop:'停止', clear:'清空'};
    toast('轨迹已' + (labels[action] || action));
    await refreshRouteStatus();
  } catch (e) { toast('操作失败: ' + e.message); }
}

async function refreshRouteStatus() {
  try {
    const r = await fetch(GPX_API + '/status', { method:'GET', mode:'cors', cache:'no-store' });
    const d = await r.json();
    const box = document.getElementById('gpxStatus');
    const bar = document.getElementById('gpxProgress');
    if (!box || !bar) return;
    if (!d.points) { box.textContent = '未导入轨迹'; bar.style.width = '0%'; return; }
    const pct = Math.round((d.progress || 0) * 100);
    bar.style.width = pct + '%';
    const state = d.active ? (d.paused ? '已暂停' : (d.finished ? '已完成' : '播放中'))
                           : (d.points ? '已停止' : '未导入');
    box.textContent = state + ' · ' + d.name + ' · ' + d.points + ' 点 · '
      + Math.round(d.distance_m) + ' m · ' + (d.speed_mps || 0).toFixed(1) + ' m/s · ' + pct + '%';
  } catch (e) { /* 轮询静默失败, 避免刷屏 */ }
}
async function queryAltitude() {
  if (!selected) { toast('请先在地图上选择一个位置'); return; }
  try {
    const r = await fetch(ELEVATION_API + '?lat=' + lat + '&lon=' + lon + '&datum=' + currentDatum(), {
      method: 'GET', mode: 'cors', cache: 'no-store'
    });
    const d = await r.json();
    if (d.success) {
      document.getElementById('altAlt').value = d.altitude;
      toast('已填入真实海拔 ' + d.altitude + ' m（来源 ' + d.source + '）');
    } else {
      toast('海拔查询失败: ' + (d.error || '未知错误'), 3000);
    }
  } catch(e) {
    toast('海拔查询失败，请检查网络', 3000);
  }
}

function moveTo(newLat, newLon, zoom) {
  setPos(newLat, newLon);
  map.setView([lat, lon], zoom || 15);
}

function toast(msg, ms) {
  const t = document.getElementById('toast');
  t.textContent = msg; t.classList.add('show');
  setTimeout(() => t.classList.remove('show'), ms || 2500);
}

function showError(show) {
  document.getElementById('errorBanner').style.display = show ? 'block' : 'none';
}

/* ---- Favorites (localStorage) ---- */
function getFavs() {
  try { return JSON.parse(localStorage.getItem(FAV_KEY)) || []; } catch(e) { return []; }
}
function saveFavs(favs) {
  localStorage.setItem(FAV_KEY, JSON.stringify(favs));
}

function renderFavs() {
  const favs = getFavs();
  const el = document.getElementById('favList');
  const clearBtn = document.getElementById('clearAllBtn');
  clearBtn.style.display = favs.length ? '' : 'none';
  if (!favs.length) {
    el.innerHTML = '<div class="fav-empty">暂无收藏，选好位置后点击「收藏位置」</div>';
    return;
  }
  el.innerHTML = favs.map((f, i) => {
    const isActive = activeLon !== null && Math.abs(f.lon - activeLon) < 0.000001 && Math.abs(f.lat - activeLat) < 0.000001;
    return '<div class="fav-item" onclick="loadFav(' + i + ')">' +
      '<div class="fav-info">' +
        '<div class="fav-name">' + escHtml(f.name) + '<\/div>' +
        '<div class="fav-coords">' + f.lon.toFixed(6) + ', ' + f.lat.toFixed(6) + '<\/div>' +
        (isActive ? '<div class="fav-active">\✓ 当前生效<\/div>' : '') +
      '<\/div>' +
      '<button class="fav-del" onclick="event.stopPropagation();delFav(' + i + ')" title="删除">\×<\/button>' +
    '<\/div>';
  }).join('');
}

function escHtml(s) {
  return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');
}

function addFav() {
  if (!selected) { toast('请先在地图上选择一个位置'); return; }
  document.getElementById('favModalCoords').textContent = lon.toFixed(6) + ', ' + lat.toFixed(6);
  document.getElementById('favNameInput').value = '';
  document.getElementById('favModal').classList.add('show');
  setTimeout(() => document.getElementById('favNameInput').focus(), 100);
}

function closeFavModal() {
  document.getElementById('favModal').classList.remove('show');
}

function confirmFav() {
  const name = document.getElementById('favNameInput').value.trim();
  if (!name) { toast('请输入备注名称'); return; }
  const favs = getFavs();
  favs.push({ name, lon, lat, datum: currentDatum(), time: new Date().toISOString() });
  saveFavs(favs);
  closeFavModal();
  renderFavs();
  toast('已收藏: ' + name);
}

function loadFav(i) {
  const favs = getFavs();
  if (!favs[i]) return;
  if (favs[i].datum) {
    document.getElementById('datumSel').value = favs[i].datum;
    onDatumChange();
  }
  moveTo(favs[i].lat, favs[i].lon, 15);
  toast(favs[i].name + ' (' + favs[i].lon.toFixed(4) + ', ' + favs[i].lat.toFixed(4) + ')');
}

function delFav(i) {
  const favs = getFavs();
  if (!favs[i]) return;
  const name = favs[i].name;
  favs.splice(i, 1);
  saveFavs(favs);
  renderFavs();
  toast('已删除: ' + name);
}

function clearAllFav() {
  if (!confirm('确定清空所有收藏？')) return;
  saveFavs([]);
  renderFavs();
  toast('已清空所有收藏');
}

/* ---- Active location query ---- */
function queryActive() {
  const el = document.getElementById('activeValue');
  el.textContent = '查询中...';
  fetch(SAVE_API + '?action=query', { method:'GET', mode:'cors', cache:'no-store' })
    .then(r => r.json())
    .then(d => {
      if (d.success && d.longitude && d.latitude) {
        activeLon = parseFloat(d.longitude);
        activeLat = parseFloat(d.latitude);
        el.textContent = '经度 ' + activeLon.toFixed(6) + '  纬度 ' + activeLat.toFixed(6) + (d.accuracy ? '  精度 ' + d.accuracy + 'm' : '') + (d.randomRadius > 0 ? '  扰动 ' + d.randomRadius + 'm' : '');
        const ri = document.getElementById('radiusInput'); if (ri) ri.value = Number(d.randomRadius) || 0;
        const ai = document.getElementById('accInput'); if (ai && d.accuracy) ai.value = d.accuracy;
        renderFavs();
      } else {
        activeLon = null; activeLat = null;
        el.textContent = '无已保存的坐标';
        renderFavs();
      }
    })
    .catch(() => {
      el.textContent = '查询失败 (需要代理模块支持)';
    });
}

function clearActive() {
  if (!confirm('确定清除设备上已保存的坐标？清除后将使用模块默认参数或停止修改定位。')) return;
  fetch(SAVE_API + '?action=clear', { method:'GET', mode:'cors', cache:'no-store' })
    .then(r => r.json())
    .then(d => {
      if (d.success) {
        activeLon = null; activeLat = null;
        document.getElementById('activeValue').textContent = '已清除';
        renderFavs();
        toast('已清除设备坐标');
      } else { toast('清除失败: ' + (d.error || ''), 3000); }
    })
    .catch(() => { toast('清除失败 - 请检查模块配置', 3000); });
}

/* ---- Save to device ---- */
async function save() {
  if (!selected) { toast('请先在地图上选择一个位置'); return; }
  const btn = document.getElementById('saveBtn');
  btn.textContent = '储存中...'; btn.disabled = true;
  showError(false);
  try {
    const alt = document.getElementById('altAlt').value;
    const acc = (document.getElementById('accInput') || {}).value || '4';
    const radius = (document.getElementById('radiusInput') || {}).value || '0';
    const r = await fetch(SAVE_API + '?lon=' + lon + '&lat=' + lat + '&acc=' + encodeURIComponent(acc) + '&altitude=' + encodeURIComponent(alt) + '&randomRadius=' + encodeURIComponent(radius) + '&datum=' + currentDatum(), {
      method: 'GET', mode: 'cors', cache: 'no-store'
    });
    const d = await r.json();
    if (d.success) {
      activeLon = lon; activeLat = lat;
      btn.textContent = '\✓ 已储存'; btn.className = 'btn btn-primary success';
      document.getElementById('status').textContent = '\✓ 已写入: ' + lon.toFixed(6) + ', ' + lat.toFixed(6) + ' \· ' + new Date().toLocaleTimeString('zh-CN');
      document.getElementById('activeValue').textContent = '经度 ' + lon.toFixed(6) + '  纬度 ' + lat.toFixed(6) + '  精度 ' + acc + 'm' + (Number(radius) > 0 ? '  扰动 ' + radius + 'm' : '');
      renderFavs();
      toast('\✓ 坐标已写入设备，下次定位生效');
      setTimeout(() => { btn.textContent='储存到设备'; btn.className='btn btn-primary'; btn.disabled=false; }, 2500);
    } else {
      throw new Error(d.error || '写入失败');
    }
  } catch(e) {
    btn.textContent = '储存到设备'; btn.className = 'btn btn-primary'; btn.disabled = false;
    showError(true);
    toast('\✗ 储存失败 - 请检查模块配置', 4000);
  }
}

function locateMe() {
  if (!navigator.geolocation) return toast('浏览器不支持定位');
  toast('获取位置中...');
  navigator.geolocation.getCurrentPosition(
    pos => { moveTo(pos.coords.latitude, pos.coords.longitude, 16); toast('已获取当前位置'); },
    err => toast('定位失败: ' + err.message, 3000),
    { enableHighAccuracy:true, timeout:10000 }
  );
}

function parseMapUrl(text) {
  let m;
  m = text.match(/ll=([0-9.-]+),([0-9.-]+)/);
  if (m) return { lat: parseFloat(m[1]), lon: parseFloat(m[2]) };
  m = text.match(/@([0-9.-]+),([0-9.-]+)/);
  if (m) return { lat: parseFloat(m[1]), lon: parseFloat(m[2]) };
  m = text.match(/lnglat=([0-9.-]+),([0-9.-]+)/);
  if (m) return { lat: parseFloat(m[2]), lon: parseFloat(m[1]) };
  m = text.match(/(?:location|center)=([0-9.-]+),([0-9.-]+)/);
  if (m) return { lat: parseFloat(m[2]), lon: parseFloat(m[1]) };
  m = text.match(/([0-9]+\\.[0-9]+)[,\\s]+([0-9]+\\.[0-9]+)/);
  if (m) {
    const a = parseFloat(m[1]), b = parseFloat(m[2]);
    if (a < 90 && b > 90) return { lat: a, lon: b };
    if (b < 90 && a > 90) return { lat: b, lon: a };
    return { lat: a, lon: b };
  }
  return null;
}

function parseUrl() {
  const input = document.getElementById('urlInput').value.trim();
  if (!input) return toast('请粘贴地图链接或坐标');
  const result = parseMapUrl(input);
  if (!result) { toast('无法解析坐标，请检查链接格式', 3000); return; }
  moveTo(result.lat, result.lon, 15);
  toast('已解析: ' + result.lon.toFixed(4) + ', ' + result.lat.toFixed(4));
}

async function searchPlace() {
  const q = document.getElementById('searchInput').value.trim();
  if (!q) return toast('请输入地名');
  toast('搜索中...');
  try {
    const r = await fetch('https://nominatim.openstreetmap.org/search?format=json&limit=1&q='+encodeURIComponent(q));
    const results = await r.json();
    if (!results.length) { toast('未找到: ' + q, 3000); return; }
    const p = results[0];
    moveTo(parseFloat(p.lat), parseFloat(p.lon), 15);
    toast(p.display_name.slice(0, 40));
  } catch(e) { toast('搜索失败', 3000); }
}

document.addEventListener('paste', e => {
  const text = (e.clipboardData||window.clipboardData).getData('text');
  if (text && (text.includes('map') || text.includes('loc') || text.includes('lnglat') || /[0-9]+\\.[0-9]+/.test(text))) {
    document.getElementById('urlInput').value = text;
    setTimeout(parseUrl, 200);
  }
});
document.getElementById('searchInput').addEventListener('keydown', e => { if(e.key==='Enter') searchPlace(); });
document.getElementById('urlInput').addEventListener('keydown', e => { if(e.key==='Enter') parseUrl(); });
document.getElementById('favNameInput').addEventListener('keydown', e => { if(e.key==='Enter') confirmFav(); });

onDatumChange();
renderFavs();
queryActive();
refreshRouteStatus();
setInterval(refreshRouteStatus, 1000);
initUiLang();
</script>
</body>
</html>`
