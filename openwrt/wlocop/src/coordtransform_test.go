package main

import (
	"math"
	"testing"
)

func TestParseDatum(t *testing.T) {
	cases := []struct {
		in   string
		want Datum
		err  bool
	}{
		{"", DatumWGS84, false},
		{"wgs84", DatumWGS84, false},
		{" WGS-84 ", DatumWGS84, false},
		{"gcj02", DatumGCJ02, false},
		{"GCJ-02", DatumGCJ02, false},
		{"auto", DatumAuto, false},
		{"bd09", "", true},
	}
	for _, c := range cases {
		got, err := ParseDatum(c.in)
		if (err != nil) != c.err {
			t.Errorf("ParseDatum(%q) error = %v, want error %v", c.in, err, c.err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseDatum(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestIsInMainland(t *testing.T) {
	cases := []struct {
		name       string
		lat, lon   float64
		want       bool
	}{
		{"北京", 39.9087, 116.3975, true},
		{"上海", 31.2304, 121.4737, true},
		{"深圳", 22.5431, 114.0579, true},
		{"乌鲁木齐", 43.8256, 87.6168, true},
		{"香港", 22.3193, 114.1694, false},
		{"澳门", 22.1987, 113.5439, false},
		{"金门", 24.4300, 118.3200, false},
		{"马祖", 26.1500, 120.2000, false},
		{"台北", 25.0330, 121.5654, false},
		{"东京", 35.6895, 139.6917, false},
		{"纽约", 40.7128, -74.0060, false},
	}
	for _, c := range cases {
		if got := isInMainland(c.lat, c.lon); got != c.want {
			t.Errorf("isInMainland(%s) = %v, want %v", c.name, got, c.want)
		}
	}
}

// 正逆变换在大陆多个城市必须严格互逆（3 步定点迭代的亚毫米精度）。
func TestCoordinateRoundTrip(t *testing.T) {
	cases := []struct {
		name     string
		lat, lon float64
	}{
		{"北京", 39.9087, 116.3975},
		{"上海", 31.2304, 121.4737},
		{"深圳", 22.5431, 114.0579},
		{"成都", 30.5728, 104.0668},
		{"哈尔滨", 45.8038, 126.5350},
		{"喀什", 39.4704, 75.9898},
	}
	for _, c := range cases {
		gLat, gLon := wgs84ToGCJ02(c.lat, c.lon)
		backLat, backLon := gcj02ToWGS84(gLat, gLon)
		if math.Abs(backLat-c.lat) > 1e-7 || math.Abs(backLon-c.lon) > 1e-7 {
			t.Errorf("%s round trip: got (%.9f, %.9f), want (%.9f, %.9f)",
				c.name, backLat, backLon, c.lat, c.lon)
		}
	}
}

// 大陆内 WGS-84 -> GCJ-02 应产生数百米量级的偏移；境外点必须原样返回。
func TestGCJ02Shift(t *testing.T) {
	lat, lon := 39.9087, 116.3975
	gLat, gLon := wgs84ToGCJ02(lat, lon)
	d := approxDistanceMeters(lat, lon, gLat, gLon)
	if d < 300 || d > 800 {
		t.Errorf("Beijing GCJ-02 shift = %.1f m, want 300..800 m", d)
	}

	for _, c := range []struct{ lat, lon float64 }{
		{35.6895, 139.6917}, // 东京
		{22.3193, 114.1694}, // 香港（排除区）
		{25.0330, 121.5654}, // 台北
	} {
		a, b := wgs84ToGCJ02(c.lat, c.lon)
		if a != c.lat || b != c.lon {
			t.Errorf("outside mainland should be unchanged: got (%.7f, %.7f), want (%.7f, %.7f)",
				a, b, c.lat, c.lon)
		}
		a, b = gcj02ToWGS84(c.lat, c.lon)
		if a != c.lat || b != c.lon {
			t.Errorf("outside mainland inverse should be unchanged: got (%.7f, %.7f)", a, b)
		}
	}
}

func TestToWGS84(t *testing.T) {
	// 输入的 GCJ-02 坐标应被还原为原始 WGS-84 坐标。
	wLat, wLon := 31.2304, 121.4737
	gLat, gLon := wgs84ToGCJ02(wLat, wLon)
	for _, d := range []Datum{DatumGCJ02, DatumAuto} {
		gotLat, gotLon, err := ToWGS84(gLat, gLon, d)
		if err != nil {
			t.Fatalf("ToWGS84(%s) error: %v", d, err)
		}
		if math.Abs(gotLat-wLat) > 1e-7 || math.Abs(gotLon-wLon) > 1e-7 {
			t.Errorf("ToWGS84(%s): got (%.9f, %.9f), want (%.9f, %.9f)", d, gotLat, gotLon, wLat, wLon)
		}
	}

	// wgs84 模式（含空值）必须原样透传，保证旧调用行为不变。
	for _, d := range []Datum{DatumWGS84, ""} {
		gotLat, gotLon, err := ToWGS84(gLat, gLon, d)
		if err != nil || gotLat != gLat || gotLon != gLon {
			t.Errorf("ToWGS84(%s) should pass through: got (%.9f, %.9f), err=%v", d, gotLat, gotLon, err)
		}
	}

	if _, _, err := ToWGS84(1, 2, Datum("bd09")); err == nil {
		t.Error("unsupported datum should return error")
	}
	if _, _, err := ToWGS84(math.NaN(), 2, DatumGCJ02); err == nil {
		t.Error("NaN coordinate should return error")
	}
}

func approxDistanceMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadius = 6371000.0
	rad := math.Pi / 180.0
	dLat := (lat2 - lat1) * rad
	dLon := (lon2 - lon1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadius * math.Asin(math.Sqrt(a))
}
