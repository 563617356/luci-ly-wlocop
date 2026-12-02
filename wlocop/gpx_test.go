package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const gpxFixture = `<?xml version="1.0"?>
<gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1">
  <metadata><name>元数据名称</name></metadata>
  <wpt lat="30.0" lon="120.0"><ele>9</ele></wpt>
  <wpt lat="30.1" lon="120.1"><ele>9</ele></wpt>
  <rte><name>路线名称</name>
    <rtept lat="31.0" lon="121.0"><ele>9</ele></rtept>
    <rtept lat="31.1" lon="121.1"><ele>9</ele></rtept>
    <rtept lat="31.2" lon="121.2"><ele>9</ele></rtept>
  </rte>
  <trk><name>轨迹名称</name><trkseg>
    <trkpt lat="39.9000" lon="116.4000"><ele>50</ele><time>2026-01-01T00:00:00Z</time></trkpt>
    <trkpt lat="39.9050" lon="116.4000"><ele>55</ele><time>2026-01-01T00:00:30Z</time></trkpt>
    <trkpt lat="39.9100" lon="116.4000"><ele>60</ele><time>2026-01-01T00:01:00Z</time></trkpt>
  </trkseg></trk>
</gpx>`

func near(t *testing.T, got, want, tol float64, label string) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s: got %.6f want %.6f (tol %.6f)", label, got, want, tol)
	}
}

func TestParseGPXPriorityAndFields(t *testing.T) {
	rd, err := parseGPX([]byte(gpxFixture), 480)
	if err != nil {
		t.Fatal(err)
	}
	if rd.Name != "轨迹名称" {
		t.Errorf("name = %q, want 轨迹名称", rd.Name)
	}
	if len(rd.Points) != 3 {
		t.Fatalf("points = %d, want 3 (trkpt 优先)", len(rd.Points))
	}
	near(t, rd.Points[0].Lat, 39.9000, 1e-9, "first lat")
	near(t, rd.Points[0].Ele, 50, 1e-9, "first ele")
	if !rd.HasGPXTime {
		t.Error("HasGPXTime = false, want true")
	}
	near(t, rd.DurationS, 60, 1e-9, "duration")
	// 纬度 0.01° ≈ 1112m，容差放宽到 5m
	if rd.DistanceM < 1100 || rd.DistanceM > 1120 {
		t.Errorf("distance = %.1f, want ~1112", rd.DistanceM)
	}
}

func TestParseGPXFallbackAndBadPoints(t *testing.T) {
	// 无 trkpt 时回退 rtept；坏坐标被跳过
	xmlData := `<gpx><rte><name>R</name>
		<rtept lat="10" lon="20"><ele>5</ele></rtept>
		<rtept lat="abc" lon="20"/>
		<rtept lat="200" lon="20"/>
		<rtept lat="11" lon="21"/>
	</rte></gpx>`
	rd, err := parseGPX([]byte(xmlData), 480)
	if err != nil {
		t.Fatal(err)
	}
	if rd.Name != "R" || len(rd.Points) != 2 {
		t.Fatalf("name=%q points=%d, want R/2", rd.Name, len(rd.Points))
	}
	near(t, rd.Points[0].Ele, 5, 1e-9, "ele")
	near(t, rd.Points[1].Lat, 11, 1e-9, "fallback lat")
	if rd.HasGPXTime {
		t.Error("HasGPXTime should be false without <time>")
	}
}

func TestParseGPXErrors(t *testing.T) {
	if _, err := parseGPX(nil, 480); err != errEmptyGPX {
		t.Errorf("nil data err = %v", err)
	}
	if _, err := parseGPX([]byte("<gpx><trk/></gpx>"), 480); err != errEmptyGPX {
		t.Errorf("no coords err = %v", err)
	}
	if _, err := parseGPX([]byte("not xml"), 480); err == nil {
		t.Error("invalid xml should fail")
	}
}

func TestSampleRoute(t *testing.T) {
	pts := []RoutePoint{
		{Lat: 39.9, Lon: 116.4, Ele: 50},
		{Lat: 39.905, Lon: 116.4, Ele: 55},
		{Lat: 39.91, Lon: 116.4, Ele: 60},
	}
	near(t, sampleRoute(pts, 0).Lat, 39.9, 1e-9, "t=0")
	near(t, sampleRoute(pts, 1).Lat, 39.91, 1e-9, "t=1")
	mid := sampleRoute(pts, 0.5)
	near(t, mid.Lat, 39.905, 1e-9, "t=0.5 lat")
	near(t, mid.Ele, 55, 1e-9, "t=0.5 ele")
	near(t, sampleRoute(pts, -1).Lat, 39.9, 1e-9, "t clamp low")
	near(t, sampleRoute(pts, 9).Lat, 39.91, 1e-9, "t clamp high")
	if sampleRoute(nil, 0.5) != (RoutePoint{}) {
		t.Error("nil points should return zero point")
	}
	near(t, sampleRoute(pts[:1], 0.8).Lat, 39.9, 1e-9, "single point")
}

