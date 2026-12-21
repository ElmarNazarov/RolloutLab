import { Client } from 'pg';

export const VERSION = 'v1';

// One connection per request: the lab terminates sessions when it restores snapshots, so a pooled
// connection could fail a request that a fresh one serves.
export async function withClient<T>(fn: (c: Client) => Promise<T>): Promise<T> {
  const c = new Client({ connectionString: process.env.DATABASE_URL });
  await c.connect();
  try {
    return await fn(c);
  } finally {
    await c.end();
  }
}
