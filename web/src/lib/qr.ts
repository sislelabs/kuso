// A QR encoder for short strings (an otpauth link): byte mode, error
// correction M, versions 1 to 10 (up to 213 bytes).

interface VersionSpec {
  ec: number; // error correction codewords per block
  blocks: readonly number[]; // data codewords per block
  align: readonly number[];
}

const rep = (n: number, k: number): number[] => Array.from({ length: n }, () => k);

const VERSIONS: readonly VersionSpec[] = [
  { ec: 10, blocks: [16], align: [] },
  { ec: 16, blocks: [28], align: [6, 18] },
  { ec: 26, blocks: [44], align: [6, 22] },
  { ec: 18, blocks: rep(2, 32), align: [6, 26] },
  { ec: 24, blocks: rep(2, 43), align: [6, 30] },
  { ec: 16, blocks: rep(4, 27), align: [6, 34] },
  { ec: 18, blocks: rep(4, 31), align: [6, 22, 38] },
  { ec: 22, blocks: [...rep(2, 38), ...rep(2, 39)], align: [6, 24, 42] },
  { ec: 22, blocks: [...rep(3, 36), ...rep(2, 37)], align: [6, 26, 46] },
  { ec: 26, blocks: [...rep(4, 43), 44], align: [6, 28, 50] },
];

const EXP = new Uint8Array(512);
const LOG = new Uint8Array(256);
for (let i = 0, x = 1; i < 255; i++) {
  EXP[i] = x;
  EXP[i + 255] = x;
  LOG[x] = i;
  x <<= 1;
  if (x & 0x100) x ^= 0x11d;
}
const mul = (a: number, b: number) => (a && b ? EXP[LOG[a] + LOG[b]] : 0);

// reedSolomon is the n error correction codewords of data.
function reedSolomon(data: readonly number[], n: number): number[] {
  let gen = [1];
  for (let i = 0; i < n; i++) {
    const next = new Array<number>(gen.length + 1).fill(0);
    gen.forEach((g, j) => {
      next[j] ^= g;
      next[j + 1] ^= mul(g, EXP[i]);
    });
    gen = next;
  }
  const rem = [...data, ...new Array<number>(n).fill(0)];
  for (let i = 0; i < data.length; i++) {
    const f = rem[i];
    if (f) gen.forEach((g, j) => (rem[i + j] ^= mul(g, f)));
  }
  return rem.slice(data.length);
}

function codewords(bytes: Uint8Array, version: number): number[] {
  const { ec, blocks } = VERSIONS[version - 1];
  const total = blocks.reduce((a, b) => a + b, 0);
  const bits: number[] = [];
  const put = (v: number, n: number) => {
    for (let i = n - 1; i >= 0; i--) bits.push((v >> i) & 1);
  };
  put(4, 4);
  put(bytes.length, version < 10 ? 8 : 16);
  bytes.forEach((b) => put(b, 8));
  put(0, Math.min(4, total * 8 - bits.length));
  while (bits.length % 8) bits.push(0);
  const data: number[] = [];
  for (let i = 0; i < bits.length; i += 8) data.push(bits.slice(i, i + 8).reduce((a, b) => (a << 1) | b, 0));
  for (let pad = 0xec; data.length < total; pad ^= 0xec ^ 0x11) data.push(pad);

  let at = 0;
  const parts = blocks.map((n) => data.slice(at, (at += n)));
  const checks = parts.map((p) => reedSolomon(p, ec));
  const out: number[] = [];
  const longest = Math.max(...blocks);
  for (let i = 0; i < longest; i++) for (const p of parts) if (i < p.length) out.push(p[i]);
  for (let i = 0; i < ec; i++) for (const c of checks) out.push(c[i]);
  return out;
}