func TestApplyMode(t *testing.T) {
	tests := []struct {
		mode     string
		t        float64
		want     float64
		finished bool
	}{
		{"once", 0.3, 0.3, false},
		{"once", 1.2, 1.0, true},
		{"loop", 1.2, 0.2, false},
		{"loop", 2.75, 0.75, false},
		{"pingpong", 1.2, 0.8, false},
		{"pingpong", 2.0, 0, false},
	}
	for _, tc := range tests {
		got, fin := applyMode(tc.t, tc.mode)
		near(t, got, tc.want, 1e-9, tc.mode+" "+strings.Repeat("x", 0)+"progress")
		if fin != tc.finished {
			t.Errorf("%s t=%.2f finished=%v want %v", tc.mode, tc.t, fin, tc.finished)
		}
	}
}

func TestRouteStateSpeedProgressAndPause(t *testing.T) {
	rd, err := parseGPX([]byte(gpxFixture), 480)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rs := &routeState{Route: rd, SpeedMps: 10, Mode: "once", StartedAt: now.Add(-10 * time.Second).UnixNano()}
	// 10s × 10m/s = 100m / 1112m ≈ 0.09
	near(t, rs.rawProgress(now), 100/rd.DistanceM, 1e-6, "speed progress")
	lat, _, _, _, ok := rs.sample(now)
	if !ok || lat < 39.9 || lat > 39.91 {
		t.Errorf("sample lat=%v ok=%v", lat, ok)
	}

	// 在 now 时刻暂停，此后经过 30s 进度不应变化
	rs.PausedAt = now.UnixNano()
	before := rs.rawProgress(now.Add(30 * time.Second))
	after := rs.rawProgress(now.Add(40 * time.Second))
	near(t, after, before, 1e-9, "paused progress")
	near(t, before, 100/rd.DistanceM, 1e-6, "paused at 100m")

	// resume 补偿 30s 暂停时长：恢复瞬间进度不变，之后继续推进
	rs.PausedNS = int64(30 * time.Second)
	rs.PausedAt = 0
	near(t, rs.rawProgress(now.Add(30*time.Second)),
		100/rd.DistanceM, 1e-6, "resume progress unchanged")
	near(t, rs.rawProgress(now.Add(40*time.Second)),
		200/rd.DistanceM, 1e-6, "resume progress advancing")
}

func TestRouteStateGPXTimeMode(t *testing.T) {
	rd, err := parseGPX([]byte(gpxFixture), 480)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rs := &routeState{Route: rd, UseGPXTime: true, Mode: "once",
		StartedAt: now.Add(-30 * time.Second).UnixNano()}
	near(t, rs.rawProgress(now), 0.5, 1e-9, "gpx time progress")
	lat, _, _, _, _ := rs.sample(now)
	near(t, lat, 39.905, 1e-9, "gpx time sample lat")
}

func TestRouteStorePersist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "route.json")
	rd, err := parseGPX([]byte(gpxFixture), 480)
	if err != nil {
		t.Fatal(err)
	}
	rs := newRouteStore(path)
	rs.update(func(s *routeState) {
		s.Route = rd
		s.SpeedMps = 25
		s.Mode = "pingpong"
		s.StartedAt = time.Now().UnixNano()
	})
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("route.json 未写入: %v", err)
	}
	loaded := newRouteStore(path).get()
	if loaded == nil || loaded.SpeedMps != 25 || loaded.Mode != "pingpong" || len(loaded.Route.Points) != 3 {
		t.Fatalf("加载失败: %+v", loaded)
	}
	rs.clear()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("clear 后文件应删除, err=%v", err)
	}
}

