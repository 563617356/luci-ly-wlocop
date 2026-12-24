package main

// GPX 轨迹导入与按需推进。
//
// WLOC 是「按需查询」协议：iOS 每次请求 /clls/wloc 时服务端才返回坐标。
// 因此这里不主动推送位置，而是在每次查询时用 (now - StartedAt) 按速度
// 在 GPX 折线上插值出「当前时刻」的坐标，注入 WLOC 响应。时间基于真实
// 时钟，即便两次查询之间没有请求，位置也会按真实时间推进。
//
// 参考上游 Reloc 的 GPXCodec（trkpt > rtept > wpt 优先级、20MB 上限、
// 2000 顶点上限）与 RouteGeometry.samplePoint（按大圆距离插值），
// 用 Go 独立实现，不复制其 AGPL 代码。

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxGPXBytes       = 20 << 20
	maxRouteVertices  = 2000
	defaultRouteSpeed = 10.0 // m/s，约 36 km/h
	earthRadiusMeters = 6371008.8
)

var (
	errEmptyGPX    = errors.New("GPX 中没有可用坐标")
	errGPXTooLarge = errors.New("GPX 文件超过 20MB 上限")
	errNoRoute     = errors.New("尚未导入 GPX 轨迹")
)

// RoutePoint 是轨迹上的一个点。Time 为 Unix 秒，0 表示 GPX 未提供时间。
type RoutePoint struct {
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
	Ele  float64 `json:"ele"`
	Time int64   `json:"time,omitempty"`
}

type routeData struct {
	Name       string       `json:"name"`
	Points     []RoutePoint `json:"points"`
	DistanceM  float64      `json:"distance_m"`
	DurationS  float64      `json:"duration_s"`
	HasGPXTime bool         `json:"has_gpx_time"`
}

// 宽松解析 GPX 1.0/1.1：encoding/xml 按 local name 匹配，自动忽略命名空间。
type rawGPXPoint struct {
	Lat  string `xml:"lat,attr"`
	Lon  string `xml:"lon,attr"`
	Ele  string `xml:"ele"`
	Time string `xml:"time"`
}

type gpxDocument struct {
	XMLName  xml.Name `xml:"gpx"`
	Name     string   `xml:"name"`
	Metadata struct {
		Name string `xml:"name"`
	} `xml:"metadata"`
	Wpt []rawGPXPoint `xml:"wpt"`
	Rte []struct {
		Name  string        `xml:"name"`
		RtePt []rawGPXPoint `xml:"rtept"`
	} `xml:"rte"`
	Trk []struct {
		Name   string `xml:"name"`
		TrkSeg []struct {
			TrkPt []rawGPXPoint `xml:"trkpt"`
		} `xml:"trkseg"`
	} `xml:"trk"`
}

