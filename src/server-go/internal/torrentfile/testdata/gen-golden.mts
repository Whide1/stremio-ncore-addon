// Generates golden.json for torrentfile from the real JS library.
// Usage (from repo root):
//   node --import tsx/esm src/server-go/internal/torrentfile/testdata/gen-golden.mts
import * as parseTorrentFile from '@ctrl/torrent-file';
import fs from 'node:fs';
import path from 'node:path';

const dir = import.meta.dirname;
const out: Record<string, unknown> = {};
for (const file of ['mentalist.torrent', 'one-battle.torrent']) {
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
