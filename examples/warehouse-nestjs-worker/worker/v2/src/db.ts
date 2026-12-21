import { Client } from 'pg';

export const VERSION = 'v2';

// One connection per event: the lab terminates sessions when it restores snapshots, so a pooled
// connection could fail a write that a fresh one stores.
export async function withClient<T>(fn: (c: Client) => Promise<T>): Promise<T> {
  const c = new Client({ connectionString: process.env.DATABASE_URL });
  await c.connect();
  try {
    return await fn(c);
  } finally {
    await c.end();
  }
}