// parseGPX 解析 GPX 字节流。优先级与 Reloc 一致：trkpt > rtept > wpt。
// defaultAlt 用于没有 <ele> 的点。
func parseGPX(data []byte, defaultAlt float64) (routeData, error) {
	var rd routeData
	if len(data) == 0 {
		return rd, errEmptyGPX
	}
	if len(data) > maxGPXBytes {
		return rd, errGPXTooLarge
	}

	var doc gpxDocument
	if err := xml.Unmarshal(data, &doc); err != nil {
		return rd, fmt.Errorf("GPX XML 解析失败: %w", err)
	}

	// 收集 trkpt（所有 trk 的所有 trkseg 合并为一条连续轨迹）
	var trkPts []rawGPXPoint
	var trkName string
	for _, trk := range doc.Trk {
		for _, seg := range trk.TrkSeg {
			trkPts = append(trkPts, seg.TrkPt...)
		}
		if trkName == "" {
			trkName = trk.Name
		}
	}

	var raw []rawGPXPoint
	var name string
	switch {
	case len(trkPts) >= 2:
		raw, name = trkPts, trkName
	default:
		var rtePts []rawGPXPoint
		var rteName string
		for _, rte := range doc.Rte {
			rtePts = append(rtePts, rte.RtePt...)
			if rteName == "" {
				rteName = rte.Name
			}
		}
		if len(rtePts) >= 2 {
			raw, name = rtePts, rteName
		} else {
			raw = doc.Wpt
		}
	}
	if name == "" {
		name = doc.Metadata.Name
	}
	if name == "" {
		name = doc.Name
	}
	if name == "" {
		name = "GPX 轨迹"
	}

	pts := make([]RoutePoint, 0, len(raw))
	for _, rp := range raw {
		lat, e1 := strconv.ParseFloat(strings.TrimSpace(rp.Lat), 64)
		lon, e2 := strconv.ParseFloat(strings.TrimSpace(rp.Lon), 64)
		if e1 != nil || e2 != nil || !isFinite(lat) || !isFinite(lon) ||
			lat < -90 || lat > 90 || lon < -180 || lon > 180 {
			continue // 跳过坏点，不让整条轨迹失效
		}
		ele := defaultAlt
		if v, err := strconv.ParseFloat(strings.TrimSpace(rp.Ele), 64); err == nil && isFinite(v) {
			ele = clampElevation(v)
		}
		ts, _ := parseGPXTime(rp.Time)
		pts = append(pts, RoutePoint{Lat: lat, Lon: lon, Ele: ele, Time: ts})
	}
	if len(pts) == 0 {
		return rd, errEmptyGPX
	}
	if len(pts) > maxRouteVertices {
		pts = decimateRoute(pts, maxRouteVertices)
	}

	for i := 1; i < len(pts); i++ {
		rd.DistanceM += haversineMeters(pts[i-1], pts[i])
	}
	var firstT, lastT int64
	for _, p := range pts {
		if p.Time <= 0 {
			continue
		}
		if firstT == 0 {
			firstT = p.Time
		}
		lastT = p.Time
	}
	if lastT > firstT {
		rd.DurationS = float64(lastT - firstT)
		rd.HasGPXTime = true
	}

	rd.Name = name
	rd.Points = pts
	return rd, nil
}

// parseGPXTime 兼容 RFC3339（含毫秒）和无时区的 GPX 1.0 写法。
func parseGPXTime(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix(), true
		}
	}
	return 0, false
}

// decimateRoute 等距抽稀，保留首尾，避免 OpenWrt 上轨迹文件过大。
func decimateRoute(pts []RoutePoint, max int) []RoutePoint {
	if len(pts) <= max || max < 2 {
		return pts
	}
	out := make([]RoutePoint, 0, max)
	for i := 0; i < max; i++ {
		idx := int(math.Round(float64(i) * float64(len(pts)-1) / float64(max-1)))
		out = append(out, pts[idx])
	}
	return out
}

func haversineMeters(a, b RoutePoint) float64 {
	p1 := a.Lat * math.Pi / 180
	p2 := b.Lat * math.Pi / 180
	dp := p2 - p1
	dl := (b.Lon - a.Lon) * math.Pi / 180
	h := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	if h > 1 {
		h = 1
	}
	return 2 * earthRadiusMeters * math.Asin(math.Sqrt(h))
}

// sampleRoute 按归一化进度 t∈[0,1] 在大圆距离上插值（与 Reloc 思路一致）。
func sampleRoute(pts []RoutePoint, t float64) RoutePoint {
	if len(pts) == 0 {
		return RoutePoint{}
	}
	if len(pts) == 1 {
		return pts[0]
	}
	t = math.Max(0, math.Min(1, t))
	total := 0.0
	for i := 1; i < len(pts); i++ {
		total += haversineMeters(pts[i-1], pts[i])
	}
	if total < 1e-6 {
		return pts[0]
	}
	target := total * t
	accum := 0.0
	for i := 1; i < len(pts); i++ {
		seg := haversineMeters(pts[i-1], pts[i])
		if accum+seg >= target {
			frac := 0.0
			if seg > 1e-6 {
				frac = math.Max(0, math.Min(1, (target-accum)/seg))
			}
			a, b := pts[i-1], pts[i]
			return RoutePoint{
				Lat: a.Lat + (b.Lat-a.Lat)*frac,
				Lon: a.Lon + (b.Lon-a.Lon)*frac,
				Ele: a.Ele + (b.Ele-a.Ele)*frac,
			}
		}
		accum += seg
	}
	return pts[len(pts)-1]
}

