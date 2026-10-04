// wloc_patch.js
// 从 dist/wloc.js (压缩版) 还原的 Apple WLOC 响应 protobuf 坐标改写逻辑。
// 不依赖任何代理引擎运行时，纯函数，可直接移植到 Go / Python / Node。
//
// 已逆向确认的 WLOC 响应结构 (protobuf):
//   field 1 (varint, wire type 0) = 纬度, 编码为 round(latitude * 1e8) (int32/int64)
//   field 2 (varint, wire type 0) = 经度, 编码为 round(longitude * 1e8)
//   field 3 (varint, wire type 0) = 精度 (米), 默认 25
//   其余字段原样透传。若响应顶层缺 field 1 或 field 2, 则不改写 (原样返回)。

// ---- 底层原语 (与 wloc.js 行为一致) ----

// 读 varint: 返回 [value, nextPos]
function readVarint(buf, pos) {
  let a = 0, r = 1, n = 0;
  for (; pos < buf.length; ) {
    const i = 255 & buf[pos++];
    if (n < 56) a += (127 & i) * r;
    if (!(128 & i)) return [a, pos];
    r *= 128;
    n += 7;
    if (n >= 70) throw new Error("varint too long at " + pos);
  }
  throw new Error("truncated varint");
}

// 写 varint: 返回 number[] (字节)
function writeVarint(v) {
  let t = Math.floor(v);
  if (t >= 0) {
    const out = [];
    for (; t >= 128; ) { out.push(t % 128 | 128); t = Math.floor(t / 128); }
    out.push(t);
    return out;
  }
  // 负数: 64-bit 补码
  const a = [0, 0, 0, 0, 0, 0, 0, 0];
  let rem = -t;
  for (let i = 0; i < 8; i++) { a[i] = 255 & rem; rem = Math.floor(rem / 256); }
  let carry = 1;
  for (let i = 0; i < 8; i++) {
    const x = (255 & ~a[i]) + carry;
    a[i] = 255 & x;
    carry = x >> 8;
  }
  const out = [];
  for (let i = 0; i < 10; i++) {
    let b = 0;
    for (let j = 0; j < 7; j++) {
      const bit = 7 * i + j;
      if (bit < 64) b |= ((a[bit >> 3] >> (7 & bit)) & 1) << j;
    }
    if (i < 9) b |= 128;
    out.push(b);
  }
  return out;
}

// 合并字节数组 -> Uint8Array
function concatBytes(arrs) {
  let total = 0;
  for (const a of arrs) total += a.length;
  const out = new Uint8Array(total);
  let off = 0;
  for (const a of arrs) { out.set(a, off); off += a.length; }
  return out;
}

// 解析整个 protobuf 消息为字段列表
// 每个字段: { fieldNo, wireType, value, raw }
//   value: wireType 0 -> 整数; 其它 -> Uint8Array (原始字节)
//   raw:   该字段完整原始字节 (tag + value)
function parseProtobuf(buf) {
  const fields = [];
  let pos = 0;
  while (pos < buf.length) {
    const start = pos;
    const [key, p1] = readVarint(buf, pos);
    pos = p1;
    const fieldNo = Math.floor(key / 8);
    const wireType = key & 7;
    if (fieldNo === 0) throw new Error("invalid protobuf field 0 at " + start);
    let value;
    if (wireType === 0) {
      const [v, p2] = readVarint(buf, pos);
      value = v; pos = p2;
    } else if (wireType === 1) {
      value = buf.slice(pos, pos + 8); pos += 8;
    } else if (wireType === 2) {
      const [len, p2] = readVarint(buf, pos); pos = p2;
      value = buf.slice(pos, pos + len); pos += len;
    } else if (wireType === 5) {
      value = buf.slice(pos, pos + 4); pos += 4;
    } else {
      throw new Error("unsupported wire type " + wireType);
    }
    fields.push({ fieldNo, wireType, value, raw: buf.slice(start, pos) });
  }
  return fields;
}

// 编码一个字段: 返回 Uint8Array
function encodeField(fieldNo, wireType, value) {
  const tag = writeVarint(8 * fieldNo + wireType);
  if (wireType === 0) return concatBytes([tag, writeVarint(value)]);
  if (wireType === 1 || wireType === 5) return concatBytes([tag, value]);
  if (wireType === 2) return concatBytes([tag, writeVarint(value.length), value]);
  throw new Error("cannot encode wire type " + wireType);
}

// ---- 核心: 改写 WLOC 响应坐标 ----

// respBuf: 原始 WLOC 响应 (Uint8Array / ArrayBuffer / number[])
// target:  { latitude, longitude, accuracy? }  (accuracy 默认 25)
// stats:   可选 { locations } 计数对象
// 返回: 改写后的 protobuf 字节 (Uint8Array); 若无可改写字段则原样返回
function patchWloc(respBuf, target, stats) {
  let buf = respBuf;
  if (buf instanceof ArrayBuffer) buf = new Uint8Array(buf);
  else if (Array.isArray(buf)) buf = Uint8Array.from(buf);

  const accuracy = (target.accuracy != null) ? target.accuracy : 25;
  const fields = parseProtobuf(buf);

  let hasLat = false, hasLon = false;
  for (const f of fields) {
    if (f.fieldNo === 1 && f.wireType === 0) hasLat = true;
    if (f.fieldNo === 2 && f.wireType === 0) hasLon = true;
  }
  if (!hasLat || !hasLon) return buf; // 非坐标响应, 透传

  const out = [];
  for (const f of fields) {
    if (f.fieldNo === 1 && f.wireType === 0)
      out.push(encodeField(1, 0, Math.round(1e8 * target.latitude)));
    else if (f.fieldNo === 2 && f.wireType === 0)
      out.push(encodeField(2, 0, Math.round(1e8 * target.longitude)));
    else if (f.fieldNo === 3 && f.wireType === 0)
      out.push(encodeField(3, 0, accuracy));
    else
      out.push(f.raw);
  }
  if (stats) stats.locations = (stats.locations || 0) + 1;
  return concatBytes(out);
}

// 便于 Node 测试 / 复用
if (typeof module !== "undefined" && module.exports) {
  module.exports = { readVarint, writeVarint, parseProtobuf, encodeField, patchWloc, concatBytes };
}
