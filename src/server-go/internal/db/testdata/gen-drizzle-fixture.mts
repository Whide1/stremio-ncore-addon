// Generates the fixture database used by the Go server tests, using the real
// TS stack (Drizzle migrations + schema, bcryptjs, TS session id logic).
// Usage (from repo root):
//   node --import tsx/esm src/server-go/internal/db/testdata/gen-drizzle-fixture.mts <out.db>
import { sha256 } from '@oslojs/crypto/sha2';
import { encodeHexLowerCase } from '@oslojs/encoding';
import bcrypt from 'bcryptjs';
import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import fs from 'node:fs';
import path from 'node:path';

import {
  configurationTable,
  sessionsTable,
  usersTable,
} from '../../../../server/db/schema';

const out = process.argv[2];
if (!out) {
  console.error('usage: gen-drizzle-fixture.mts <out.db>');
  process.exit(1);
}
const outPath = path.resolve(out);
for (const suffix of ['', '-wal', '-shm', '-journal']) {
  fs.rmSync(outPath + suffix, { force: true });
}

const sqlite = new Database(outPath);
sqlite.pragma('foreign_keys = ON');
const db = drizzle({ client: sqlite });
migrate(db, { migrationsFolder: path.resolve('src/server/db/migrations') });

const users = [
  {
    username: 'admin',
    passwordHash: bcrypt.hashSync('admin-pass', 10),
    role: 'admin' as const,
    preferred_resolutions: ['720P', '1080P'] as ('720P' | '1080P')[],
    preferred_language: 'hu' as const,
    token: 'adminapitoken0000000000000000000',
    token_rotated_at: new Date(),
  },
  {
    username: 'alice',
    passwordHash: bcrypt.hashSync('alice-pass', 10),
    role: 'user' as const,
    preferred_resolutions: ['2160P'] as '2160P'[],
    preferred_language: 'en' as const,
    token: 'aliceapitoken0000000000000000000',
    token_rotated_at: new Date(),
  },
];
const inserted = db.insert(usersTable).values(users).returning().all();
const alice = inserted.find((u) => u.username === 'alice')!;

db.insert(configurationTable)
  .values({
    localIp: '192.168.1.10',
    remoteUrl: null,
    deleteAfterHitnrun: true,
    deleteAfterHitnrunCron: '0 3 * * *',
    downloadTarget: 'local',
    torboxApiKey: null,
  })
  .run();

const sessionToken = 'alicesessiontoken000000000000000';
db.insert(sessionsTable)
  .values({
    id: encodeHexLowerCase(sha256(new TextEncoder().encode(sessionToken))),
    userId: alice.id,
    expiresAt: new Date('2099-01-01T00:00:00Z'),
  })
  .run();

sqlite.pragma('journal_mode = DELETE');
sqlite.close();
