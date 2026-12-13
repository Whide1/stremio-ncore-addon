// Generates golden.json for the videoname port from the real JS library.
// Usage (from repo root):
//   node --import tsx/esm src/server-go/internal/videoname/testdata/gen-golden.mts
import { filenameParse, parseResolution } from '@ctrl/video-filename-parser';
import fs from 'node:fs';
import path from 'node:path';

const dir = import.meta.dirname;
const names = fs
  .readFileSync(path.join(dir, 'corpus.txt'), 'utf8')
  .split(/\r?\n/)
  .filter((line) => line.trim() !== '' && !line.startsWith('#'));

const records = names.map((name) => {
  const parsed = filenameParse(name, true) as unknown as {
    seasons?: number[];
    episodeNumbers?: number[];
    fullSeason?: boolean;
  };
  return {
    name,
    resolution: parseResolution(name).resolution ?? null,
    season:
      parsed.seasons === undefined
        ? null
        : {
            seasons: parsed.seasons,
            episodeNumbers: parsed.episodeNumbers ?? [],
            fullSeason: parsed.fullSeason ?? false,
          },
  };
});

fs.writeFileSync(path.join(dir, 'golden.json'), JSON.stringify(records, null, 2) + '\n');
console.log(`wrote ${records.length} records`);
