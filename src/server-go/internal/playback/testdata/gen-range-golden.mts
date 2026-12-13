// Generates range-golden.json for playback.ParseRange from the TS server's
// parseRangeHeader, which runs the real range-parser parse + combineRanges.
// Usage (from repo root):
//   node --import tsx/esm src/server-go/internal/playback/testdata/gen-range-golden.mts
import { HTTPException } from 'hono/http-exception';
import fs from 'node:fs';
import path from 'node:path';

import { parseRangeHeader } from '../../../../server/utils/parse-range-header.ts';

const dir = import.meta.dirname;

const cases: [string, number][] = [
  ['', 1000],
  ['bytes=0-', 1000],
  ['bytes=100-199', 1000],
  ['bytes=-500', 1000],
  ['bytes=500-', 1000],
  ['bytes=0-0,5-9', 1000],
  ['bytes=5000-', 1000],
  ['bytes=abc', 1000],
  ['items=0-1', 1000],
  ['BYTES=0-1', 1000],
  ['bytes', 1000],
  ['bytes=', 1000],
  ['bytes=,', 1000],
  ['bytes=-', 1000],
  ['bytes=-0', 1000],
  ['bytes=200-100', 1000],
  ['bytes=0-2000', 1000],
  ['bytes=-2000', 1000],
  ['bytes=999-999', 1000],
  ['bytes=1000-1000', 1000],
  ['bytes=5000-6000', 1000],
  ['bytes=5-9,0-4', 1000],
  ['bytes=10-20,0-4', 1000],
  ['bytes=0-4,6-9,5-5', 1000],
  ['bytes=0-1,abc', 1000],
  ['bytes=5000-,0-1', 1000],
  ['bytes=5000-,6000-', 1000],
  ['bytes= 0-1 , 3-4 ', 1000],
  ['bytes=\t0-1\t', 1000],
  ['bytes=0 -1', 1000],
  ['bytes=1-2-3', 1000],
  ['bytes=+1-2', 1000],
  ['bytes=0-99999999999999999999', 1000],
  ['bytes=99999999999999999999-', 1000],
  ['bytes=-99999999999999999999', 1000],
  ['bytes=9223372036854775807-', 1000],
  ['bytes=0-9223372036854775807', 1000],
  ['bytes=-9223372036854775807', 1000],
  ['bytes=9223372036854775807-9223372036854775807', 1000],
  ['bytes=9223372036854775807-,100-199', 1000],
  ['bytes=100-199,0-9223372036854775807', 1000],
  ['bytes=-9223372036854775807,5-9', 1000],
  ['bytes=9223372036854775807-', 5000000000],
  ['bytes=-9223372036854775807', 5000000000],
  ['bytes=9223372036854775808-', 1000],
  ['bytes=0-9223372036854775808', 1000],
  ['bytes=-9223372036854775808', 1000],
  ['bytes=9223372036854775808-9223372036854775808', 1000],
  ['bytes=9223372036854775808-,100-199', 1000],
  ['bytes=100-199,0-9223372036854775808', 1000],
  ['bytes=-9223372036854775808,5-9', 1000],
  ['bytes=9223372036854775808-', 5000000000],
  ['bytes=-9223372036854775808', 5000000000],
  ['bytes=10000000000000000000-', 1000],
  ['bytes=0-10000000000000000000', 1000],
  ['bytes=-10000000000000000000', 1000],
  ['bytes=10000000000000000000-10000000000000000000', 1000],
  ['bytes=10000000000000000000-,100-199', 1000],
  ['bytes=100-199,0-10000000000000000000', 1000],
  ['bytes=-10000000000000000000,5-9', 1000],
  ['bytes=10000000000000000000-', 5000000000],
  ['bytes=-10000000000000000000', 5000000000],
  ['bytes=18446744073709551617-', 1000],
  ['bytes=0-18446744073709551617', 1000],
  ['bytes=-18446744073709551617', 1000],
  ['bytes=18446744073709551617-18446744073709551617', 1000],
  ['bytes=18446744073709551617-,100-199', 1000],
  ['bytes=100-199,0-18446744073709551617', 1000],
  ['bytes=-18446744073709551617,5-9', 1000],
  ['bytes=18446744073709551617-', 5000000000],
  ['bytes=-18446744073709551617', 5000000000],
  ['bytes=1e3-', 1000],
  ['bytes=0x10-', 1000],
  ['bytes=0-1e3', 1000],
  ['bytes=0-', 0],
  ['bytes=-5', 0],
  ['bytes=-0', 0],
  ['', 0],
  ['bytes=4294967296-', 5000000000],
  ['bytes=-1', 5000000000],
];

type Result =
  | { header: string; size: number; start: number; end: number }
  | { header: string; size: number; status: number; message: string; contentRange: string };

const out: Result[] = [];
for (const [header, size] of cases) {
  try {
    const { start, end } = parseRangeHeader(header === '' ? undefined : header, size);
    out.push({ header, size, start, end });
  } catch (error) {
    if (!(error instanceof HTTPException)) throw error;
    const res = error.getResponse();
    out.push({
      header,
      size,
      status: res.status,
      message: await res.text(),
      contentRange: res.headers.get('Content-Range') ?? '',
    });
  }
}
fs.writeFileSync(path.join(dir, 'range-golden.json'), JSON.stringify(out, null, 2) + '\n');
console.log(`wrote ${out.length} cases`);
