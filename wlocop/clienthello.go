package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// readClientHello 读取 TLS 握手的第一条 ClientHello 记录，返回已消费的原始字节
// （可回放给 TLS 服务端或透传给源站）以及 SNI 主机名。
//
// 用于 :443 拦截监听上的 SNI 路由：命中定位域名才做畸形证书 MITM，
// 其余域名按 SNI 原样透传到真实源站（避免影响手机其它 HTTPS 流量）。
func readClientHello(r io.Reader) (raw []byte, sni string, err error) {
	var hs []byte
	want := -1
	for {
		hdr := make([]byte, 5)
		if _, err := io.ReadFull(r, hdr); err != nil {
			return nil, "", err
		}
		if hdr[0] != 0x16 {
			return nil, "", fmt.Errorf("unexpected TLS record type %d", hdr[0])
		}
		n := int(binary.BigEndian.Uint16(hdr[3:5]))
		if n <= 0 || n > 1<<15 {
			return nil, "", fmt.Errorf("invalid TLS record length %d", n)
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, "", err
		}
		raw = append(raw, hdr...)
		raw = append(raw, payload...)
		hs = append(hs, payload...)
		if want < 0 && len(hs) >= 4 {
			if hs[0] != 0x01 {
				return nil, "", fmt.Errorf("not a ClientHello (handshake type %d)", hs[0])
			}
			want = 4 + (int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3]))
			if want > 1<<16 {
				return nil, "", errors.New("ClientHello too large")
			}
		}
		if want >= 0 && len(hs) >= want {
			return raw, parseSNI(hs[4:want]), nil
		}
		if len(raw) > 1<<16 {
			return nil, "", errors.New("ClientHello too large")
		}
	}
}

// parseSNI 从 ClientHello 主体（去掉 4 字节握手头）中解析 server_name 扩展的 host_name。
func parseSNI(body []byte) string {
	// legacy_version (2) + random (32)
	if len(body) < 2+32+1 {
		return ""
	}
	pos := 2 + 32
	sidLen := int(body[pos])
	pos++
	if pos+sidLen > len(body) {
		return ""
	}
	pos += sidLen
	if pos+2 > len(body) {
		return ""
	}
	csLen := int(binary.BigEndian.Uint16(body[pos : pos+2]))
	pos += 2
	if pos+csLen > len(body) {
		return ""
	}
	pos += csLen
	if pos >= len(body) {
		return ""
	}
	compLen := int(body[pos])
	pos++
	if pos+compLen > len(body) {
		return ""
	}
	pos += compLen
	if pos+2 > len(body) {
		return ""
	}
	extLen := int(binary.BigEndian.Uint16(body[pos : pos+2]))
	pos += 2
	end := pos + extLen
	if end > len(body) {
		end = len(body)
	}
	for pos+4 <= end {
		extType := binary.BigEndian.Uint16(body[pos : pos+2])
		l := int(binary.BigEndian.Uint16(body[pos+2 : pos+4]))
		pos += 4
		if l < 0 || pos+l > end {
			return ""
		}
		data := body[pos : pos+l]
		pos += l
		if extType != 0 { // server_name
			continue
		}
		if len(data) < 2 {
			return ""
		}
		listLen := int(binary.BigEndian.Uint16(data[0:2]))
		if 2+listLen > len(data) {
			listLen = len(data) - 2
		}
		p := 2
		for p+3 <= 2+listLen {
			nameType := data[p]
			nameLen := int(binary.BigEndian.Uint16(data[p+1 : p+3]))
			p += 3
			if p+nameLen > 2+listLen {
				return ""
			}
			if nameType == 0 {
				return string(data[p : p+nameLen])
			}
			p += nameLen
		}
	}
	return ""
}
