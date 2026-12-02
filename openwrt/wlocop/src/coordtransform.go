package main

// GCJ-02 / WGS-84 坐标换算。
//
// Apple WLOC 响应里的经纬度是 WGS-84；而国内高德/百度系地图给出的点是 GCJ-02。
// 把 GCJ-02 坐标直接写进 WLOC 会造成约 500 m 的系统性偏移，因此服务端在落盘前
// 统一把输入坐标归一化到 WGS-84。
//
// 算法思路参考开源项目 Reloc 的 CoordinateTransform（Swift），用 Go 重新实现：
//   - 用中国大陆边界多边形判定是否需要纠偏，而非简单的经纬度矩形；
//   - 港澳、金门、马祖显式排除，避免边境 POI 被误偏移；
//   - 逆变换用 3 次定点迭代，保证正逆变换在边界附近也严格互逆。

import (
	"fmt"
	"math"
	"strings"
)

// Datum 表示输入坐标所使用的坐标系。
type Datum string

const (
	DatumWGS84 Datum = "wgs84" // 输入已是 WGS-84，原样写入
	DatumGCJ02 Datum = "gcj02" // 输入为 GCJ-02（国内地图），先转 WGS-84
	DatumAuto  Datum = "auto"  // 按坐标所在区域自动判定：大陆内按 GCJ-02，其余原样
)

// ParseDatum 解析外部传入的坐标系名称，空字符串按 WGS-84 处理（向后兼容旧调用）。
func ParseDatum(s string) (Datum, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "wgs84", "wgs-84", "wgs":
		return DatumWGS84, nil
	case "gcj02", "gcj-02", "gcj":
		return DatumGCJ02, nil
	case "auto":
		return DatumAuto, nil
	default:
		return "", fmt.Errorf("unsupported datum %q (want wgs84 / gcj02 / auto)", s)
	}
}

// ToWGS84 把任意受支持的坐标系输入归一化为 WGS-84。
// 非有限数按错误处理；境外坐标在 GCJ-02/auto 模式下由 gcj02ToWGS84 原样返回。
func ToWGS84(lat, lon float64, d Datum) (float64, float64, error) {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return lat, lon, fmt.Errorf("non-finite coordinate lat=%v lon=%v", lat, lon)
	}
	switch d {
	case DatumWGS84, "":
		return lat, lon, nil
	case DatumGCJ02, DatumAuto:
		wLat, wLon := gcj02ToWGS84(lat, lon)
		return wLat, wLon, nil
	default:
		return lat, lon, fmt.Errorf("unsupported datum %q", d)
	}
}

// Krasovsky 1940 椭球参数（GCJ-02 偏移量计算所用）。
const (
	gcjA  = 6378245.0
	gcjEE = 0.00669342162296594323
)

// 中国大陆外边界，元素为 {经度, 纬度}。覆盖海南、舟山、崇明等沿海岛屿，
// 不含台湾、日韩、俄罗斯远东、蒙古及东南亚。
var mainlandOutline = [][2]float64{
	{134.85, 48.42}, {133.90, 47.60}, {133.20, 46.20}, {133.15, 45.10},
	{131.25, 44.95}, {131.15, 43.30}, {130.65, 42.42}, {129.80, 42.95},
	{128.05, 41.98}, {126.90, 41.40}, {125.95, 40.95}, {124.42, 40.02},
	{124.32, 39.82}, {122.90, 39.20}, {121.65, 38.75}, {121.10, 38.80},
	{122.80, 37.55}, {122.70, 36.85}, {120.70, 36.00}, {119.80, 34.80},
	{121.20, 33.40}, {122.40, 31.80}, {122.90, 30.80}, {122.50, 29.70},
	{121.80, 28.40}, {121.10, 27.20}, {120.40, 26.25}, {119.85, 25.80},
	{119.82, 25.45}, {119.65, 25.25}, {119.15, 24.80}, {118.26, 24.55},
	{118.18, 24.38}, {117.65, 23.60}, {117.15, 23.30}, {115.80, 22.65},
	{114.65, 22.45}, {114.32, 22.48}, {113.85, 22.40}, {113.70, 22.05},
	{112.90, 21.70}, {111.30, 21.30}, {110.80, 20.10}, {110.65, 19.10},
	{109.90, 18.25}, {109.10, 18.15}, {108.55, 18.60}, {109.00, 19.85},
	{109.50, 20.50}, {109.25, 21.35}, {108.05, 21.48}, {106.75, 22.05},
	{105.80, 22.95}, {104.00, 22.50}, {102.15, 22.40}, {101.60, 21.15},
	{100.10, 21.45}, {98.90, 23.10}, {97.55, 23.95}, {98.75, 26.00},
	{98.60, 27.80}, {97.35, 28.20}, {95.30, 28.95}, {92.00, 27.90},
	{88.90, 27.35}, {88.15, 27.85}, {85.90, 28.05}, {83.90, 29.25},
	{81.05, 30.20}, {79.10, 31.50}, {78.60, 33.40}, {78.10, 35.40},
	{75.50, 36.90}, {73.60, 39.45}, {75.30, 40.55}, {78.15, 41.35},
	{80.15, 42.30}, {80.25, 44.30}, {82.40, 45.20}, {82.80, 46.80},
	{85.55, 47.25}, {85.75, 48.35}, {87.35, 49.15}, {90.90, 47.80},
	{91.05, 45.10}, {95.80, 44.30}, {96.40, 42.70}, {100.80, 42.65},
	{105.00, 41.60}, {111.95, 43.70}, {115.60, 45.20}, {119.65, 46.70},
	{116.70, 47.85}, {115.50, 49.85}, {119.35, 50.10}, {121.45, 53.35},
	{124.20, 53.50}, {126.60, 51.70}, {127.25, 50.32}, {127.55, 50.255}, {130.30, 48.95},
	{130.95, 47.75}, {132.95, 47.90}, {134.25, 48.48},
}

