package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestCliCoord 验证 wlocop get/set/clear 子命令读写同一 settings.json (LuCI 界面依赖此行为)
func TestCliCoord(t *testing.T) {
	dir := t.TempDir()
	sp := filepath.Join(dir, "settings.json")

	// set
	os.Args = []string{"wlocop", "set", "-lat", "39.9042", "-lon", "116.4074", "-acc", "30", "-settings", sp}
	runSetCli()
	s := newStore(sp)
	g := s.get()
	if !g.Enabled || g.Latitude != 39.9042 || g.Longitude != 116.4074 || g.Accuracy != 30 {
		t.Fatalf("set 不一致: %+v", g)
	}

	// get 输出可被 JSON 解析且字段正确
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	os.Args = []string{"wlocop", "get", "-settings", sp}
	runGetCli()
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	io.Copy(&buf, r)
	var out settings
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("get 输出无法解析: %v (%s)", err, buf.String())
	}
	if out.Latitude != 39.9042 || out.Enabled != true {
		t.Fatalf("get 输出字段错误: %s", buf.String())
	}

	// clear 后应停用
	os.Args = []string{"wlocop", "clear", "-settings", sp}
	runClearCli()
	if newStore(sp).get().Enabled {
		t.Fatal("clear 后 Enabled 应为 false")
	}
}
