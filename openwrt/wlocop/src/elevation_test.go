package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func withElevationEndpoints(t *testing.T, primary, fallback string) {
	t.Helper()
	oldPrimary, oldFallback := openMeteoURL, openTopoDataURL
	openMeteoURL = primary
	openTopoDataURL = fallback
	t.Cleanup(func() {
		openMeteoURL, openTopoDataURL = oldPrimary, oldFallback
	})
}

func TestLookupTerrainElevationPrimary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("latitude") == "" || r.URL.Query().Get("longitude") == "" {
			t.Error("primary request missing lat/lon")
		}
		fmt.Fprint(w, `{"elevation":[44.36]}`)
	}))
	defer srv.Close()
	withElevationEndpoints(t, srv.URL+"/?latitude=%.6f&longitude=%.6f", "http://127.0.0.1:1/nope")

	alt, source, err := lookupTerrainElevation(context.Background(), 39.9087, 116.3975)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if source != "open-meteo" || alt != 44.4 {
		t.Errorf("got altitude=%v source=%q, want 44.4 / open-meteo", alt, source)
	}
}

func TestLookupTerrainElevationFallback(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("locations") == "" {
			t.Error("fallback request missing locations")
		}
		fmt.Fprint(w, `{"results":[{"elevation":-12.7}]}`)
	}))
	defer fallback.Close()
	withElevationEndpoints(t, primary.URL+"/?latitude=%.6f&longitude=%.6f",
		fallback.URL+"/?locations=%.6f,%.6f")

	alt, source, err := lookupTerrainElevation(context.Background(), -33.8688, 151.2093)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if source != "opentopodata" || alt != -12.7 {
		t.Errorf("got altitude=%v source=%q, want -12.7 / opentopodata", alt, source)
	}
}

func TestLookupTerrainElevationBothFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fail", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	withElevationEndpoints(t, srv.URL+"/?latitude=%.6f&longitude=%.6f",
		srv.URL+"/?locations=%.6f,%.6f")

	if _, _, err := lookupTerrainElevation(context.Background(), 39.9, 116.4); err == nil {
		t.Error("both sources failing should return error")
	}
	if _, _, err := lookupTerrainElevation(context.Background(), 200, 0); err == nil {
		t.Error("invalid latitude should return error")
	}
}

func TestClampElevation(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{44.36, 44.4}, {60000, 50000}, {-600, -500}, {0, 0},
	}
	for _, c := range cases {
		if got := clampElevation(c.in); got != c.want {
			t.Errorf("clampElevation(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestHandleElevationConvertsDatum(t *testing.T) {
	var gotLat, gotLon string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLat, gotLon = r.URL.Query().Get("latitude"), r.URL.Query().Get("longitude")
		fmt.Fprint(w, `{"elevation":[8]}`)
	}))
	defer srv.Close()
	withElevationEndpoints(t, srv.URL+"/?latitude=%.6f&longitude=%.6f", "http://127.0.0.1:1/nope")

	// 传入 GCJ-02 坐标，API 侧应收到换算后的 WGS-84 坐标。
	wLat, wLon := 31.2304, 121.4737
	gLat, gLon := wgs84ToGCJ02(wLat, wLon)
	req := httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/wloc-settings/elevation?lat=%.7f&lon=%.7f&datum=gcj02", gLat, gLon), nil)
	rr := httptest.NewRecorder()
	handleElevation(rr, req)

	var resp struct {
		Success  bool    `json:"success"`
		Altitude float64 `json:"altitude"`
		Source   string  `json:"source"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad JSON: %v (%s)", err, rr.Body.String())
	}
	if !resp.Success || resp.Altitude != 8 || resp.Source != "open-meteo" {
		t.Errorf("unexpected response: %+v", resp)
	}
	if gotLat == fmt.Sprintf("%.6f", gLat) && gotLon == fmt.Sprintf("%.6f", gLon) {
		t.Error("datum=gcj02 should be converted to WGS-84 before querying elevation")
	}
	if approxDistanceMeters(wLat, wLon, parseFloatOrZero(gotLat), parseFloatOrZero(gotLon)) > 2 {
		t.Errorf("API received (%.6f, %.6f), want WGS-84 (%.6f, %.6f)",
			parseFloatOrZero(gotLat), parseFloatOrZero(gotLon), wLat, wLon)
	}
}

func TestHandleElevationMissingParams(t *testing.T) {
	rr := httptest.NewRecorder()
	handleElevation(rr, httptest.NewRequest(http.MethodGet, "/wloc-settings/elevation?datum=wgs84", nil))
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	if resp["success"] != false {
		t.Errorf("missing lat/lon should fail: %v", resp)
	}
}

func parseFloatOrZero(s string) float64 {
	var v float64
	_, _ = fmt.Sscanf(s, "%f", &v)
	return v
}