// applyMode 把线性进度映射到循环模式，第二个返回值表示 once 模式是否已到终点。
func applyMode(t float64, mode string) (float64, bool) {
	switch mode {
	case "loop":
		if t < 0 {
			t = 0
		}
		return t - math.Floor(t), false
	case "pingpong":
		if t < 0 {
			t = 0
		}
		m := math.Mod(t, 2)
		if m <= 1 {
			return m, false
		}
		return 2 - m, false
	default: // once
		if t >= 1 {
			return 1, true
		}
		if t < 0 {
			t = 0
		}
		return t, false
	}
}

// routeState 是一条轨迹的运行时状态，持久化到 route.json。
type routeState struct {
	Route      routeData `json:"route"`
	SpeedMps   float64   `json:"speed_mps"`
	Mode       string    `json:"mode"`         // once / loop / pingpong
	UseGPXTime bool      `json:"use_gpx_time"` // 按 GPX 原始时间推进而非固定速度
	StartedAt  int64     `json:"started_at"`   // UnixNano；0 表示未播放
	PausedAt   int64     `json:"paused_at"`    // UnixNano；0 表示未暂停
	PausedNS   int64     `json:"paused_ns"`    // 累计暂停时长(ns)
}

func (rs *routeState) active() bool {
	return rs != nil && rs.StartedAt > 0 && len(rs.Route.Points) > 0
}

func (rs *routeState) elapsed(now time.Time) time.Duration {
	if rs == nil || rs.StartedAt <= 0 {
		return 0
	}
	end := now.UnixNano()
	if rs.PausedAt > 0 {
		end = rs.PausedAt
	}
	ns := end - rs.StartedAt - rs.PausedNS
	if ns < 0 {
		ns = 0
	}
	return time.Duration(ns)
}

// rawProgress 是未经循环模式映射的线性进度，可能 >1。
func (rs *routeState) rawProgress(now time.Time) float64 {
	if rs == nil || len(rs.Route.Points) < 2 {
		return 0
	}
	el := rs.elapsed(now).Seconds()
	if rs.UseGPXTime && rs.Route.DurationS > 0 {
		return el / rs.Route.DurationS
	}
	speed := rs.SpeedMps
	if speed <= 0 {
		speed = defaultRouteSpeed
	}
	if rs.Route.DistanceM <= 1e-6 {
		return 0
	}
	return el * speed / rs.Route.DistanceM
}

// sample 返回当前时刻应注入 WLOC 的坐标。ok=false 表示轨迹未激活。
func (rs *routeState) sample(now time.Time) (lat, lon, alt, progress float64, ok bool) {
	if !rs.active() {
		return 0, 0, 0, 0, false
	}
	t, _ := applyMode(rs.rawProgress(now), rs.Mode)
	p := sampleRoute(rs.Route.Points, t)
	return p.Lat, p.Lon, p.Ele, t, true
}

// routeStore 与坐标 store 同构：单一真相源 = route.json。
type routeStore struct {
	mu   sync.RWMutex
	cur  *routeState
	path string
}