// 这些区域虽然落在外边界内，但官方地图使用 WGS-84，不应纠偏。
var gcjExclusions = [][][2]float64{
	{ // 香港：沿深圳河 / 后海湾 / 大鹏湾
		{113.83, 22.14}, {113.83, 22.40}, {113.96, 22.475}, {114.05, 22.506},
		{114.115, 22.518}, {114.170, 22.540}, {114.235, 22.540}, {114.34, 22.51},
		{114.46, 22.44}, {114.46, 22.14},
	},
	{ // 澳门：沿拱北 / 湾仔 / 横琴水道
		{113.524, 22.105}, {113.524, 22.180}, {113.528, 22.214},
		{113.562, 22.214}, {113.605, 22.185}, {113.605, 22.105},
	},
	{ // 金门
		{118.21, 24.37}, {118.21, 24.53}, {118.50, 24.53}, {118.50, 24.37},
	},
	{ // 马祖
		{119.85, 25.90}, {119.85, 26.45}, {120.55, 26.45}, {120.55, 25.90},
	},
}

// inPolygon 用射线法判断点是否在多边形内。
func inPolygon(lon, lat float64, poly [][2]float64) bool {
	inside := false
	j := len(poly) - 1
	for i := 0; i < len(poly); i++ {
		xi, yi := poly[i][0], poly[i][1]
		xj, yj := poly[j][0], poly[j][1]
		if (yi > lat) != (yj > lat) && lon < (xj-xi)*(lat-yi)/(yj-yi)+xi {
			inside = !inside
		}
		j = i
	}
	return inside
}

// isInMainland 判断坐标是否落在适用 GCJ-02 的中国大陆区域。
func isInMainland(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return false
	}
	if lon < 73.4 || lon > 135.1 || lat < 18.0 || lat > 53.6 {
		return false
	}
	if !inPolygon(lon, lat, mainlandOutline) {
		return false
	}
	for _, ex := range gcjExclusions {
		if inPolygon(lon, lat, ex) {
			return false
		}
	}
	return true
}

// wgs84ToGCJ02 正向纠偏：WGS-84 -> GCJ-02。
func wgs84ToGCJ02(lat, lon float64) (float64, float64) {
	if !isInMainland(lat, lon) {
		return lat, lon
	}
	dLat, dLon := gcjDelta(lat, lon)
	return lat + dLat, lon + dLon
}

// gcj02ToWGS84 逆向纠偏：GCJ-02 -> WGS-84。
// 在 WGS-84 标准空间里做多边形判定，可保证正逆变换在边界附近严格互逆。
func gcj02ToWGS84(lat, lon float64) (float64, float64) {
	// 先按最大偏移量放宽外框，快速排除境外点。
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) ||
		lon < 73.3 || lon > 135.2 || lat < 17.9 || lat > 53.7 {
		return lat, lon
	}
	wLat, wLon := lat, lon
	for i := 0; i < 3; i++ {
		dLat, dLon := gcjDelta(wLat, wLon)
		wLat, wLon = lat-dLat, lon-dLon
	}
	if !isInMainland(wLat, wLon) {
		return lat, lon
	}
	return wLat, wLon
}

// gcjDelta 计算某点的 GCJ-02 偏移量（度）。
func gcjDelta(lat, lon float64) (float64, float64) {
	x, y := lon-105.0, lat-35.0
	dLat, dLon := warpLat(x, y), warpLon(x, y)
	radLat := lat * math.Pi / 180.0
	magic := 1.0 - gcjEE*math.Pow(math.Sin(radLat), 2)
	sqrtMagic := math.Sqrt(magic)
	dLat = dLat * 180.0 / ((gcjA * (1.0 - gcjEE)) / (magic * sqrtMagic) * math.Pi)
	dLon = dLon * 180.0 / (gcjA / sqrtMagic * math.Cos(radLat) * math.Pi)
	return dLat, dLon
}

func warpLat(x, y float64) float64 {
	ret := -100.0 + 2.0*x + 3.0*y + 0.2*y*y + 0.1*x*y + 0.2*math.Sqrt(math.Abs(x))
	ret += (20.0*math.Sin(6.0*x*math.Pi) + 20.0*math.Sin(2.0*x*math.Pi)) * 2.0 / 3.0
	ret += (20.0*math.Sin(y*math.Pi) + 40.0*math.Sin(y/3.0*math.Pi)) * 2.0 / 3.0
	ret += (160.0*math.Sin(y/12.0*math.Pi) + 320.0*math.Sin(y*math.Pi/30.0)) * 2.0 / 3.0
	return ret
}

func warpLon(x, y float64) float64 {
	ret := 300.0 + x + 2.0*y + 0.1*x*x + 0.1*x*y + 0.1*math.Sqrt(math.Abs(x))
	ret += (20.0*math.Sin(6.0*x*math.Pi) + 20.0*math.Sin(2.0*x*math.Pi)) * 2.0 / 3.0
	ret += (20.0*math.Sin(x*math.Pi) + 40.0*math.Sin(x/3.0*math.Pi)) * 2.0 / 3.0
	ret += (150.0*math.Sin(x/12.0*math.Pi) + 300.0*math.Sin(x/30.0*math.Pi)) * 2.0 / 3.0
	return ret
}