func TestGPXHandlers(t *testing.T) {
	dir := t.TempDir()
	routes := newRouteStore(filepath.Join(dir, "route.json"))

	// import
	req := httptest.NewRequest(http.MethodPost,
		"/wloc-settings/gpx/import?speed=20&mode=loop",
		bytes.NewReader([]byte(gpxFixture)))
	rec := httptest.NewRecorder()
	handleGPXImport(rec, req, routes)
	if rec.Code != 200 {
		t.Fatalf("import code=%d body=%s", rec.Code, rec.Body.String())
	}
	var imported map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil {
		t.Fatal(err)
	}
	if imported["success"] != true || imported["points"].(float64) != 3 {
		t.Fatalf("import result: %s", rec.Body.String())
	}

	// status: 未播放
	rec = httptest.NewRecorder()
	handleGPXStatus(rec, httptest.NewRequest(http.MethodGet, "/wloc-settings/gpx/status", nil), routes)
	var st map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["active"] != false {
		t.Errorf("未播放时 active 应为 false: %s", rec.Body.String())
	}

	// play -> status
	rec = httptest.NewRecorder()
	handleGPXControl(rec, httptest.NewRequest(http.MethodPost,
		"/wloc-settings/gpx/control?action=play", nil), routes)
	if rec.Code != 200 {
		t.Fatalf("play: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handleGPXStatus(rec, httptest.NewRequest(http.MethodGet, "/wloc-settings/gpx/status", nil), routes)
	st = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["active"] != true || st["mode"] != "loop" || st["speed_mps"].(float64) != 20 {
		t.Errorf("播放状态错误: %s", rec.Body.String())
	}
	lat := st["lat"].(float64)
	if lat < 39.899 || lat > 39.911 {
		t.Errorf("status lat=%v 超出轨迹范围", lat)
	}

	// 非法 action 与无轨迹
	rec = httptest.NewRecorder()
	handleGPXControl(rec, httptest.NewRequest(http.MethodPost,
		"/wloc-settings/gpx/control?action=bogus", nil), routes)
	if !strings.Contains(rec.Body.String(), "未知 action") {
		t.Errorf("非法 action 未报错: %s", rec.Body.String())
	}
	empty := newRouteStore(filepath.Join(dir, "empty.json"))
	rec = httptest.NewRecorder()
	handleGPXControl(rec, httptest.NewRequest(http.MethodPost,
		"/wloc-settings/gpx/control?action=play", nil), empty)
	if !strings.Contains(rec.Body.String(), errNoRoute.Error()) {
		t.Errorf("无轨迹未报错: %s", rec.Body.String())
	}

	// clear
	rec = httptest.NewRecorder()
	handleGPXControl(rec, httptest.NewRequest(http.MethodPost,
		"/wloc-settings/gpx/control?action=clear", nil), routes)
	rec = httptest.NewRecorder()
	handleGPXStatus(rec, httptest.NewRequest(http.MethodGet, "/wloc-settings/gpx/status", nil), routes)
	if !strings.Contains(rec.Body.String(), `"active":false`) {
		t.Errorf("clear 后应无轨迹: %s", rec.Body.String())
	}
}

// TestResolveWlocCoord 是核心链路测试：验证 WLOC 查询拿到的是轨迹当前位置，
// 停止播放后回退到静态坐标。
func TestResolveWlocCoord(t *testing.T) {
	static := settings{Latitude: 39.9042, Longitude: 116.4074, Accuracy: 4, Enabled: true}
	now := time.Now()

	lat, lon, _, tracing := resolveWlocCoord(static, nil, now)
	near(t, lat, 39.9042, 1e-9, "无轨迹 lat")
	near(t, lon, 116.4074, 1e-9, "无轨迹 lon")
	if tracing {
		t.Error("无轨迹时 tracing 应为 false")
	}

	rd, err := parseGPX([]byte(gpxFixture), 480)
	if err != nil {
		t.Fatal(err)
	}
	routes := newRouteStore(filepath.Join(t.TempDir(), "route.json"))
	routes.update(func(rs *routeState) {
		rs.Route = rd
		rs.Mode = "once"
		rs.UseGPXTime = true
		rs.StartedAt = now.Add(-30 * time.Second).UnixNano() // 轨迹中点
	})
	lat, lon, alt, tracing := resolveWlocCoord(static, routes, now)
	near(t, lat, 39.905, 1e-9, "轨迹注入 lat")
	near(t, lon, 116.4000, 1e-9, "轨迹注入 lon")
	near(t, alt, 55, 1e-9, "轨迹注入 alt")
	if !tracing {
		t.Error("播放中 tracing 应为 true")
	}
	if math.Abs(lat-static.Latitude) < 1e-6 {
		t.Error("注入坐标应不同于静态坐标")
	}

	routes.update(func(rs *routeState) { rs.StartedAt = 0 })
	lat, _, _, tracing = resolveWlocCoord(static, routes, now)
	near(t, lat, 39.9042, 1e-9, "stop 后回退静态坐标")
	if tracing {
		t.Error("stop 后 tracing 应为 false")
	}
}

func TestSplitGPXAction(t *testing.T) {
	tests := []struct {
		in         []string
		wantAction string
		wantRest   []string
	}{
		{[]string{"import", "--file=x.gpx", "--speed=20"}, "import", []string{"--file=x.gpx", "--speed=20"}},
		{[]string{"play"}, "play", []string{}},
		{[]string{}, "status", []string{}},
	}
	for _, tc := range tests {
		action, rest := splitGPXAction(tc.in)
		if action != tc.wantAction || strings.Join(rest, ",") != strings.Join(tc.wantRest, ",") {
			t.Errorf("splitGPXAction(%v) = %q,%v; want %q,%v", tc.in, action, rest, tc.wantAction, tc.wantRest)
		}
	}
}

func TestGPXImportRejectsNonPOST(t *testing.T) {
	routes := newRouteStore(filepath.Join(t.TempDir(), "route.json"))
	rec := httptest.NewRecorder()
	handleGPXImport(rec, httptest.NewRequest(http.MethodGet, "/wloc-settings/gpx/import", nil), routes)
	if !strings.Contains(rec.Body.String(), "需要 POST") {
		t.Errorf("GET 应被拒绝: %s", rec.Body.String())
	}
}
