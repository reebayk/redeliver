import { existsSync } from 'node:fs';
import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import fastifyStatic from '@fastify/static';
import pg from 'pg';
import { buildApp } from './app.js';

const { DATABASE_URL, WEBHOOK_SECRET, EFFECT_URL, HANDLER_MODE = 'buggy', PORT = '3000' } = process.env;
if (!DATABASE_URL || !WEBHOOK_SECRET) throw new Error('Set DATABASE_URL and WEBHOOK_SECRET');
if (HANDLER_MODE !== 'buggy') throw new Error('Only HANDLER_MODE=buggy exists until task T3.3');

const db = new pg.Pool({ connectionString: DATABASE_URL });
await db.query(await readFile(new URL('../migrations/001_init.sql', import.meta.url), 'utf8'));

const app = buildApp(db, { secret: WEBHOOK_SECRET, effectUrl: EFFECT_URL || undefined, selfUrl: `http://127.0.0.1:${PORT}` });
const web = fileURLToPath(new URL('../../web/dist', import.meta.url));
if (existsSync(web)) await app.register(fastifyStatic, { root: web });
await app.listen({ host: '0.0.0.0', port: Number(PORT) });
