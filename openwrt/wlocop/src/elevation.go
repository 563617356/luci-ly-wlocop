package main

// 真实地形海拔查询。用于选点/LuCI 一键把目标坐标的高程填进海拔输入框，
// 避免沿用 480 m 默认值导致的明显偏差。
//
// 数据源与上游 Reloc 一致：Open-Meteo Elevation API 为主，OpenTopoData ASTER30M 兜底。
// 两个服务都免费、无需 API Key。查询是 best-effort：失败时界面保留原值并提示，
// 不影响坐标改写本身。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"time"
)

const elevationTimeout = 3 * time.Second

// URL 模板做成变量，便于单元测试替换成本地 httptest 服务。
var (
	openMeteoURL    = "https://api.open-meteo.com/v1/elevation?latitude=%.6f&longitude=%.6f"
	openTopoDataURL = "https://api.opentopodata.org/v1/aster30m?locations=%.6f,%.6f"
	elevationClient = &http.Client{Timeout: elevationTimeout}
)

// lookupTerrainElevation 查询 WGS-84 坐标对应的真实地形海拔（米）及来源名称。
// 主源失败才尝试兜底源；两个都失败时返回错误。
func lookupTerrainElevation(ctx context.Context, lat, lon float64) (float64, string, error) {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) ||
		lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, "", fmt.Errorf("invalid coordinate lat=%v lon=%v", lat, lon)
	}

	if alt, err := fetchOpenMeteoElevation(ctx, lat, lon); err == nil {
		return clampElevation(alt), "open-meteo", nil
	}
	if alt, err := fetchOpenTopoDataElevation(ctx, lat, lon); err == nil {
		return clampElevation(alt), "opentopodata", nil
	}
	return 0, "", fmt.Errorf("地形海拔查询失败（Open-Meteo / OpenTopoData 均不可用）")
}

func fetchOpenMeteoElevation(ctx context.Context, lat, lon float64) (float64, error) {
	var payload struct {
		Elevation []float64 `json:"elevation"`
	}
	if err := getElevationJSON(ctx, fmt.Sprintf(openMeteoURL, lat, lon), &payload); err != nil {
		return 0, err
	}
	if len(payload.Elevation) == 0 || !isFinite(payload.Elevation[0]) {
		return 0, fmt.Errorf("open-meteo: empty elevation")
	}
	return payload.Elevation[0], nil
}

func fetchOpenTopoDataElevation(ctx context.Context, lat, lon float64) (float64, error) {
	var payload struct {
		Results []struct {
			Elevation *float64 `json:"elevation"`
		} `json:"results"`
	}
	if err := getElevationJSON(ctx, fmt.Sprintf(openTopoDataURL, lat, lon), &payload); err != nil {
		return 0, err
	}
	if len(payload.Results) == 0 || payload.Results[0].Elevation == nil ||
		!isFinite(*payload.Results[0].Elevation) {
		return 0, fmt.Errorf("opentopodata: empty elevation")
	}
	return *payload.Results[0].Elevation, nil
}

func getElevationJSON(ctx context.Context, url string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "wlocop/1.1 (OpenWrt)")
	resp, err := elevationClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// clampElevation 把 API 返回值收敛到 WLOC 字段可接受的米数范围，并保留 0.1 m 精度。
func clampElevation(v float64) float64 {
	v = math.Round(v*10) / 10
	return math.Max(-500, math.Min(50000, v))
}

// handleElevation 处理 /wloc-settings/elevation 查询请求。
// 与 save 一样接受 datum，先把输入坐标转成 WGS-84 再查高程。
func handleElevation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	q := r.URL.Query()

	datum, err := ParseDatum(q.Get("datum"))
	if err != nil {
		writeJSON(w, map[string]any{"success": false, "error": err.Error()})
		return
	}
	lat, lon := parseFloat(q.Get("lat")), parseFloat(q.Get("lon"))
	if lat == nil || lon == nil {
		writeJSON(w, map[string]any{"success": false, "error": "missing lat/lon"})
		return
	}
	wLat, wLon, err := ToWGS84(*lat, *lon, datum)
	if err != nil {
		writeJSON(w, map[string]any{"success": false, "error": err.Error()})
		return
	}
	alt, source, err := lookupTerrainElevation(r.Context(), wLat, wLon)
	if err != nil {
		writeJSON(w, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"success": true, "altitude": alt, "source": source})
}

// runElevationCli 供 LuCI 通过 fs.exec 调用，输出 JSON 便于前端解析。
// 查询失败时输出 success:false 而非非零退出码，避免 fs.exec 直接 reject 丢失错误信息。
func runElevationCli() {
	fs := flag.NewFlagSet("elevation", flag.ExitOnError)
	lat := fs.Float64("lat", 0, "纬度")
	lon := fs.Float64("lon", 0, "经度")
	datumStr := fs.String("datum", "wgs84", "输入坐标系: wgs84 / gcj02 / auto")
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("解析参数失败: %v", err)
	}
	result := map[string]any{"success": false}
	datum, err := ParseDatum(*datumStr)
	if err == nil {
		var wLat, wLon float64
		wLat, wLon, err = ToWGS84(*lat, *lon, datum)
		if err == nil {
			var alt float64
			var source string
			alt, source, err = lookupTerrainElevation(context.Background(), wLat, wLon)
			if err == nil {
				result = map[string]any{"success": true, "altitude": alt, "source": source}
			}
		}
	}
	if err != nil {
		result["error"] = err.Error()
	}
	b, _ := json.Marshal(result)
	fmt.Println(string(b))
}