func newRouteStore(path string) *routeStore {
	s := &routeStore{path: path}
	if b, err := os.ReadFile(path); err == nil {
		var st routeState
		if json.Unmarshal(b, &st) == nil && len(st.Route.Points) > 0 {
			s.cur = &st
			log.Printf("[route] 已加载轨迹 %q (%d 点, %.0fm, %s)", st.Route.Name,
				len(st.Route.Points), st.Route.DistanceM, st.Mode)
		}
	}
	return s
}

func (rs *routeStore) get() *routeState {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	if rs.cur == nil {
		return nil
	}
	c := *rs.cur // Points 只读，浅拷贝安全
	return &c
}

func (rs *routeStore) update(fn func(*routeState)) *routeState {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.cur == nil {
		rs.cur = &routeState{SpeedMps: defaultRouteSpeed, Mode: "loop"}
	}
	fn(rs.cur)
	b, _ := json.Marshal(rs.cur)
	_ = os.WriteFile(rs.path, b, 0644)
	c := *rs.cur
	return &c
}

func (rs *routeStore) clear() {
	rs.mu.Lock()
	rs.cur = nil
	rs.mu.Unlock()
	_ = os.Remove(rs.path)
}

// resolveWlocCoord 决定本次 WLOC 查询应注入的坐标。
// 轨迹播放中时按当前时刻插值并覆盖静态坐标；否则原样返回 settings 的值。
func resolveWlocCoord(s settings, routes *routeStore, now time.Time) (lat, lon, alt float64, tracing bool) {
	lat, lon, alt = s.Latitude, s.Longitude, s.altitudeOrDefault()
	if routes == nil {
		return
	}
	rs := routes.get()
	if rs == nil {
		return
	}
	if rlat, rlon, ralt, _, active := rs.sample(now); active {
		lat, lon, alt, tracing = rlat, rlon, ralt, true
	}
	return
}

// ===================== HTTP 接口 =====================

func handleGPXImport(w http.ResponseWriter, r *http.Request, routes *routeStore) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method != http.MethodPost {
		writeJSON(w, map[string]any{"success": false, "error": "需要 POST"})
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxGPXBytes+1))
	if err != nil || len(data) > maxGPXBytes {
		writeJSON(w, map[string]any{"success": false, "error": errGPXTooLarge.Error()})
		return
	}
	rd, err := parseGPX(data, defaultAltitude)
	if err != nil {
		writeJSON(w, map[string]any{"success": false, "error": err.Error()})
		return
	}

	q := r.URL.Query()
	speed := defaultRouteSpeed
	if v := parseFloat(q.Get("speed")); v != nil && *v > 0 {
		speed = *v
	}
	mode := q.Get("mode")
	if mode != "once" && mode != "loop" && mode != "pingpong" {
		mode = "loop"
	}
	// 默认按速度推进（界面上有速度输入框）；只有显式 use_time=1 且 GPX 带时间戳
	// 时才按原始时间回放，避免用户填了速度却看不到效果。
	useTime := rd.HasGPXTime && q.Get("use_time") == "1"

	routes.update(func(st *routeState) {
		st.Route = rd
		st.SpeedMps = speed
		st.Mode = mode
		st.UseGPXTime = useTime
		st.StartedAt = 0
		st.PausedAt = 0
		st.PausedNS = 0
	})
	writeJSON(w, map[string]any{
		"success": true, "name": rd.Name, "points": len(rd.Points),
		"distance_m": rd.DistanceM, "duration_s": rd.DurationS,
		"has_gpx_time": rd.HasGPXTime, "auto_play": false,
	})
}

func handleGPXStatus(w http.ResponseWriter, r *http.Request, routes *routeStore) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	st := routes.get()
	if st == nil || len(st.Route.Points) == 0 {
		writeJSON(w, map[string]any{"success": true, "active": false})
		return
	}
	now := time.Now()
	lat, lon, alt, prog, ok := st.sample(now)
	_, finished := applyMode(st.rawProgress(now), st.Mode)
	writeJSON(w, map[string]any{
		"success": true, "active": ok, "finished": finished,
		"paused": st.PausedAt > 0, "name": st.Route.Name,
		"points": len(st.Route.Points), "distance_m": st.Route.DistanceM,
		"duration_s": st.Route.DurationS, "speed_mps": st.SpeedMps,
		"mode": st.Mode, "use_gpx_time": st.UseGPXTime,
		"progress": prog, "lat": lat, "lon": lon, "altitude": alt,
		"elapsed_s": st.elapsed(now).Seconds(),
	})
}

