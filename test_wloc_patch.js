// 验证 wloc_patch.js 的还原正确性: 构造假 WLOC 响应 -> 改写 -> 回读确认坐标变化
const { encodeField, parseProtobuf, patchWloc } = require("./wloc_patch.js");

function buildFakeWloc(lat, lon, accuracy) {
  // 顶层 field1=lat, field2=lon, field3=accuracy (varint), 再塞个无关透传字段 field9
  const parts = [
    encodeField(1, 0, Math.round(1e8 * lat)),
    encodeField(2, 0, Math.round(1e8 * lon)),
    encodeField(3, 0, accuracy),
    encodeField(9, 2, new Uint8Array([0xAA, 0xBB, 0xCC])), // 透传
  ];
  let total = 0; for (const p of parts) total += p.length;
  const out = new Uint8Array(total); let off = 0;
  for (const p of parts) { out.set(p, off); off += p.length; }
  return out;
}

function readField(fields, no) {
  const f = fields.find(x => x.fieldNo === no && x.wireType === 0);
  return f ? f.value : null;
}

// 1) 构造上海坐标
const orig = buildFakeWloc(31.2304, 121.4737, 25);
console.log("原始: lat=31.2304 lon=121.4737");

// 2) 改写成北京
const stats = {};
const patched = patchWloc(orig, { latitude: 39.9042, longitude: 116.4074 }, stats);
const pf = parseProtobuf(patched);

const gotLat = readField(pf, 1) / 1e8;
const gotLon = readField(pf, 2) / 1e8;
const gotAcc = readField(pf, 3);
const passthrough = pf.find(x => x.fieldNo === 9);

console.log("改写后: lat=%s lon=%s acc=%s", gotLat.toFixed(7), gotLon.toFixed(7), gotAcc);
console.log("透传字段 field9 值:", Array.from(passthrough.value));
console.log("stats.locations =", stats.locations);

// 3) 断言
const ok =
  Math.abs(gotLat - 39.9042) < 1e-7 &&
  Math.abs(gotLon - 116.4074) < 1e-7 &&
  gotAcc === 25 &&
  passthrough && passthrough.value[0] === 0xAA;

// 4) 反向: 把改写后的再改回上海, 验证可逆
const back = patchWloc(patched, { latitude: 31.2304, longitude: 121.4737 }, {});
const bf = parseProtobuf(back);
const okBack =
  Math.abs(readField(bf, 1) / 1e8 - 31.2304) < 1e-7 &&
  Math.abs(readField(bf, 2) / 1e8 - 121.4737) < 1e-7;

// 5) 非坐标响应不应改写
const nonLoc = encodeField(7, 0, 123);
const sameRef = patchWloc(nonLoc, { latitude: 1, longitude: 2 }, {});
const okPassthroughNonLoc = sameRef === nonLoc;

console.log("\nRESULT:",
  ok && okBack && okPassthroughNonLoc ? "PASS ✅" : "FAIL ❌");
process.exit(ok && okBack && okPassthroughNonLoc ? 0 : 1);