const MASKS: readonly ((r: number, c: number) => boolean)[] = [
  (r, c) => (r + c) % 2 === 0,
  (r) => r % 2 === 0,
  (_r, c) => c % 3 === 0,
  (r, c) => (r + c) % 3 === 0,
  (r, c) => (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0,
  (r, c) => ((r * c) % 2) + ((r * c) % 3) === 0,
  (r, c) => (((r * c) % 2) + ((r * c) % 3)) % 2 === 0,
  (r, c) => (((r + c) % 2) + ((r * c) % 3)) % 2 === 0,
];

function bch(value: number, shift: number, poly: number): number {
  const width = 32 - Math.clz32(poly);
  let d = value << shift;
  while (32 - Math.clz32(d) >= width) d ^= poly << (32 - Math.clz32(d) - width);
  return (value << shift) | d;
}

// qrMatrix encodes text as a square of dark modules; null when it doesn't
// fit version 10.
export function qrMatrix(text: string): boolean[][] | null {
  const bytes = new TextEncoder().encode(text);
  const version =
    VERSIONS.findIndex((v, i) => bytes.length + (i + 1 < 10 ? 2 : 3) <= v.blocks.reduce((a, b) => a + b, 0)) + 1;
  if (version === 0) return null;
  const size = version * 4 + 17;
  const dark: boolean[][] = Array.from({ length: size }, () => new Array<boolean>(size).fill(false));
  const fixed: boolean[][] = Array.from({ length: size }, () => new Array<boolean>(size).fill(false));
  const set = (r: number, c: number, on: boolean) => {
    if (r < 0 || c < 0 || r >= size || c >= size) return;
    dark[r][c] = on;
    fixed[r][c] = true;
  };

  for (const [fr, fc] of [
    [0, 0],
    [0, size - 7],
    [size - 7, 0],
  ]) {
    for (let r = -1; r <= 7; r++) {
      for (let c = -1; c <= 7; c++) {
        const ring = Math.max(Math.abs(r - 3), Math.abs(c - 3));
        set(fr + r, fc + c, ring !== 2 && ring <= 3);
      }
    }
  }
  for (let i = 8; i < size - 8; i++) {
    set(6, i, i % 2 === 0);
    set(i, 6, i % 2 === 0);
  }
  const { align } = VERSIONS[version - 1];
  for (const ar of align) {
    for (const ac of align) {
      if (fixed[ar][ac] && !(ar === 6 || ac === 6)) continue;
      if ((ar === 6 && ac === 6) || (ar === 6 && ac === size - 7) || (ar === size - 7 && ac === 6)) continue;
      for (let r = -2; r <= 2; r++) {
        for (let c = -2; c <= 2; c++) set(ar + r, ac + c, Math.max(Math.abs(r), Math.abs(c)) !== 1);
      }
    }
  }
  const setFormat = (mask: number) => {
    // Error correction M is 00.
    const f = bch(mask, 10, 0x537) ^ 0x5412;
    const bit = (i: number) => ((f >> i) & 1) === 1;
    for (let i = 0; i <= 5; i++) set(i, 8, bit(i));
    set(7, 8, bit(6));
    set(8, 8, bit(7));
    set(8, 7, bit(8));
    for (let i = 9; i < 15; i++) set(8, 14 - i, bit(i));
    for (let i = 0; i < 8; i++) set(8, size - 1 - i, bit(i));
    for (let i = 8; i < 15; i++) set(size - 15 + i, 8, bit(i));
    set(size - 8, 8, true);
  };
  setFormat(0);
  if (version >= 7) {
    const v = bch(version, 12, 0x1f25);
    for (let i = 0; i < 18; i++) {
      const on = ((v >> i) & 1) === 1;
      set(Math.floor(i / 3), size - 11 + (i % 3), on);
      set(size - 11 + (i % 3), Math.floor(i / 3), on);
    }
  }

  const stream = codewords(bytes, version).flatMap((b) => Array.from({ length: 8 }, (_, i) => ((b >> (7 - i)) & 1) === 1));
  let n = 0;
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let i = 0; i < size; i++) {
      const up = ((right + 1) & 2) === 0;
      const r = up ? size - 1 - i : i;
      for (const c of [right, right - 1]) {
        if (!fixed[r][c]) dark[r][c] = stream[n++] ?? false;
      }
    }
  }

  let best: boolean[][] | null = null;
  let bestScore = Infinity;
  MASKS.forEach((mask, m) => {
    setFormat(m);
    const out = dark.map((row, r) => row.map((d, c) => (fixed[r][c] ? d : d !== mask(r, c))));
    const score = penalty(out);
    if (score < bestScore) {
      best = out;
      bestScore = score;
    }
  });
  return best;
}

// penalty scores how hard a masked symbol is to scan: long runs, solid
// 2x2 squares and an uneven share of dark modules.
function penalty(m: boolean[][]): number {
  const size = m.length;
  let score = 0;
  let darkCount = 0;
  for (const get of [(a: number, b: number) => m[a][b], (a: number, b: number) => m[b][a]]) {
    for (let a = 0; a < size; a++) {
      let run = 1;
      for (let b = 1; b <= size; b++) {
        if (b < size && get(a, b) === get(a, b - 1)) run++;
        else {
          if (run >= 5) score += run - 2;
          run = 1;
        }
      }
    }
  }
  for (let r = 0; r < size; r++) {
    for (let c = 0; c < size; c++) {
      if (m[r][c]) darkCount++;
      if (r + 1 < size && c + 1 < size && m[r][c] === m[r][c + 1] && m[r][c] === m[r + 1][c] && m[r][c] === m[r + 1][c + 1]) {
        score += 3;
      }
    }
  }
  return score + Math.floor(Math.abs((darkCount * 100) / (size * size) - 50) / 5) * 10;
}