func handleGPXControl(w http.ResponseWriter, r *http.Request, routes *routeStore) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	q := r.URL.Query()
	action := q.Get("action")
	st := routes.get()
	if st == nil && action != "clear" {
		writeJSON(w, map[string]any{"success": false, "error": errNoRoute.Error()})
		return
	}
	now := time.Now()

	// speed / mode 可在任意 action 中顺带调整
	updates := map[string]any{}
	if v := parseFloat(q.Get("speed")); v != nil && *v > 0 {
		updates["speed"] = *v
	}
	if m := q.Get("mode"); m == "once" || m == "loop" || m == "pingpong" {
		updates["mode"] = m
	}

	switch action {
	case "play":
		routes.update(func(s *routeState) {
			s.StartedAt = now.UnixNano()
			s.PausedAt = 0
			s.PausedNS = 0
			applyControlOptions(s, updates)
		})
	case "pause":
		routes.update(func(s *routeState) {
			if s.StartedAt > 0 && s.PausedAt == 0 {
				s.PausedAt = now.UnixNano()
			}
			applyControlOptions(s, updates)
		})
	case "resume":
		routes.update(func(s *routeState) {
			if s.PausedAt > 0 {
				s.PausedNS += now.UnixNano() - s.PausedAt
				s.PausedAt = 0
			}
			applyControlOptions(s, updates)
		})
	case "stop":
		routes.update(func(s *routeState) {
			s.StartedAt = 0
			s.PausedAt = 0
			s.PausedNS = 0
			applyControlOptions(s, updates)
		})
	case "seek":
		p := parseFloat(q.Get("progress"))
		if p == nil || *p < 0 || *p > 1 {
			writeJSON(w, map[string]any{"success": false, "error": "progress 必须在 0..1"})
			return
		}
		routes.update(func(s *routeState) {
			applyControlOptions(s, updates)
			var elapsed time.Duration
			if s.UseGPXTime && s.Route.DurationS > 0 {
				elapsed = time.Duration(*p * s.Route.DurationS * float64(time.Second))
			} else {
				speed := s.SpeedMps
				if speed <= 0 {
					speed = defaultRouteSpeed
				}
				elapsed = time.Duration(*p * s.Route.DistanceM / speed * float64(time.Second))
			}
			s.StartedAt = now.Add(-elapsed).UnixNano()
			s.PausedAt = 0
			s.PausedNS = 0
		})
	case "clear":
		routes.clear()
	default:
		writeJSON(w, map[string]any{"success": false, "error": "未知 action: " + action})
		return
	}
	writeJSON(w, map[string]any{"success": true, "action": action})
}

func applyControlOptions(s *routeState, updates map[string]any) {
	if v, ok := updates["speed"].(float64); ok {
		s.SpeedMps = v
	}
	if v, ok := updates["mode"].(string); ok {
		s.Mode = v
	}
}

// ===================== CLI: wlocop gpx <action> =====================

// splitGPXAction 把 action 从参数里摘出来再交给 flag 包。
// Go flag 遇到第一个非 flag 参数就停止解析，所以不能直接用 os.Args[2:]，
// 否则 `gpx import --file=x` 中的 --file 会被当成位置参数而丢失。
func splitGPXAction(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "status", args
}

