import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, '..');
const METIS_BIN = process.env.METIS_BIN || path.join(REPO_ROOT, 'dist', 'metis');

export default async function globalSetup() {
  if (process.env.METIS_E2E_SKIP_BUILD === '1' && fs.existsSync(METIS_BIN)) {
    return;
  }
  fs.mkdirSync(path.dirname(METIS_BIN), { recursive: true });
  execFileSync('go', ['build', '-trimpath', '-o', METIS_BIN, './cmd/metis'], {
    cwd: REPO_ROOT,
    env: { ...process.env, CGO_ENABLED: '0' },
    stdio: 'inherit',
  });
}
