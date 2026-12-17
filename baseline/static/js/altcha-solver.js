// TamaBox ALTCHA v1 解题器：单块 SHA-256，纯同步 JS。
// 换成它是因为 ALTCHA 官方 widget 在 Worker 建不出来时（旧 WebView / CSP 回退）
// 既不报错也不返回，表现为「正在验证」永久卡死。
(function (global) {
  'use strict'

  var K = new Int32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
  ])

  var buf = new Uint8Array(64)
  var w = new Int32Array(64)
  var HEX = '0123456789abcdef'

  function rotr(x, n) {
    return (x >>> n) | (x << (32 - n))
  }

  // buf 前 len 字节已填好，返回 hex 摘要。要求 len <= 55（单块）。
  function digest(len) {
    buf[len] = 0x80
    buf.fill(0, len + 1, 60)
    var bitLen = len * 8
    buf[60] = (bitLen >>> 24) & 0xff
    buf[61] = (bitLen >>> 16) & 0xff
    buf[62] = (bitLen >>> 8) & 0xff
    buf[63] = bitLen & 0xff

    var i, j
    for (i = 0; i < 16; i++) {
      j = i * 4
      w[i] = (buf[j] << 24) | (buf[j + 1] << 16) | (buf[j + 2] << 8) | buf[j + 3]
    }
    for (i = 16; i < 64; i++) {
      var x = w[i - 15]
      var y = w[i - 2]
      w[i] = (w[i - 16] + (rotr(x, 7) ^ rotr(x, 18) ^ (x >>> 3)) + w[i - 7] +
        (rotr(y, 17) ^ rotr(y, 19) ^ (y >>> 10))) | 0
    }

    var a = 0x6a09e667, b = 0xbb67ae85, c = 0x3c6ef372, d = 0xa54ff53a
    var e = 0x510e527f, f = 0x9b05688c, g = 0x1f83d9ab, h = 0x5be0cd19

    for (i = 0; i < 64; i++) {
      var t1 = (h + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + K[i] + w[i]) | 0
      var t2 = ((rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c))) | 0
      h = g; g = f; f = e
      e = (d + t1) | 0
      d = c; c = b; b = a
      a = (t1 + t2) | 0
    }

    var out = [
      (a + 0x6a09e667) | 0, (b + 0xbb67ae85) | 0, (c + 0x3c6ef372) | 0, (d + 0xa54ff53a) | 0,
      (e + 0x510e527f) | 0, (f + 0x9b05688c) | 0, (g + 0x1f83d9ab) | 0, (h + 0x5be0cd19) | 0,
    ]
    var s = ''
    for (i = 0; i < 8; i++) {
      var v = out[i] >>> 0
      s += HEX[(v >>> 28) & 15] + HEX[(v >>> 24) & 15] + HEX[(v >>> 20) & 15] + HEX[(v >>> 16) & 15] +
        HEX[(v >>> 12) & 15] + HEX[(v >>> 8) & 15] + HEX[(v >>> 4) & 15] + HEX[v & 15]
    }
    buf[len] = 0
    return s
  }

  // 暴力搜索 sha256(salt + number) == challenge，返回 number；失败返回 -1。
  function solve(ch) {
    var salt = String(ch.salt || '')
    var target = String(ch.challenge || '').toLowerCase()
    var max = ch.maxNumber > 0 ? ch.maxNumber : 50000
    var saltLen = salt.length
    // 单块上限 55 字节；数字最多 10 位，留够余量。
    if (!saltLen || saltLen + 11 > 55 || !target) return -1

    var codes = new Uint8Array(saltLen)
    for (var i = 0; i < saltLen; i++) codes[i] = salt.charCodeAt(i) & 0xff

    for (var n = 0; n <= max; n++) {
      buf.fill(0, 0, saltLen)
      for (var j = 0; j < saltLen; j++) buf[j] = codes[j]

      var t = n
      var digits = 1
      while (t >= 10) { t = (t / 10) | 0; digits++ }
      var pos = saltLen + digits - 1
      t = n
      do { buf[pos--] = 48 + (t % 10); t = (t / 10) | 0 } while (t > 0)

      if (digest(saltLen + digits) === target) return n
    }
    return -1
  }

  function payload(ch, number) {
    return btoa(unescape(encodeURIComponent(JSON.stringify({
      algorithm: ch.algorithm,
      challenge: ch.challenge,
      number: number,
      salt: ch.salt,
      signature: ch.signature,
    }))))
  }

  global.tbAltcha = { solve: solve, payload: payload }
})(window)