func runGPXCli() {
	fs := flag.NewFlagSet("gpx", flag.ExitOnError)
	file := fs.String("file", "", "GPX 文件路径 (import 必填)")
	speed := fs.Float64("speed", 0, "速度 m/s（>0 时覆盖，默认 10）")
	mode := fs.String("mode", "", "轨迹模式: once / loop / pingpong")
	useTime := fs.Bool("use-time", false, "按 GPX 原始时间回放（忽略 --speed）")
	path := fs.String("settings", "/etc/wlocop/route.json", "轨迹持久化文件路径")
	action, args := splitGPXAction(os.Args[2:])
	if err := fs.Parse(args); err != nil {
		log.Fatalf("解析参数失败: %v", err)
	}
	if action == "status" && fs.NArg() > 0 {
		action = fs.Arg(0)
	}
	routes := newRouteStore(*path)
	result := map[string]any{"success": false}

	switch action {
	case "import":
		if *file == "" {
			result["error"] = "缺少 --file"
			break
		}
		data, err := os.ReadFile(*file)
		if err != nil {
			result["error"] = err.Error()
			break
		}
		rd, err := parseGPX(data, defaultAltitude)
		if err != nil {
			result["error"] = err.Error()
			break
		}
		updates := map[string]any{}
		if *speed > 0 {
			updates["speed"] = *speed
		}
		if *mode != "" {
			updates["mode"] = *mode
		}
		routes.update(func(st *routeState) {
			st.Route = rd
			st.UseGPXTime = rd.HasGPXTime && *useTime
			st.StartedAt = 0
			st.PausedAt = 0
			st.PausedNS = 0
			applyControlOptions(st, updates)
		})
		result = map[string]any{"success": true, "name": rd.Name, "points": len(rd.Points),
			"distance_m": rd.DistanceM, "duration_s": rd.DurationS}
	case "play", "pause", "resume", "stop", "clear":
		if routes.get() == nil && action != "clear" {
			result["error"] = errNoRoute.Error()
			break
		}
		updates := map[string]any{}
		if *speed > 0 {
			updates["speed"] = *speed
		}
		if *mode != "" {
			updates["mode"] = *mode
		}
		now := time.Now()
		switch action {
		case "play":
			routes.update(func(s *routeState) {
				s.StartedAt = now.UnixNano()
				s.PausedAt = 0
				s.PausedNS = 0
				applyControlOptions(s, updates)
			})
		case "pause":
			routes.update(func(s *routeState) {
				if s.StartedAt > 0 && s.PausedAt == 0 {
					s.PausedAt = now.UnixNano()
				}
				applyControlOptions(s, updates)
			})
		case "resume":
			routes.update(func(s *routeState) {
				if s.PausedAt > 0 {
					s.PausedNS += now.UnixNano() - s.PausedAt
					s.PausedAt = 0
				}
				applyControlOptions(s, updates)
			})
		case "stop":
			routes.update(func(s *routeState) {
				s.StartedAt = 0
				s.PausedAt = 0
				s.PausedNS = 0
				applyControlOptions(s, updates)
			})
		case "clear":
			routes.clear()
		}
		result = map[string]any{"success": true, "action": action}
	case "status":
		st := routes.get()
		if st == nil {
			result = map[string]any{"success": true, "active": false}
			break
		}
		now := time.Now()
		lat, lon, alt, prog, ok := st.sample(now)
		_, finished := applyMode(st.rawProgress(now), st.Mode)
		result = map[string]any{"success": true, "active": ok, "finished": finished,
			"paused": st.PausedAt > 0, "name": st.Route.Name, "points": len(st.Route.Points),
			"distance_m": st.Route.DistanceM, "speed_mps": st.SpeedMps, "mode": st.Mode,
			"use_gpx_time": st.UseGPXTime, "progress": prog,
			"lat": lat, "lon": lon, "altitude": alt, "elapsed_s": st.elapsed(now).Seconds()}
	default:
		result["error"] = "未知 action: " + action
	}
	b, _ := json.Marshal(result)
	fmt.Println(string(b))
}
