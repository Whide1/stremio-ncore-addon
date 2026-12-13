// Generates golden.json for torrentfile from the real JS library.
// Usage (from repo root):
//   node --import tsx/esm src/server-go/internal/torrentfile/testdata/gen-golden.mts
import * as parseTorrentFile from '@ctrl/torrent-file';
import fs from 'node:fs';
import path from 'node:path';

const dir = import.meta.dirname;

// Tiny deterministic single-file torrent, bencoded by hand (sorted keys).
const bstr = (s: string) => `${Buffer.byteLength(s)}:${s}`;
const pieces = Buffer.alloc(20, 0xab);
fs.writeFileSync(
  path.join(dir, 'single-file.torrent'),
  Buffer.concat([
    Buffer.from(
      `d8:announce${bstr('http://tracker.example/announce')}4:infod6:lengthi12345e4:name${bstr('Single.File.2026.mkv')}12:piece lengthi16384e6:pieces20:`,
    ),
    pieces,
    Buffer.from('ee'),
  ]),
);
const out: Record<string, unknown> = {};
for (const file of ['mentalist.torrent', 'one-battle.torrent', 'single-file.torrent']) {
  const u8 = new Uint8Array(fs.readFileSync(path.join(dir, file)));
  const info = parseTorrentFile.info(u8);
  out[file] = {
    infoHash: parseTorrentFile.hash(u8),
    name: info.name,
    files: parseTorrentFile.files(u8).files.map((f) => ({
      name: f.name,
      path: f.path,
      length: f.length,
      offset: f.offset,
    })),
  };
}
fs.writeFileSync(path.join(dir, 'golden.json'), JSON.stringify(out, null, 2) + '\n');
console.log(`wrote ${Object.keys(out).length} records`);
