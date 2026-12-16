/*
 * Minimal self-contained QR Code SVG generator (ISO/IEC 18004, Byte mode, ECC Level L, Versions 1..8)
 * Works 100% offline with zero external dependencies.
 */
(function (global) {
  "use strict";

  // Version parameters for Error Correction Level L (versions 1..8, up to 192 bytes).
  const VERSIONS = [
    null,
    { size: 21, total: 26, ecPerBlock: 7, blocks: [1, 19], align: [] },
    { size: 25, total: 44, ecPerBlock: 10, blocks: [1, 34], align: [6, 18] },
    { size: 29, total: 70, ecPerBlock: 15, blocks: [1, 55], align: [6, 22] },
    { size: 33, total: 100, ecPerBlock: 20, blocks: [1, 80], align: [6, 26] },
    { size: 37, total: 134, ecPerBlock: 26, blocks: [1, 108], align: [6, 30] },
    { size: 41, total: 172, ecPerBlock: 18, blocks: [2, 68], align: [6, 34] },
    { size: 45, total: 196, ecPerBlock: 20, blocks: [2, 78], align: [6, 22, 38] },
    { size: 49, total: 242, ecPerBlock: 24, blocks: [2, 97], align: [6, 24, 42] },
  ];

  // GF(256) log/exp tables with primitive polynomial 0x11D.
  const GF_EXP = new Uint8Array(512);
  const GF_LOG = new Uint8Array(256);
  (function initGF() {
    let x = 1;
    for (let i = 0; i < 255; i++) {
      GF_EXP[i] = x;
      GF_LOG[x] = i;
      x <<= 1;
      if (x & 0x100) x ^= 0x11d;
    }
    for (let i = 255; i < 512; i++) GF_EXP[i] = GF_EXP[i - 255];
  })();

  function gfMul(a, b) {
    if (a === 0 || b === 0) return 0;
    return GF_EXP[GF_LOG[a] + GF_LOG[b]];
  }

  function rsGeneratorPoly(degree) {
    let poly = [1];
    for (let i = 0; i < degree; i++) {
      const next = new Array(poly.length + 1).fill(0);
      const factor = GF_EXP[i];
      for (let j = 0; j < poly.length; j++) {
        next[j] ^= poly[j];
        next[j + 1] ^= gfMul(poly[j], factor);
      }
      poly = next;
    }
    return poly;
  }

  function rsCompute(data, ecLen) {
    const gen = rsGeneratorPoly(ecLen);
    const buf = new Uint8Array(data.length + ecLen);
    buf.set(data);
    for (let i = 0; i < data.length; i++) {
      const coef = buf[i];
      if (coef !== 0) {
        for (let j = 1; j < gen.length; j++) {
          buf[i + j] ^= gfMul(gen[j], coef);
        }
      }
    }
    return buf.slice(data.length);
  }

  function encodeUTF8(str) {
    if (typeof TextEncoder !== "undefined") {
      return Array.from(new TextEncoder().encode(str));
    }
    const out = [];
    for (let i = 0; i < str.length; i++) out.push(str.charCodeAt(i) & 0xff);
    return out;
  }

  function pickVersion(byteLen) {
    for (let v = 1; v < VERSIONS.length; v++) {
      const cap = VERSIONS[v].blocks[0] * VERSIONS[v].blocks[1];
      // 4 bits mode + 8 bits len + bytes*8 + up to 4 bits terminator
      if (byteLen + 2 <= cap) return v;
    }
    return -1;
  }

  function buildCodewords(bytes, ver) {
    const info = VERSIONS[ver];
    const numBlocks = info.blocks[0];
    const dataPerBlock = info.blocks[1];
    const totalData = numBlocks * dataPerBlock;

    const bits = [];
    const pushBits = (val, len) => {
      for (let i = len - 1; i >= 0; i--) bits.push((val >> i) & 1);
    };

    // Byte mode indicator = 0100
    pushBits(0b0100, 4);
    pushBits(bytes.length, 8);
    for (const b of bytes) pushBits(b, 8);

    // Terminator (up to 4 zeros)
    const maxBits = totalData * 8;
    const term = Math.min(4, maxBits - bits.length);
    for (let i = 0; i < term; i++) bits.push(0);
    while (bits.length % 8 !== 0) bits.push(0);

    const data = [];
    for (let i = 0; i < bits.length; i += 8) {
      let val = 0;
      for (let j = 0; j < 8; j++) val = (val << 1) | bits[i + j];
      data.push(val);
    }

    const padBytes = [0xec, 0x11];
    let padIdx = 0;
    while (data.length < totalData) {
      data.push(padBytes[padIdx % 2]);
      padIdx++;
    }

    const dataBlocks = [];
    const ecBlocks = [];
    for (let b = 0; b < numBlocks; b++) {
      const slice = data.slice(b * dataPerBlock, (b + 1) * dataPerBlock);
      dataBlocks.push(slice);
      ecBlocks.push(Array.from(rsCompute(slice, info.ecPerBlock)));
    }

    const finalCodewords = [];
    for (let i = 0; i < dataPerBlock; i++) {
      for (let b = 0; b < numBlocks; b++) finalCodewords.push(dataBlocks[b][i]);
    }
    for (let i = 0; i < info.ecPerBlock; i++) {
      for (let b = 0; b < numBlocks; b++) finalCodewords.push(ecBlocks[b][i]);
    }
    return finalCodewords;
  }

  function makeMatrix(ver) {
    const info = VERSIONS[ver];
    const n = info.size;
    const grid = Array.from({ length: n }, () => new Int8Array(n)); // 0 empty, 1 dark, -1 light
    const isFunc = Array.from({ length: n }, () => new Uint8Array(n));

    const setFunc = (r, c, dark) => {
      if (r < 0 || c < 0 || r >= n || c >= n) return;
      grid[r][c] = dark ? 1 : -1;
      isFunc[r][c] = 1;
    };

    const drawFinder = (tr, tc) => {
      for (let dr = -1; dr <= 7; dr++) {
        for (let dc = -1; dc <= 7; dc++) {
          const r = tr + dr;
          const c = tc + dc;
          if (r < 0 || c < 0 || r >= n || c >= n) continue;
          const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6;
          const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6;
          const inCenter = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4;
          setFunc(r, c, inOuter && (onBorder || inCenter));
        }
      }
    };

    drawFinder(0, 0);
    drawFinder(0, n - 7);
    drawFinder(n - 7, 0);

    // Timing patterns
    for (let i = 8; i < n - 8; i++) {
      setFunc(6, i, i % 2 === 0);
      setFunc(i, 6, i % 2 === 0);
    }

    // Alignment patterns
    const align = info.align;
    for (let i = 0; i < align.length; i++) {
      for (let j = 0; j < align.length; j++) {
        const cr = align[i];
        const cc = align[j];
        if ((i === 0 && j === 0) || (i === 0 && j === align.length - 1) || (i === align.length - 1 && j === 0)) {
          continue;
        }
        for (let dr = -2; dr <= 2; dr++) {
          for (let dc = -2; dc <= 2; dc++) {
            const dark = Math.max(Math.abs(dr), Math.abs(dc)) !== 1;
            setFunc(cr + dr, cc + dc, dark);
          }
        }
      }
    }

    // Reserve format info cells & dark module
    for (let i = 0; i <= 8; i++) {
      if (i !== 6) {
        setFunc(8, i, false);
        setFunc(i, 8, false);
      }
    }
    for (let i = n - 8; i < n; i++) {
      setFunc(8, i, false);
      setFunc(i, 8, false);
    }
    setFunc(4 * ver + 9, 8, true);

    // Version info for version >= 7
    if (ver >= 7) {
      let rem = ver;
      for (let i = 0; i < 12; i++) rem = (rem << 1) ^ ((rem >> 11) * 0x1f25);
      const vbits = (ver << 12) | rem;
      for (let i = 0; i < 18; i++) {
        const dark = ((vbits >> i) & 1) === 1;
        const a = Math.floor(i / 3);
        const b = n - 11 + (i % 3);
        setFunc(a, b, dark);
        setFunc(b, a, dark);
      }
    }

    return { n, grid, isFunc };
  }

  function placeData(mat, codewords) {
    const { n, grid, isFunc } = mat;
    let bitIdx = 0;
    const totalBits = codewords.length * 8;
    let upward = true;

    for (let col = n - 1; col >= 1; col -= 2) {
      if (col === 6) col--;
      for (let step = 0; step < n; step++) {
        const row = upward ? n - 1 - step : step;
        for (let dx = 0; dx < 2; dx++) {
          const c = col - dx;
          if (isFunc[row][c]) continue;
          let dark = false;
          if (bitIdx < totalBits) {
            const byteVal = codewords[bitIdx >> 3];
            dark = ((byteVal >> (7 - (bitIdx & 7))) & 1) === 1;
            bitIdx++;
          }
          // Apply mask 0: (row + col) % 2 === 0
          if ((row + c) % 2 === 0) dark = !dark;
          grid[row][c] = dark ? 1 : -1;
        }
      }
      upward = !upward;
    }

    // Format info for ECC Level L (01) and Mask 0 (000) -> data = 01000
    // Precomputed BCH(15,5) + XOR 0x5412 => 0x77C4 (111011111000100)
    const fmt = 0x77c4;
    const bit = (i) => ((fmt >> i) & 1) === 1;

    for (let i = 0; i <= 5; i++) grid[8][i] = bit(14 - i) ? 1 : -1;
    grid[8][7] = bit(8) ? 1 : -1;
    grid[8][8] = bit(7) ? 1 : -1;
    grid[7][8] = bit(6) ? 1 : -1;
    for (let i = 9; i < 15; i++) grid[14 - i][8] = bit(14 - i) ? 1 : -1;

    for (let i = 0; i < 8; i++) grid[8][n - 1 - i] = bit(i) ? 1 : -1;
    for (let i = 8; i < 15; i++) grid[n - 15 + i][8] = bit(i) ? 1 : -1;
  }

  function renderQRCodeSVG(text, pixelSize) {
    const bytes = encodeUTF8(String(text || ""));
    const ver = pickVersion(bytes.length);
    if (ver < 0) {
      return '<div style="font-size:12px;color:#64748b;padding:12px;">URL too long for QR</div>';
    }
    const codewords = buildCodewords(bytes, ver);
    const mat = makeMatrix(ver);
    placeData(mat, codewords);

    const n = mat.n;
    const quiet = 3;
    const full = n + quiet * 2;
    const size = pixelSize || 156;
    let d = "";
    for (let r = 0; r < n; r++) {
      for (let c = 0; c < n; c++) {
        if (mat.grid[r][c] === 1) {
          d += `M${c + quiet},${r + quiet}h1v1h-1z`;
        }
      }
    }
    return (
      `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 ${full} ${full}" shape-rendering="crispEdges" role="img" aria-label="QR Code">` +
      `<rect width="${full}" height="${full}" fill="#ffffff"/>` +
      `<path d="${d}" fill="#0f172a"/>` +
      `</svg>`
    );
  }

  global.EasyQR = { renderSVG: renderQRCodeSVG };
})(window);
